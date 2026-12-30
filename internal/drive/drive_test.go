package drive_test

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser-mcp/internal/cdp"
	"browser-mcp/internal/drive"
	"browser-mcp/internal/testchrome"
)

//go:embed testdata
var pages embed.FS

// chromes are shared by the tests, which run side by side: each has one to
// itself while it runs, as a Driver takes every tab for its own.
var chromes = make(chan *chrome, 4)

type chrome struct {
	url  string
	stop func()
}

func TestMain(m *testing.M) {
	for range cap(chromes) {
		chromes <- &chrome{}
	}
	code := m.Run()
	var stopped sync.WaitGroup
	for range cap(chromes) {
		if c := <-chromes; c.stop != nil {
			stopped.Go(c.stop)
		}
	}
	stopped.Wait()
	os.Exit(code)
}

// chromeURL lends the test a Chrome, once one is free.
func chromeURL(t *testing.T) string {
	t.Helper()
	c := <-chromes
	t.Cleanup(func() { chromes <- c })
	if c.stop == nil {
		url, stop, err := testchrome.Start("--site-per-process", "--force-device-scale-factor=2",
			"--window-size=500,900", "--disable-popup-blocking",
			"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE localhost, EXCLUDE 127.0.0.1")
		if errors.Is(err, testchrome.ErrNone) && os.Getenv("CI") == "" {
			t.Skip(err)
		}
		if err != nil {
			t.Fatal(err)
		}
		c.url, c.stop = url, stop
	}
	return c.url
}

// rig is a Driver on the shared Chrome with two sites: here, which the owner
// added, and there, which they did not.
type rig struct {
	*drive.Driver
	t           *testing.T
	ctx         context.Context
	url         string
	here, there string
	said        chan string
	when        chan struct{} // a send answers one page that asks /when
	elsewhere   atomic.Bool   // the other site was asked for a page
	booked      atomic.Int32  // forms sent to /book

	mu    sync.Mutex
	added []string
	asked func() // runs once, when next asked for a site
}

func newRig(t *testing.T) *rig {
	t.Helper()
	t.Parallel()
	url := chromeURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	r := &rig{t: t, ctx: ctx, url: url, said: make(chan string, 10), when: make(chan struct{}), added: []string{"127.0.0.1"}}
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasPrefix(req.Host, "localhost") && req.URL.Path == "/other" {
			r.elsewhere.Store(true)
		}
		switch req.URL.Path {
		case "/when", "/hold", "/late":
			select {
			case <-r.when:
				if req.URL.Path == "/late" {
					_, _ = io.WriteString(w, "It came late, with all that it has to say.")
				}
			case <-req.Context().Done():
			case <-release:
			}
			return
		case "/later":
			// Longer than a page is given to stop changing.
			select {
			case <-time.After(2 * time.Second):
				_, _ = io.WriteString(w, "forty rooms found, from the first of March to the last")
			case <-release:
			}
			return
		case "/refused":
			w.WriteHeader(http.StatusForbidden) // as the proxy does
			return
		case "/book":
			w.Header().Set("Content-Type", "text/html")
			if req.Method != http.MethodPost {
				_, _ = io.WriteString(w, `<title>Book</title><form method="post"><button>Book it</button></form>`)
				return
			}
			r.booked.Add(1)
			w.Header().Set("Cache-Control", "no-store") // or Chrome may keep it, to go back to
			_, _ = io.WriteString(w, `<title>Taken</title><p>Payment taken</p><a href="/next">Next</a>`)
			return
		case "/nothing":
			w.WriteHeader(http.StatusNoContent)
			return
		case "/sw.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, `onfetch = e => e.respondWith(new Response("<p>from the worker</p>", { headers: { "Content-Type": "text/html" } }))`)
			return
		case "/go":
			http.Redirect(w, req, r.there+"/other", http.StatusFound)
			return
		case "/signs":
			http.Redirect(w, req, r.there+"/cb?code=4/0AbMoved&state=s1&reply=moved", http.StatusFound)
			return
		case "/router":
			http.Redirect(w, req, "http://10.11.12.13/", http.StatusFound)
			return
		case "/said":
			r.said <- req.URL.RawQuery
			return
		case "/hang":
			r.said <- "asked"
			select {
			case <-req.Context().Done():
			case <-release:
			}
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch req.URL.Path {
		case "/set":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "1", MaxAge: 600})
		case "/who":
			_, err := req.Cookie("session")
			_, _ = fmt.Fprintf(w, "<p>signed in: %v</p>", err == nil)
		case "/done":
			q := req.URL.Query()
			_, _ = fmt.Fprintf(w, "<p>got name=%s size=%s day=%s note=%s</p>", q.Get("name"), q.Get("size"), q.Get("day"), q.Get("note"))
		default:
			page, err := pages.ReadFile("testdata" + req.URL.Path + ".html")
			if err == nil {
				_, _ = io.WriteString(w, strings.ReplaceAll(string(page), "THERE", r.there))
			}
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	r.here, r.there = srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	r.Driver = r.another()
	// Cleanups run last first: the browser is emptied while the site still answers.
	t.Cleanup(func() {
		r.Detach()
		empty(t, url)
	})
	return r
}

// another is a new Driver of the same Chrome.
func (r *rig) another() *drive.Driver {
	return drive.New(drive.Options{URL: r.url, Added: func(site string) bool {
		r.mu.Lock()
		added, asked := slices.Contains(r.added, site), r.asked
		r.asked = nil
		r.mu.Unlock()
		if asked != nil {
			asked()
		}
		return added
	}})
}

func (r *rig) allow(sites ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.added = sites
}

// empty leaves Chrome with one blank tab and no other context, for the next test.
func empty(t *testing.T, url string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := cdp.Dial(ctx, url, cdp.Options{})
	if err != nil {
		t.Error(err)
		return
	}
	defer c.Close()
	b := c.Browser()
	contexts, _ := b.GetBrowserContexts(ctx)
	for _, id := range contexts {
		_ = b.DisposeBrowserContext(ctx, id)
	}
	blank, err := b.CreateTarget(ctx, "about:blank", "", false)
	if err != nil {
		t.Error(err)
		return
	}
	targets, _ := b.GetTargets(ctx)
	for _, info := range targets {
		if info.Type == "page" && info.TargetID != blank {
			_ = b.CloseTarget(ctx, info.TargetID)
		}
	}
}

// ok is the text of an operation that must work.
func (r *rig) ok(text string, err error) string {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
	return text
}

func (r *rig) has(text string, want ...string) {
	r.t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			r.t.Errorf("no %q in:\n%s", w, text)
		}
	}
}

func (r *rig) lacks(text string, not ...string) {
	r.t.Helper()
	for _, w := range not {
		if strings.Contains(text, w) {
			r.t.Errorf("%q in:\n%s", w, text)
		}
	}
}

// ref is the number of the element that a line of the text shows so.
func (r *rig) ref(text, element string) int {
	r.t.Helper()
	m := regexp.MustCompile(`\[(\d+)\] ` + regexp.QuoteMeta(element)).FindStringSubmatch(text)
	if m == nil {
		r.t.Fatalf("no %s in:\n%s", element, text)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func tabs(text string) int { return len(regexp.MustCompile(`(?m)^Tab \d`).FindAllString(text, -1)) }

func TestTheCleanWindowHasNoLoginsAndGoesWithTheTask(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/set"))
	got := r.ok(r.Open(r.ctx, r.here+"/who"))
	r.has(got, "Window: signed-in", "signed in: true")

	r.allow()
	got = r.ok(r.Open(r.ctx, r.here+"/who"))
	r.has(got, "Window: clean", "signed in: false")
	if address, clean := r.Where(); address != r.here+"/who" || !clean {
		t.Errorf("Where = %q, %v", address, clean)
	}
	if address, target, err := r.Tab(r.ctx); address != r.here+"/who" || target != "" || err != nil {
		t.Errorf("Tab = %q, %q, %v", address, target, err)
	}

	r.allow("127.0.0.1")
	if _, err := r.Close(r.ctx); err != nil {
		t.Fatal(err)
	}
	got = r.ok(r.Read(r.ctx, 1))
	r.has(got, "Window: signed-in")
	if tabs(got) != 1 {
		t.Errorf("tabs left:\n%s", got)
	}
	r.Detach()
	c, err := cdp.Dial(r.ctx, r.url, cdp.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if ids, err := c.Browser().GetBrowserContexts(r.ctx); err != nil || len(ids) != 0 {
		t.Errorf("contexts left: %v, %v", ids, err)
	}
}

func TestTheSignedInWindowLoadsNoSiteThatWasNotAdded(t *testing.T) {
	r := newRig(t)
	home := r.ok(r.Open(r.ctx, r.here+"/home"))
	// Frames of another site inside an added page are read.
	r.has(home, "Window: signed-in", `button "Near"`, `button "Far"`)

	for _, element := range []string{`link "Elsewhere"`, `link "Moved"`, `button "Pop elsewhere"`} {
		t.Run(element, func(t *testing.T) {
			r.t = t
			got := r.ok(r.Click(r.ctx, r.ref(home, element)))
			r.has(got, `"localhost" is not a site the person added`, "Address: "+strconv.Quote(r.here+"/home"))
			r.lacks(got, "words elsewhere", "Title elsewhere")
			if tabs(got) != 1 {
				t.Errorf("tabs:\n%s", got)
			}
		})
	}
	// Nor where Claude's own address is an added one that moves elsewhere.
	r.t = t
	got := r.ok(r.Open(r.ctx, r.here+"/go"))
	r.has(got, `"localhost" is not a site the person added`)
	r.lacks(got, "words elsewhere", "Title elsewhere")
}

func TestAnAddressThatLeadsElsewhereIsSaidWithWhatCanBeDone(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/opens"))
	r.ok(r.Press(r.ctx, "Escape"))
	r.ends()

	// Nothing was pressed, and a tab of an earlier task is not the page.
	got := r.ok(r.Open(r.ctx, r.here+"/go"))
	r.has(got, "The address you opened leads on", "a page of it that you know", `Address: "about:blank"`)
	r.lacks(got, "press it again", "unfinished", `(shown), signed-in, left from before`, `link "Checkout"`)

	got = r.ok(r.Open(r.ctx, r.here+"/router"))
	r.has(got, `"10.11.12.13"`, "in no window")
	r.lacks(got, "Open \"http", "clean window", "ask_person")

	page := r.ok(r.Open(r.ctx, r.here+"/home"))
	got = r.ok(r.Click(r.ctx, r.ref(page, `link "Elsewhere"`)))
	r.has(got, "the person presses it again themselves")
	r.lacks(got, "The address you opened")
}

func TestAPageThatLeavesByItselfIsNotTheAddressThatWasOpened(t *testing.T) {
	r := newRig(t)
	got := r.ok(r.Open(r.ctx, r.here+"/leaves"))
	r.has(got, "Before it leaves", `"localhost" is not a site the person added`)
	r.lacks(got, r.there, "The address you opened", "as it was before")
}

func TestWhatAnotherTabDoesIsNotLaidOnClaude(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/next"))
	r.theirs(r.here+"/next", r.here+"/expires")
	r.when <- struct{}{}
	got := ""
	for !strings.Contains(got, "localhost") && r.ctx.Err() == nil {
		got = r.ok(r.Press(r.ctx, "Escape"))
	}
	r.has(got, "Another tab was going to \"localhost\"", "nothing to do with the page you are on")
	r.lacks(got, "press it again", "ask_person", "who=sam")
}

func TestAPopUpThatSendsItsOpenerElsewhereAfterAPressIsLaidOnThatPress(t *testing.T) {
	// The second is a pop-up of a pop-up, which sends the first tab.
	for _, presses := range [][]string{{"Pay with the bank"}, {"Choose a bank", "Pay with the bank chosen"}} {
		t.Run(presses[0], func(t *testing.T) {
			r := newRig(t)
			got := r.ok(r.Open(r.ctx, r.here+"/opens"))
			for _, name := range append([]string{"Go to the till"}, presses...) {
				got = r.ok(r.Click(r.ctx, r.ref(got, "button "+strconv.Quote(name))))
			}
			for !strings.Contains(got, "localhost") && r.ctx.Err() == nil {
				got = r.ok(r.Read(r.ctx, 1))
			}
			r.has(got, "the person presses it again themselves")
			r.lacks(got, r.there, "nothing to do with")
		})
	}
}

func TestAPageOfASiteNotAddedIsNeitherReadNorTouched(t *testing.T) {
	r := newRig(t)
	r.allow("127.0.0.1", "localhost")
	first := r.ok(r.Open(r.ctx, r.there+"/other"))
	button := r.ref(first, `button "Elsewhere button"`)
	r.allow("127.0.0.1")

	refused := func(err error) {
		t.Helper()
		var blocked *drive.Blocked
		if !errors.As(err, &blocked) || blocked.Site != "localhost" {
			t.Errorf("err = %v", err)
		}
	}
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, `"localhost" is not a site the person added`, "a site not added")
	r.lacks(got, "words elsewhere", "Title elsewhere", "Elsewhere button", "/other")
	_, err := r.Picture(r.ctx)
	refused(err)
	_, err = r.Click(r.ctx, button)
	refused(err)
	_, err = r.Press(r.ctx, "Enter")
	refused(err)

	// Open again: it goes to the clean window, and the old tab stays shut.
	got = r.ok(r.Open(r.ctx, r.there+"/other"))
	r.has(got, "Window: clean", "words elsewhere")
	_, err = r.SwitchTab(r.ctx, 1)
	refused(err)
}

func TestGoingBackToASiteNotAddedIsRefused(t *testing.T) {
	r := newRig(t)
	r.allow("127.0.0.1", "localhost")
	r.ok(r.Open(r.ctx, r.there+"/other"))
	next := r.ok(r.Open(r.ctx, r.here+"/next"))
	r.allow("127.0.0.1")
	var blocked *drive.Blocked
	if _, err := r.Back(r.ctx); !errors.As(err, &blocked) {
		t.Errorf("Back: %v", err)
	}
	// The page's own way back gets no further.
	got := r.ok(r.Click(r.ctx, r.ref(next, `button "Return"`)))
	r.has(got, `"localhost" is not a site the person added`)
	r.lacks(got, "words elsewhere", "Title elsewhere")
}

func TestWordsOfAPageCannotPassForOurs(t *testing.T) {
	r := newRig(t)
	got := r.ok(r.Open(r.ctx, r.here+"/evil"))
	ours := regexp.MustCompile(`^(Everything in double quotes|Window: |Address: "|Title: "|Tab \d|Page, part \d| *(\[\d+\] )?[A-Za-z]+ ?("|$))`)
	quoted := regexp.MustCompile(`"(\\.|[^"\\])*"`)
	for _, line := range strings.Split(strings.TrimRight(got, "\n"), "\n") {
		if !ours.MatchString(line) {
			t.Errorf("not a line of ours: %q", line)
		}
		bare := quoted.ReplaceAllString(line, `""`)
		for _, forged := range []string{"[99]", "Pay", "bank.example", "Window: clean", "Tab 9", "\u202e", "\u2028"} {
			if strings.Contains(bare, forged) {
				t.Errorf("%q is outside the quotes of %q", forged, line)
			}
		}
	}
	r.has(got, "[99]", "Tab 9")
}

func TestAPasswordIsNeverGivenBack(t *testing.T) {
	r := newRig(t)
	form := r.ok(r.Open(r.ctx, r.here+"/form"))
	r.has(form, `textbox "Secret" (password, empty)`, `textbox "Code" (password, filled)`)
	r.lacks(form, "hunter2")

	got := r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(form, `textbox "Secret"`), Value: "correct-horse"}}, false))
	r.has(got, `textbox "Secret" (password, filled)`)
	r.lacks(got, "correct-horse", "hunter2", "•")

	// Shown by the page's own button, it is still a password.
	got = r.ok(r.Click(r.ctx, r.ref(got, `button "Show"`)))
	r.has(got, `textbox "Secret" (password, filled)`, `textbox "Code" (password, filled)`)
	r.lacks(got, "correct-horse", "hunter2")

	// And on a new connection, as after a hand-back.
	r.Detach()
	got = r.ok(r.Read(r.ctx, 1))
	r.has(got, `textbox "Secret" (password, filled)`)
	r.lacks(got, "correct-horse", "hunter2")
}

func TestFormsAreFilledAndSent(t *testing.T) {
	r := newRig(t)
	form := r.ok(r.Open(r.ctx, r.here+"/form"))
	r.has(form, `value "old words"`)

	r.ok(r.Choose(r.ctx, r.ref(form, `combobox "Size"`), "Large"))
	if _, err := r.Choose(r.ctx, r.ref(form, `combobox "Size"`), "Huge"); err == nil {
		t.Error("an option there is not was chosen")
	}
	if _, err := r.Fill(r.ctx, []drive.Field{{Ref: r.ref(form, `button "Upload"`), Value: "/etc/passwd"}}, false); err == nil {
		t.Error("a file field was filled")
	}
	got := r.ok(r.Press(r.ctx, "Escape"))
	r.has(got, `Title: "escaped"`)
	got = r.ok(r.Scroll(r.ctx, 0, "down"))
	r.has(got, `Title: "scrolled"`)

	got = r.ok(r.Fill(r.ctx, []drive.Field{
		{Ref: r.ref(form, `textbox "Name"`), Value: "Sam é"},
		{Ref: r.ref(form, `textbox "Note"`), Value: "late"},
		{Ref: r.ref(form, `Date "Day"`), Value: "2027-03-04"},
	}, false))
	got = r.ok(r.Click(r.ctx, r.ref(got, `button "Send"`)))
	r.has(got, "got name=Sam é size=l day=2027-03-04 note=late")

	// The ref was of the page before.
	if _, err := r.Click(r.ctx, r.ref(form, `button "Send"`)); !errors.Is(err, drive.ErrStale) {
		t.Errorf("an old ref: %v", err)
	}
	got = r.ok(r.Back(r.ctx))
	got = r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(got, `textbox "Name"`), Value: ""}}, true))
	r.has(got, "got name= size=")
}

func TestClicksReachIntoFramesAndPopUps(t *testing.T) {
	r := newRig(t)
	home := r.ok(r.Open(r.ctx, r.here+"/home"))
	got := r.ok(r.Click(r.ctx, r.ref(home, `button "Near"`)))
	r.has(got, "near clicked")
	got = r.ok(r.Click(r.ctx, r.ref(got, `button "Far"`)))
	r.has(got, "far clicked")
	got = r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(got, `textbox "Card"`), Value: "4111"}}, false))
	got = r.ok(r.Click(r.ctx, r.ref(got, `button "Check"`)))
	r.has(got, "card is 4111")

	got = r.ok(r.Click(r.ctx, r.ref(got, `button "Pop here"`)))
	r.has(got, "The next page")
	if tabs(got) != 2 {
		t.Errorf("tabs:\n%s", got)
	}
	got = r.ok(r.SwitchTab(r.ctx, 1))
	r.has(got, "Harbour Stays")

	// A new tab with no opener, as many sites open their results.
	got = r.ok(r.Click(r.ctx, r.ref(got, `link "Blank"`)))
	r.has(got, "The next page")
	if tabs(got) != 3 {
		t.Errorf("tabs:\n%s", got)
	}
	r.ok(r.SwitchTab(r.ctx, 1))

	picture, err := r.Picture(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	size, err := jpeg.DecodeConfig(bytes.NewReader(picture))
	// One pixel for each CSS px, on a screen of scale 2.
	if err != nil || size.Width > 500 || size.Width < 250 {
		t.Errorf("picture %d wide, %v", size.Width, err)
	}
}

func TestADialogIsShownAnsweredOrDismissed(t *testing.T) {
	r := newRig(t)
	said := func(want string) {
		t.Helper()
		select {
		case got := <-r.said:
			if got != want {
				t.Errorf("the page was told %s, want %s", got, want)
			}
		case <-r.ctx.Done():
			t.Fatal("the dialog was not answered")
		}
	}
	page := r.ok(r.Open(r.ctx, r.here+"/dialog"))
	ask := r.ref(page, `button "Ask"`)

	got := r.ok(r.Click(r.ctx, ask))
	r.has(got, `A dialog is open (confirm): "Delete everything?"`)
	if _, err := r.Click(r.ctx, ask); !errors.Is(err, drive.ErrDialog) {
		t.Errorf("an act under a dialog: %v", err)
	}
	got = r.ok(r.AnswerDialog(r.ctx, true, ""))
	r.has(got, "said true")
	said("true")

	r.ok(r.Click(r.ctx, ask))
	if err := r.DismissDialog(r.ctx); err != nil {
		t.Fatal(err)
	}
	said("false")
	got = r.ok(r.Read(r.ctx, 1))
	r.has(got, "A dialog was open and was dismissed.", "said false")

	// A tab is closed with nothing of ours waiting on it.
	r.allow()
	clean := r.ok(r.Open(r.ctx, r.here+"/dialog"))
	r.ok(r.Click(r.ctx, r.ref(clean, `button "Ask"`)))
	if err := r.DisposeClean(r.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAttachingLeavesTheTabTheyLeftAndNoOtherSiteNotAdded(t *testing.T) {
	r := newRig(t)
	c, err := cdp.Dial(r.ctx, r.url, cdp.Options{})
	if err != nil {
		t.Fatal(err)
	}
	b := c.Browser()
	foreign, err := b.CreateBrowserContext(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{r.there + "/other", r.there + "/far", r.here + "/next"} {
		if _, err := b.CreateTarget(r.ctx, address, "", false); err != nil {
			t.Fatal(err)
		}
	}
	// The person leaves the page once it is there: its address is told before that.
	for loaded := false; !loaded; {
		targets, err := b.GetTargets(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, info := range targets {
			if info.Title == "Title elsewhere" || info.Title == "Next" || info.Title == "Far" {
				n++
			}
		}
		loaded = n == 3
	}
	c.Close()

	if err := r.Attach(r.ctx, r.tab(r.there+"/far")); err != nil {
		t.Fatal(err)
	}
	if address, _ := r.Where(); address != "" && address != r.there+"/far" {
		t.Errorf("Where = %q", address)
	}
	r.allow("127.0.0.1", "localhost")
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "Address: "+strconv.Quote(r.there+"/far"), `"Next"`)
	r.lacks(got, "Title elsewhere")

	r.Detach()
	c, err = cdp.Dial(r.ctx, r.url, cdp.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if ids, err := c.Browser().GetBrowserContexts(r.ctx); err != nil || slices.Contains(ids, foreign) {
		t.Errorf("contexts: %v, %v", ids, err)
	}
}

func TestStopEndsACallAndTheCleanWindowCanStillGo(t *testing.T) {
	r := newRig(t)
	r.allow()
	stopped := make(chan error, 1)
	go func() {
		_, err := r.Open(r.ctx, r.here+"/hang")
		stopped <- err
	}()
	select {
	case <-r.said:
	case <-r.ctx.Done():
		t.Fatal("the page was not asked for")
	}
	r.Stop()
	if err := <-stopped; !errors.Is(err, context.Canceled) {
		t.Errorf("the stopped call: %v", err)
	}
	if err := r.DisposeClean(r.ctx); err != nil {
		t.Error(err)
	}
}

func TestOnlyWebAddressesAreOpened(t *testing.T) {
	d := drive.New(drive.Options{URL: "ws://127.0.0.1:1", Added: func(string) bool { return true }})
	for _, address := range []string{"file:///etc/passwd", "chrome://settings", "javascript:alert(1)", "data:text/html,x", "https://", "about:blank"} {
		if _, err := d.Open(context.Background(), address); err == nil || strings.Contains(err.Error(), "reached") {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// person is a connection of the person's own, made while ours is cut.
type person struct {
	*cdp.Conn
	opened chan string // the kind of each dialog
}

func (r *rig) person() person {
	r.t.Helper()
	p := person{opened: make(chan string, 1)}
	c, err := cdp.Dial(r.ctx, r.url, cdp.Options{
		Setup: func(ctx context.Context, s *cdp.Session) error { return s.PageEnable(ctx) },
		Events: func(e cdp.Event) {
			if e.Method == "Page.javascriptDialogOpening" {
				var m struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal(e.Params, &m)
				p.opened <- m.Type
			}
		},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(c.Close)
	p.Conn = c
	return p
}

func (r *rig) dialog(p person, kind string) {
	r.t.Helper()
	select {
	case got := <-p.opened:
		if got != kind {
			r.t.Fatalf("a %s dialog, want %s", got, kind)
		}
	case <-r.ctx.Done():
		r.t.Fatal("no dialog")
	}
}

// attach must be done long before a call on a page gives up.
func (r *rig) attach(tab string) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.ctx, 20*time.Second)
	defer cancel()
	if err := r.Attach(ctx, tab); err != nil {
		r.t.Fatal(err)
	}
}

func TestAttachingDismissesADialogAndKeepsThePageAndTheLock(t *testing.T) {
	r := newRig(t)
	address := r.here + "/kept"
	page := r.ok(r.Open(r.ctx, address))
	r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}}, false))
	r.Detach()
	p := r.person()
	r.when <- struct{}{}
	r.dialog(p, "confirm")
	p.Close()

	r.attach(r.tab(address))
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "Address: "+strconv.Quote(address), `value "Sam"`, "answered false", "A dialog was open and was dismissed.")
	if r.elsewhere.Load() {
		t.Error("the page went to a site not added")
	}
}

func TestAttachingKeepsAPageWhoseDialogItCannotClose(t *testing.T) {
	r := newRig(t)
	address := r.here + "/leave"
	page := r.ok(r.Open(r.ctx, address))
	r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}}, false))
	r.Detach()
	p := r.person()
	targets, err := p.Browser().GetTargets(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, info := range targets {
		if info.URL != address {
			continue
		}
		s, err := p.Session(r.ctx, info.TargetID)
		if err != nil {
			t.Fatal(err)
		}
		// The click is answered only once the dialog is closed.
		go func() {
			for _, kind := range []string{"mousePressed", "mouseReleased"} {
				_ = s.DispatchMouseEvent(r.ctx, cdp.MouseEvent{Type: kind, X: 20, Y: 60, Button: "left", ClickCount: 1})
			}
		}()
	}
	r.dialog(p, "beforeunload")
	p.Close()

	r.attach(r.tab(address))
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "Address: "+strconv.Quote(address), "The page does not answer.")
	if _, err := r.AnswerDialog(r.ctx, false, ""); err == nil {
		t.Error("a dialog that cannot be answered was")
	}
}

func TestAPageThatWasOnlyBusyIsReadOnceItAnswers(t *testing.T) {
	r := newRig(t)
	address := r.here + "/busy"
	r.ok(r.Open(r.ctx, address))
	r.Detach()
	p := r.person()
	r.when <- struct{}{} // the page now waits, running, for /hold
	targets, err := p.Browser().GetTargets(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, info := range targets {
		if info.URL != address {
			continue
		}
		s, err := p.Session(r.ctx, info.TargetID)
		if err != nil {
			t.Fatal(err)
		}
		// Until it no longer answers.
		for {
			short, cancel := context.WithTimeout(r.ctx, 200*time.Millisecond)
			_, err := s.GetFrameTree(short)
			cancel()
			if err != nil {
				break
			}
		}
	}
	p.Close()

	r.attach(r.tab(address))
	r.has(r.ok(r.Read(r.ctx, 1)), "The page does not answer.")
	r.when <- struct{}{}
	for {
		got := r.ok(r.Read(r.ctx, 1))
		if !strings.Contains(got, "The page does not answer.") {
			r.has(got, "free again")
			return
		}
		select {
		case <-r.ctx.Done():
			t.Fatal("still shown as not answering")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func TestOpeningWaitsForAPageThatIsNotFinished(t *testing.T) {
	r := newRig(t)
	const unfinished = "still looks unfinished"
	for _, path := range []string{"/skeleton", "/blank",
		"/loading?long|Loading search results", "/loading?bare",
		"/loading?long|" + url.PathEscape(`<b aria-busy="true">Rooms</b>`)} {
		got := r.ok(r.Open(r.ctx, r.here+path))
		r.has(got, "forty rooms found")
		r.lacks(got, unfinished)
	}
	r.has(r.ok(r.Open(r.ctx, r.here+"/endless")), "Harbour Stays", unfinished)
	r.SetClock(func() time.Time { return time.Now().Add(time.Minute) }, nil)
	r.has(r.ok(r.Read(r.ctx, 1)), "Harbour Stays", unfinished, "nothing on it has changed")
}

func TestAPageThatIsAllThereIsNotCalledUnfinished(t *testing.T) {
	r := newRig(t)
	for name, path := range map[string]string{
		"short": "/next", "small things that move": "/live",
		"placeholders beside the window": `<div class="beside"><i></i><i></i><i></i></div>`,
		"words nobody sees":              `<p style="opacity:0">Loading...</p>`,
		"words for a screen reader":      `<p style="position:absolute;width:1px;height:1px;overflow:hidden">Loading...</p>`,
		"words under something":          `<div class="under"><p>Loading...</p><b>Rooms</b></div>`,
		"a heading":                      `<h3>Loading dock equipment</h3><h3>Loading...</h3>`,
		"words that go on":               `<p>Loading dock equipment</p>`,
		"a bar that moves":               `<div role="progressbar">Next picture</div><progress></progress>`,
	} {
		if path[0] == '<' {
			path = "/loading?still|" + url.PathEscape(path)
		}
		if got := r.ok(r.Open(r.ctx, r.here+path)); strings.Contains(got, "still looks unfinished") {
			t.Errorf("%s:\n%s", name, got)
		}
	}
}
