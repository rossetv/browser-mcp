package drive_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"browser-mcp/internal/cdp"
	"browser-mcp/internal/drive"
)

// door stands between the Driver and Chrome, and can be shut.
type door struct {
	mu   sync.Mutex
	ctx  context.Context // of what goes through; nil while it is shut
	shut context.CancelFunc
}

func (d *door) open() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ctx, d.shut = context.WithCancel(context.Background())
}

func (d *door) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.shut()
	d.ctx = nil
}

// throughDoor has the Driver reach Chrome through a door. Nothing in it waits for a clock.
func (r *rig) throughDoor() *door {
	r.t.Helper()
	to, err := url.Parse(r.url)
	if err != nil {
		r.t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.URL.Scheme, p.Out.URL.Host, p.Out.URL.Path, p.Out.Host = "http", to.Host, to.Path, to.Host
	}}
	d := &door{}
	d.open()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		d.mu.Lock()
		ctx := d.ctx
		d.mu.Unlock()
		if ctx == nil {
			http.Error(w, "chrome is not there", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, req.WithContext(ctx))
	}))
	r.t.Cleanup(srv.Close)
	real := r.url
	r.url = "ws" + srv.URL[len("http"):]
	r.Driver = r.another()
	r.url = real
	r.SetClock(time.Now, func(time.Duration) {})
	return d
}

// restart is a new start of Chrome: every tab and the clean window go, and those
// at these addresses come back as other tabs, the last one in front.
func (r *rig) restart(d *door, addresses ...string) {
	r.t.Helper()
	d.close()
	empty(r.t, r.url)
	r.brings(addresses...)
	d.open()
}

// gone waits until the Driver has seen that its connection is no more.
func (r *rig) gone() {
	r.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if address, clean := r.Where(); address == "" && !clean {
			return
		}
	}
	address, _ := r.Where()
	r.t.Fatalf("a page is named that is not shown: %s", address)
}

func TestNoPageIsNamedOnceChromeIsGone(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	r.allow()
	r.ok(r.Open(r.ctx, r.here+"/next"))
	d.close()
	r.gone()
	if _, err := r.Read(r.ctx, 1); !errors.Is(err, drive.ErrStarting) {
		t.Errorf("a call while Chrome starts: %v", err)
	}
	d.open()
	// A cut that ended nothing leaves the clean window, and so the page.
	if address, _, err := r.Tab(r.ctx); address != r.here+"/next" || err != nil {
		t.Errorf("Tab = %q, %v", address, err)
	}
	r.has(r.ok(r.Read(r.ctx, 1)), "Window: clean", "The next page")
}

// anew checks that an act did nothing but tell of a new start of Chrome, and gives the tabs it lists.
func (r *rig) anew(err error) string {
	r.t.Helper()
	var restarted *drive.Restarted
	if !errors.As(err, &restarted) {
		r.t.Fatalf("not a word of it: %v", err)
	}
	r.has(err.Error(), "started again", "look what came of it", "Nothing was done now", "open_page", "switch_tab")
	if address, _ := r.Where(); address != "" {
		r.t.Errorf("in a tab: %q", address)
	}
	return restarted.Tabs
}

func TestAfterANewStartClaudeIsToldAndInNoTabUntilItPicksOne(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	form := r.here + "/form?password=hunter3"
	for name, act := range map[string]func(ref int) (string, error){
		"read":    func(int) (string, error) { return r.Read(r.ctx, 1) },
		"open":    func(int) (string, error) { return r.Open(r.ctx, r.here+"/opens") },
		"click":   func(ref int) (string, error) { return r.Click(r.ctx, ref) },
		"press":   func(int) (string, error) { return r.Press(r.ctx, "Enter") },
		"switch":  func(int) (string, error) { return r.SwitchTab(r.ctx, 1) },
		"close":   func(int) (string, error) { return r.CloseTab(r.ctx, 1) },
		"picture": func(int) (string, error) { _, err := r.Picture(r.ctx); return "", err },
	} {
		t.Run(name, func(t *testing.T) {
			defer func(was *testing.T) { r.t = was }(r.t)
			r.t = t
			page := r.ok(r.Open(r.ctx, form))
			// The one it was in is there again, and tells nothing of itself.
			r.restart(d, form, r.here+"/next")
			_, err := act(r.ref(page, `button "Send"`))
			list := r.anew(err)
			r.has(list, `: "Next"`)
			r.lacks(list+err.Error(), "(shown)", "hunter3", "came back", "/form", `"Opens"`)

			for name, act := range map[string]func() (string, error){
				"read":   func() (string, error) { return r.Read(r.ctx, 1) },
				"press":  func() (string, error) { return r.Press(r.ctx, "Enter") },
				"close":  func() (string, error) { return r.CloseTab(r.ctx, 1) },
				"scroll": func() (string, error) { return r.Scroll(r.ctx, 0, "down") },
			} {
				if _, err := act(); r.anew(err) != list {
					t.Errorf("%s in no tab", name)
				}
			}
			n, _ := strconv.Atoi(regexp.MustCompile(`Tab (\d+), .*: "Next"`).FindStringSubmatch(list)[1])
			r.shows(r.ok(r.SwitchTab(r.ctx, n)), "Next")
			r.lacks(r.ok(r.Read(r.ctx, 1)), "started again")
		})
	}

	r.allow()
	r.ok(r.Open(r.ctx, form))
	r.restart(d)
	_, err := r.Open(r.ctx, r.here+"/next")
	r.lacks(r.anew(err), "Tab")
	got := r.ok(r.Open(r.ctx, r.here+"/next"))
	r.has(got, "Window: clean", "The next page")
	r.lacks(got, "started again")
}

func TestANewTaskLostNothing(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	r.allow()
	r.ok(r.Open(r.ctx, r.here+"/next"))
	d.close()
	r.gone()
	if _, err := r.Close(r.ctx); err == nil {
		t.Error("a task was ended in a Chrome that is not there")
	}
	d.open()
	r.restart(d)
	r.ends()
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/next")), "started again")

	// As where Claude sees of it only when it ends.
	r.restart(d)
	r.ends()
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/next")), "started again")

	// Nor did one that goes on where the person left.
	r.restart(d, r.here+"/opens")
	if err := r.DisposeClean(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.attach(r.tab(r.here + "/opens"))
	r.allow("127.0.0.1")
	r.lacks(r.ok(r.Read(r.ctx, 1)), "started again")
}

func TestATaskThatCouldNotBeEndedIsNotTheNextOnes(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	r.allow()
	r.ok(r.Open(r.ctx, r.here+"/form"))
	d.close()
	r.gone()
	if _, err := r.Close(r.ctx); err == nil {
		t.Fatal("a task was ended in a Chrome that is not there")
	}
	d.open()
	r.restart(d)
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/next")), "started again")

	// Nor where the loss was seen before.
	r.restart(d)
	if address, _, err := r.Tab(r.ctx); address != r.here+"/next" || err != nil {
		t.Fatalf("Tab = %q, %v", address, err)
	}
	d.close()
	if _, err := r.Close(r.ctx); err == nil {
		t.Fatal("a task was ended in a Chrome that is not there")
	}
	d.open()
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/next")), "started again")
}

func TestThePageOfACleanWindowIsForgottenWithItAndNoOther(t *testing.T) {
	for name, x := range map[string]struct {
		added   []string
		restart func(*rig, *door)
		kept    bool
	}{
		"clean":                         {},
		"clean, then a new start":       {restart: func(r *rig, d *door) { r.restart(d) }},
		"clean, a new start, then seen": {restart: func(r *rig, d *door) { r.restart(d); _ = r.Resume(r.ctx) }},
		"signed in":                     {added: []string{"127.0.0.1"}, kept: true},
		"signed in, then a new start":   {added: []string{"127.0.0.1"}, restart: func(r *rig, d *door) { r.restart(d) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			d := r.throughDoor()
			r.allow(x.added...)
			r.ok(r.Open(r.ctx, r.here+"/next"))
			if x.restart != nil {
				x.restart(r, d)
			}
			if err := r.DisposeClean(r.ctx); err != nil {
				t.Fatal(err)
			}
			want := ""
			if x.kept {
				want = r.here + "/next"
			}
			if got, _, err := r.Tab(r.ctx); got != want || err != nil {
				t.Errorf("Tab = %q, %v, want %q", got, err, want)
			}
		})
	}
}

func TestNothingIsForgottenWithACleanWindowThatCouldNotBeClosed(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	r.allow()
	r.ok(r.Open(r.ctx, r.here+"/next"))
	d.close()
	if err := r.DisposeClean(r.ctx); err == nil {
		t.Fatal("a window was ended in a Chrome that is not there")
	}
	d.open()
	r.restart(d)
	if got, _, err := r.Tab(r.ctx); got != r.here+"/next" || err != nil {
		t.Errorf("Tab = %q, %v", got, err)
	}
	// Claude has control still where the person did not get it after all.
	if err := r.DisposeClean(r.ctx); err != nil {
		t.Fatal(err)
	}
	_, err := r.Read(r.ctx, 1)
	r.anew(err)
}

func TestALinkAfterANewStartLeadsToThePageThatDidNotComeBack(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	form := r.here + "/form"
	leads := func(address string) {
		t.Helper()
		if got, id, err := r.Tab(r.ctx); got != address || id != "" || err != nil {
			t.Errorf("Tab = %q, %q, %v, want %q", got, id, err, address)
		}
	}
	for _, x := range []struct {
		added []string
		to    string
	}{{nil, form}, {[]string{"127.0.0.1"}, ""}} { // Chrome itself brings back the other
		r.allow(x.added...)
		r.ok(r.Open(r.ctx, form))
		r.restart(d, form, r.here+"/next")
		leads(x.to) // the person may take control before anything is told
		r.anew(r.Resume(r.ctx))
		if err := r.Resume(r.ctx); err != nil {
			t.Errorf("said again: %v", err)
		}
		leads(x.to)
	}
}

func TestWhatSomebodyDidInATabIsKnownWhenChromeIsStartedAgain(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	next, opens, form := r.here+"/next", r.here+"/opens", r.here+"/form"
	r.ok(r.Open(r.ctx, form))
	r.theirs(next, opens, next)
	r.restart(d, opens, r.here+"/home", next)
	_, err := r.Read(r.ctx, 1)
	r.has(r.anew(err), `the person's: "Opens"`, `the person's: "Next"`, `left from before: "Home"`)

	page := r.ok(r.Open(r.ctx, form))
	r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}}, false))
	r.restart(d, form)
	_, err = r.Read(r.ctx, 1)
	r.has(r.anew(err), `signed-in, filled in: "Form"`)
}

func TestTabsThatCannotBeToldApartAfterANewStartAreNotSaidToBeThePersons(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	next := r.here + "/next"
	r.theirs(next, next)
	r.ends()
	r.ok(r.Open(r.ctx, next))
	r.restart(d, slices.Repeat([]string{next}, 8)...)
	_, err := r.Read(r.ctx, 1)
	list := r.anew(err)
	if n := strings.Count(list, `, perhaps the person's: "Next"`); n != 8 {
		t.Errorf("%d of 8 in:\n%s", n, list)
	}

	clean := strings.Replace(next, "127.0.0.1", "localhost", 1)
	_, err = r.Open(r.ctx, clean)
	if err == nil {
		t.Fatal("a tab was closed that may be the person's")
	}
	r.has(err.Error(), "that may be so", "close_tab", "switch_tab")

	// What it says to do makes the room.
	n := regexp.MustCompile(`Tab (\d+), .*: "Next"`).FindAllStringSubmatch(list, 2)
	first, _ := strconv.Atoi(n[0][1])
	second, _ := strconv.Atoi(n[1][1])
	r.ok(r.SwitchTab(r.ctx, first))
	_, err = r.Open(r.ctx, clean)
	r.lacks(err.Error(), "switch_tab")
	r.ok(r.CloseTab(r.ctx, second))
	r.has(r.ok(r.Open(r.ctx, clean)), "Window: clean")
}

func TestTheTabThatIsReadIsInFront(t *testing.T) {
	r := newRig(t)
	form := r.here + "/form"
	r.ok(r.Open(r.ctx, form))
	p := r.person()
	if _, err := p.Browser().CreateTarget(r.ctx, r.here+"/next", "", false); err != nil {
		t.Fatal(err)
	}
	p.Close()
	r.has(r.ok(r.Read(r.ctx, 1)), "Address: "+strconv.Quote(form))
	var seen string
	r.onPage(r.tab(form), `function() { return this.visibilityState }`, &seen)
	if seen != "visible" {
		t.Errorf("the page that was read is %s", seen)
	}
}

func TestASleepIsNoNewStartThatATaskIsToldOf(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	form, next := r.here+"/form", r.here+"/next"
	page := r.ok(r.Open(r.ctx, form))
	r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}}, false))
	r.ends()
	r.ok(r.Open(r.ctx, next)) // by a task that never calls finish

	r.Rest(r.ctx)
	p := r.person()
	targets, err := p.Browser().GetTargets(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	if slices.ContainsFunc(targets, func(t cdp.TargetInfo) bool { return t.URL == next }) {
		t.Error("asleep with a tab that nobody did anything in")
	}
	r.restart(d, form)

	r.ends() // what the first page of a task begins with
	got := r.ok(r.Open(r.ctx, r.here+"/home"))
	r.lacks(got, "started again")
	r.has(got, `left from before, pressed: "Form"`)

	r.allow()
	r.has(r.ok(r.Open(r.ctx, next)), "Window: clean")
	r.Rest(r.ctx)
	r.restart(d)
	r.ends()
	r.has(r.ok(r.Open(r.ctx, next)), "Window: clean", "The next page")

	// As under a lock, when Chrome is out of reach already.
	d.close()
	r.gone()
	r.Rest(r.ctx)
	if err := r.DisposeClean(r.ctx); err != nil {
		t.Errorf("a clean window is looked for in a Chrome that sleeps: %v", err)
	}
}

func TestWhatClaudeTypedIsHeldUntilItsPageIsLeft(t *testing.T) {
	r := newRig(t)
	form := r.here + "/form"
	holds := func(want bool, when string) {
		t.Helper()
		if got := r.Holds(r.ctx); got != want {
			t.Errorf("%s: Holds = %v", when, got)
		}
	}
	page := r.ok(r.Open(r.ctx, form))
	holds(false, "a page only read")
	r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}}, false))
	r.ends()
	holds(true, "a form left for the person")
	r.Detach()
	holds(true, "with Claude cut off")

	r.ok(r.Open(r.ctx, r.here+"/next"))
	holds(true, "another page beside it")
	r.ok(r.CloseTab(r.ctx, 1))
	holds(false, "its tab closed")

	fill := func() {
		t.Helper()
		page := r.ok(r.Open(r.ctx, form))
		r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}}, false))
		holds(true, "a form filled in")
	}
	fill()
	r.ok(r.Open(r.ctx, r.here+"/next"))
	holds(false, "its page left for another")
	fill()
	r.onPage(r.tab(form), `function() { history.pushState(null, '', '/found?q=Sam') }`, nil)
	holds(false, "what was searched for shown in the same page")

	fill()
	r.ends()
	holds(true, "as its task ends")
	r.ends() // the next begins
	r.ok(r.Open(r.ctx, r.here+"/next"))
	r.ends()
	holds(false, "as a later task ends that typed nothing")
}
