package drive_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser-mcp/internal/cdp"
	"browser-mcp/internal/drive"
)

// theirs opens tabs as the person does, while Claude is cut off, and gives back
// at the last one, or at the address.
func (r *rig) theirs(at string, addresses ...string) {
	r.t.Helper()
	r.visits(addresses...)
	r.attach(r.tab(at))
}

// visits is theirs before they give back. It gives the tabs' target ids.
func (r *rig) visits(addresses ...string) (ids []string) {
	r.t.Helper()
	r.Detach()
	return r.brings(addresses...)
}

// brings opens tabs beside the Driver.
func (r *rig) brings(addresses ...string) (ids []string) {
	r.t.Helper()
	p := r.person()
	defer p.Close()
	for _, address := range addresses {
		id, err := p.Browser().CreateTarget(r.ctx, address, "", false)
		if err != nil {
			r.t.Fatal(err)
		}
		// Its address is told before the page is there.
		for loaded := false; !loaded; {
			targets, err := p.Browser().GetTargets(r.ctx)
			if err != nil {
				r.t.Fatal(err)
			}
			for _, info := range targets {
				loaded = loaded || info.TargetID == id && info.Title != "" && !strings.Contains(address, info.Title)
			}
		}
		ids = append(ids, id)
	}
	return ids
}

// tab is the target id of the page at an address, asked for without attaching to anything.
func (r *rig) tab(address string) string {
	r.t.Helper()
	host, _, _ := strings.Cut(strings.TrimPrefix(r.url, "ws://"), "/")
	answer, err := http.Get("http://" + host + "/json/list")
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = answer.Body.Close() }()
	var list []struct{ ID, Type, URL string }
	if err := json.NewDecoder(answer.Body).Decode(&list); err != nil {
		r.t.Fatal(err)
	}
	for _, info := range list {
		if info.Type == "page" && info.URL == address {
			return info.ID
		}
	}
	r.t.Fatalf("no tab at %s in %v", address, list)
	return ""
}

// onPage runs a function on the document of a tab, on a connection of its own.
func (r *rig) onPage(id, function string, result any) {
	r.t.Helper()
	p := r.person()
	defer p.Close()
	s, err := p.Session(r.ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	root, err := s.GetDocument(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	object, err := s.ResolveNode(r.ctx, root.BackendNodeID)
	if err == nil {
		err = s.CallFunctionOn(r.ctx, object, function, result)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// opens follows a link that opens a tab, from the tab with this number, and comes back to it.
func (r *rig) opens(from int, element string) string {
	r.t.Helper()
	page := r.ok(r.SwitchTab(r.ctx, from))
	return r.ok(r.Click(r.ctx, r.ref(page, element)))
}

// numbered are the numbers of the tabs a text lists.
func numbered(text string) string {
	var list []string
	for _, m := range regexp.MustCompile(`(?m)^Tab (\d+)[ ,:]`).FindAllStringSubmatch(text, -1) {
		list = append(list, m[1])
	}
	return strings.Join(list, " ")
}

func (r *rig) lists(text, want string) {
	r.t.Helper()
	// What was closed is named on a line of its own.
	open := regexp.MustCompile(`(?m)^Tab \d+.* was closed .*\n`).ReplaceAllString(text, "")
	if got := numbered(open); got != want {
		r.t.Errorf("tabs %s, want %s, in:\n%s", got, want, text)
	}
}

func TestACrashedPageIsSaidAtOnceAndOpenedAnew(t *testing.T) {
	r := newRig(t)
	form := r.ok(r.Open(r.ctx, r.here+"/form?password=hunter3"))
	r.crash(r.here + "/form?password=hunter3")

	start := time.Now()
	_, err := r.Click(r.ctx, r.ref(form, `button "Send"`))
	if err == nil || !strings.Contains(err.Error(), "crashed") {
		t.Errorf("an act: %v", err)
	}
	// Without its secret the address would lead elsewhere.
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "the page crashed", "Open its address again")
	r.lacks(got, "hunter3", "[hidden]")
	if _, err := r.Picture(r.ctx); err == nil || !strings.Contains(err.Error(), "crashed") {
		t.Errorf("a picture: %v", err)
	}
	// A call that is never answered is given up after 30 seconds.
	if took := time.Since(start); took > 25*time.Second {
		t.Errorf("it took %v", took)
	}

	// The lock holds for what is loaded in its place, and a refusal leaves it as it was.
	got = r.ok(r.Open(r.ctx, r.here+"/go"))
	r.has(got, `"localhost" is not a site the person added`, "the page crashed")
	got = r.ok(r.Open(r.ctx, r.here+"/next"))
	r.has(got, "The next page")
	r.lacks(got, "crashed")
	r.lists(got, "1")
}

func TestACrashOnASiteNotAddedTellsTheSiteAlone(t *testing.T) {
	r := newRig(t)
	r.allow("127.0.0.1", "localhost")
	r.ok(r.Open(r.ctx, r.there+"/other"))
	r.crash(r.there + "/other")
	r.allow("127.0.0.1")
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, `"localhost" is not a site the person added`)
	r.lacks(got, "/other", "Title elsewhere")
}

// crash ends the process of the page at an address, and waits until Chrome has said so.
func (r *rig) crash(address string) {
	r.t.Helper()
	crashed := make(chan struct{}, 10)
	c, err := cdp.Dial(r.ctx, r.url, cdp.Options{Events: func(e cdp.Event) {
		if e.Method == "Inspector.targetCrashed" {
			crashed <- struct{}{}
		}
	}})
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Close()
	targets, err := c.Browser().GetTargets(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, info := range targets {
		if info.URL != address {
			continue
		}
		s, err := c.Session(r.ctx, info.TargetID)
		if err != nil {
			r.t.Fatal(err)
		}
		go func() { _ = s.Call(r.ctx, "Page.crash", nil, nil) }()
		select {
		case <-crashed:
			return
		case <-r.ctx.Done():
		}
	}
	// Linux ends no process before its core dump is taken, where one is.
	dumps, _ := os.ReadFile("/proc/sys/kernel/core_pattern")
	r.t.Fatalf("no page crashed, where core dumps go to %q", dumps)
}

func TestANinthTabTakesTheOldestThatNobodyUsed(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/opens"))
	r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}}, false))
	for range 7 {
		r.opens(1, `link "Result"`)
	}
	got := r.ok(r.Read(r.ctx, 1))
	r.lists(got, "1 2 3 4 5 6 7 8")
	r.lacks(got, "was closed")

	// Not the one filled in.
	got = r.opens(1, `link "Result"`)
	r.has(got, `Tab 2, signed-in: "Next" was closed to make room`)
	r.lacks(got, "Tell the person")
	r.lists(got, "1 3 4 5 6 7 8 9")
	r.allow()
	got = r.ok(r.Open(r.ctx, r.here+"/next"))
	r.has(got, "Window: clean", `Tab 3, signed-in: a site not added, "127.0.0.1" was closed`)
	r.lists(got, "1 4 5 6 7 8 9 10")
}

func TestTheTabsOfThePersonAreCountedAndNeverClosed(t *testing.T) {
	r := newRig(t)
	next := r.here + "/next"
	r.ok(r.Open(r.ctx, next))
	r.theirs(r.here+"/opens", next, next, next, next, next, next, r.here+"/opens")
	r.allow()
	_, err := r.Open(r.ctx, next)
	if err == nil {
		t.Fatal("a ninth tab was opened")
	}
	r.lists(err.Error(), "1 2 3 4 5 6 7 8")
	r.has(err.Error(), "close_tab", `the person's: a site not added, "127.0.0.1"`)
	r.lacks(err.Error(), "/next", `"Next"`)
	r.allow("127.0.0.1")
	r.lists(r.ok(r.Read(r.ctx, 1)), "1 2 3 4 5 6 7 8")

	// What a click opened may be a payment.
	got := r.ok(r.Click(r.ctx, r.ref(r.ok(r.Read(r.ctx, 1)), `link "Checkout"`)))
	r.has(got, "The next page", "Too many tabs are open: 9")
	r.lacks(got, "was closed")
	r.lists(got, "1 2 3 4 5 6 7 8 9")
}

func TestTheEndOfATaskLeavesWhatSomebodyUsed(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/opens"))
	r.opens(1, `link "Result"`)
	r.theirs(r.here+"/opens", r.here+"/form")
	page := r.ok(r.Read(r.ctx, 1))
	r.ok(r.Click(r.ctx, r.ref(page, `link "Result"`)))
	r.opens(1, `button "Pay in a window"`)
	// A link that leads nowhere is a button.
	r.opens(1, `link "Checkout"`)

	// 1 to 3 were there when the person had control, and 5 and 6 may be payments.
	kept, err := r.Close(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.lists(kept, "1 2 3 5 6")
	r.has(kept, `Tab 3, signed-in, the person's: "Form"`, `Tab 5, signed-in, pressed: "Next"`)

	// The next task leaves their pages as they are too.
	got := r.ok(r.Open(r.ctx, r.here+"/home"))
	r.lists(got, "1 2 3 5 6 7")
	r.has(got, `"Opens"`, `"Form"`)
}

// titled gives a tab a title to tell it by. Its number says nothing, as Chrome
// lists new tabs in no order.
func (r *rig) titled(id, title string) {
	r.t.Helper()
	var ok bool
	r.onPage(id, "function() { this.title = "+strconv.Quote(title)+"; return true }", &ok)
}

func (r *rig) shows(text, title string) {
	r.t.Helper()
	if !regexp.MustCompile(`(?m)^Tab \d+ \(shown\),.*: ` + strconv.Quote(title) + `$`).MatchString(text) {
		r.t.Errorf("%s is not the tab shown in:\n%s", title, text)
	}
}

func TestClaudeGoesOnInTheVeryTabThatWasLeft(t *testing.T) {
	r := newRig(t)
	next := r.here + "/next"
	r.ok(r.Open(r.ctx, next))
	ids := r.visits(next, next)
	r.titled(ids[0], "Left")
	r.titled(ids[1], "Later")
	// The last one is in front, as when a page opens a tab at the last moment.
	r.attach(ids[0])
	r.shows(r.ok(r.Read(r.ctx, 1)), "Left")
	var seen string
	r.onPage(ids[0], `function() { return this.visibilityState }`, &seen)
	if seen != "visible" {
		t.Errorf("the tab is %s in Chrome", seen)
	}

	r.Detach()
	r.attach(ids[1])
	got := r.ok(r.Read(r.ctx, 1))
	r.shows(got, "Later")
	if address, target, err := r.Tab(r.ctx); address != next || target != ids[1] || err != nil {
		t.Errorf("Tab = %q, %q, %v, want %q", address, target, err, ids[1])
	}
	r.lists(got, "1 2 3")
	r.lacks(got, "could not be told")
}

func TestAPopUpAtItsOpenersAddressIsTheTabThatWasLeft(t *testing.T) {
	r := newRig(t)
	next := r.here + "/next"
	opener := r.visits(next)[0]
	var opened bool
	r.onPage(opener, `function() { return !!this.defaultView.open(this.URL, '', 'popup,width=300,height=300') }`, &opened)
	popup := ""
	for popup == "" && r.ctx.Err() == nil {
		if id := r.tab(next); id != opener {
			popup = id
		}
	}
	for title, id := range map[string]string{"Pop-up": popup, "Opener": opener} {
		r.Detach()
		r.titled(id, title)
		r.attach(id)
		r.shows(r.ok(r.Read(r.ctx, 1)), title)
	}
}

func TestATabThatHangsIsStillTheOneThatWasLeft(t *testing.T) {
	r := newRig(t)
	next := r.here + "/next"
	ids := r.visits(next, next)
	r.titled(ids[1], "Left")
	var ok bool
	r.onPage(ids[1], `function() { setTimeout(() => { for (;;); }); return true }`, &ok)
	r.attach(ids[1])
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "The page does not answer.")
	r.shows(got, "Left")
	if tabs(got) != 2 {
		t.Errorf("tabs:\n%s", got)
	}
}

func TestATabThatCannotBeToldIsNotTakenInSilence(t *testing.T) {
	const unknown = "could not be told"
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/next"))
	r.Detach()
	r.attach("")
	r.lacks(r.ok(r.Read(r.ctx, 1)), unknown) // there is no other
	r.visits(r.here + "/next")
	r.attach("gone")
	r.has(r.ok(r.Read(r.ctx, 1)), unknown)
}

func TestWhereThePersonWentIsNotTold(t *testing.T) {
	r := newRig(t)
	r.theirs(r.here+"/next", r.there+"/other", r.here+"/next")
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "1 tab(s) on sites they did not add were closed")
	r.lacks(got, "localhost", "Title elsewhere", "/other")
}

// ends finishes a task.
func (r *rig) ends() string {
	r.t.Helper()
	return r.ok(r.Close(r.ctx))
}

func TestWhereTheTabLeftIsNotKnownTheOneOnTheScreenIsRead(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/next"))
	r.visits(r.here+"/opens", r.here+"/form")
	r.attach("")
	got := r.ok(r.Read(r.ctx, 1))
	r.shows(got, "Form")
	r.has(got, "could not be told")
}

func TestATabThatHasNotLoadedYetIsGoneToAndWaitedFor(t *testing.T) {
	r := newRig(t)
	next, late := r.here+"/next", r.here+"/late"
	r.ok(r.Open(r.ctx, next))
	r.Detach()
	p := r.person()
	defer p.Close()
	if _, err := p.Browser().CreateTarget(r.ctx, late, "", false); err != nil {
		t.Fatal(err)
	}
	r.attach(r.tab(next))
	list := numbered(r.ok(r.Read(r.ctx, 1)))
	n, _ := strconv.Atoi(list[strings.LastIndex(list, " ")+1:])
	r.mu.Lock()
	r.asked = func() { go func() { r.when <- struct{}{} }() }
	r.mu.Unlock()
	r.has(r.ok(r.SwitchTab(r.ctx, n)), "Address: "+strconv.Quote(late), "It came late", fmt.Sprintf("Tab %d (shown)", n))
}

func TestTheBrowserIsNeverFullForANewTask(t *testing.T) {
	r := newRig(t)
	opens := func(after string) {
		t.Helper()
		r.ends()
		r.allow()
		got := r.ok(r.Open(r.ctx, r.here+"/next"))
		r.has(got, "Window: clean")
		if tabs(got) > 8+strings.Count(got, "was closed") {
			t.Errorf("after %s:\n%s", after, got)
		}
		r.ends()
		r.allow("127.0.0.1")
	}
	for range 9 {
		page := r.ok(r.Open(r.ctx, r.here+"/opens"))
		r.ok(r.Click(r.ctx, r.ref(page, `button "Nothing"`)))
		r.ends()
	}
	opens("a press in each task")

	// Another gate knows of none of the tabs.
	r.Detach()
	r.Driver = r.another()
	r.has(r.ok(r.Read(r.ctx, 1)), "(shown), signed-in, left from before")
	opens("a new start")

	for i := range 9 {
		address := fmt.Sprintf("%s/next?%d", r.here, i)
		r.theirs(address, address)
		r.ends()
	}
	opens("a hand-back in each task")
}

func TestWhatEarlierTasksLeftIsClosedInTurn(t *testing.T) {
	r := newRig(t)
	next := r.here + "/next"
	r.ok(r.Read(r.ctx, 1))
	r.theirs(next, next) // 1 is Chrome's own, and 2 theirs
	r.ends()
	page := r.ok(r.Open(r.ctx, r.here+"/opens")) // in 1, which is empty
	r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}}, false))
	r.ends()
	for range 2 { // 3 and 4
		r.ok(r.Open(r.ctx, r.here+"/opens"))
		r.ok(r.Press(r.ctx, "Escape"))
		r.ends()
	}
	page = r.ok(r.Open(r.ctx, r.here+"/opens")) // 5, of this task
	r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}}, false))
	r.has(r.ok(r.Read(r.ctx, 1)), "Tab 1, signed-in, left from before, filled in", "Tab 2, signed-in, left from before, the person's",
		"Tab 3, signed-in, left from before, pressed", "Tab 5 (shown), signed-in, filled in")
	for range 3 {
		r.lacks(r.opens(5, `link "Result"`), "was closed")
	}
	for _, closed := range []string{
		`Tab 3, signed-in, left from before, pressed: "Opens" was closed to make room, as the browser has memory for 8 tabs.` + "\n",
		`Tab 4, `,
		`Tab 1, signed-in, left from before, filled in: "Opens" was closed to make room, as the browser has memory for 8 tabs. Tell the person.`,
		`Tab 2, signed-in, left from before, the person's: "Next" was closed to make room, as the browser has memory for 8 tabs. Tell the person.`,
		`Tab 6, signed-in: "Next" was closed`,
	} {
		r.has(r.opens(5, `link "Result"`), closed)
	}
}

func TestATabThatThePersonHadControlOfIsNotClosedUnsaid(t *testing.T) {
	r := newRig(t)
	next := r.here + "/next"
	r.ok(r.Open(r.ctx, r.here+"/opens"))
	r.ok(r.Press(r.ctx, "Escape"))
	r.ends() // 1 is of an earlier task from here on
	r.ok(r.Open(r.ctx, next))
	// They may have typed in any of the tabs before they left the last.
	r.theirs(next+"?left", next, next, next, next, next, next+"?left")
	r.ends()
	got := r.ok(r.Open(r.ctx, r.here+"/home"))
	r.has(got, `Tab 1, signed-in, left from before, the person's: "Opens" was closed to make room`, "Tell the person.")
	if n := tabs(got); n != 9 { // 8, and the line of the one that was closed
		t.Errorf("%d tabs in:\n%s", n, got)
	}
}

func TestATabThatWasActedOnIsNotClosedInItsTask(t *testing.T) {
	r := newRig(t)
	before := 0
	for name, do := range map[string]func(page string){
		"press_key": func(string) { r.ok(r.Press(r.ctx, "Tab")) },
		"choose":    func(page string) { r.ok(r.Choose(r.ctx, r.ref(page, `combobox "Size"`), "Large")) },
		"answer_dialog": func(page string) {
			r.ok(r.Click(r.ctx, r.ref(page, `button "Ask"`)))
			// That the press is forgotten leaves the answer alone to say so.
			r.Forget()
			r.ok(r.AnswerDialog(r.ctx, false, ""))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r.t = t
			do(r.ok(r.Open(r.ctx, r.here+"/uses")))
			kept := r.ends()
			if tabs(kept) != before+1 {
				t.Errorf("only these were kept:\n%s", kept)
			}
			before = tabs(kept)
		})
	}
	r.t = t
}

func TestABlankTabIsNobodysWork(t *testing.T) {
	r := newRig(t)
	r.allow()
	got := r.ok(r.Open(r.ctx, r.here+"/next"))
	r.has(got, "Window: clean")
	r.lists(got, "2")

	// Nor is one that the person left, and it goes first and without a word.
	r.ends()
	r.allow("127.0.0.1")
	next := r.here + "/next"
	r.theirs(next, next, next, next, next, next, next, next)
	r.allow()
	got = r.ok(r.Open(r.ctx, next))
	r.has(got, "Window: clean")
	r.lacks(got, "was closed", "about:blank", "New Tab")
	if tabs(got) != 8 {
		t.Errorf("tabs:\n%s", got)
	}
}

func TestATabThatStillWaitsForItsPageIsNotTakenForBlank(t *testing.T) {
	r := newRig(t)
	opened := func() {
		t.Helper()
		r.ok(r.Open(r.ctx, r.here+"/opener"))
		r.when <- struct{}{}
		for tabs(r.ok(r.Read(r.ctx, 1))) != 2 && r.ctx.Err() == nil {
		}
	}
	opened()
	// Another gate knows of no press.
	r.Detach()
	r.Driver = r.another()
	r.attach(r.tab(r.here + "/opener"))
	if got := r.ok(r.Read(r.ctx, 1)); tabs(got) != 2 {
		t.Errorf("not listed:\n%s", got)
	}
	r.ends()

	// Nor does anything say who opened it, once that page is gone.
	r.Detach()
	empty(t, r.url)
	r.Driver = r.another()
	opened()
	page := r.ok(r.Read(r.ctx, 1))
	r.brings(r.here + "/next")
	shown, _ := strconv.Atoi(numbered(page)[:1])
	got := r.ok(r.CloseTab(r.ctx, shown))
	if tabs(got) != 2 {
		t.Errorf("not listed:\n%s", got)
	}
}

func TestATabWithADialogOrWithNoAnswerIsNotClosed(t *testing.T) {
	r := newRig(t)
	address := r.here + "/uses"
	page := r.ok(r.Open(r.ctx, address))
	r.has(r.ok(r.Click(r.ctx, r.ref(page, `button "Ask"`))), "A dialog is open")
	id := r.tab(address)
	r.ok(r.Open(r.ctx, r.here+"/next"))
	if _, err := r.CloseTab(r.ctx, 1); err == nil || !strings.Contains(err.Error(), "shows a dialog") {
		t.Errorf("a tab with a dialog: %v", err)
	}
	r.ok(r.SwitchTab(r.ctx, 1))
	r.ok(r.AnswerDialog(r.ctx, false, ""))

	r.Detach()
	var ok bool
	r.onPage(id, `function() { setTimeout(() => { for (;;); }); return true }`, &ok)
	r.attach(r.tab(r.here + "/next"))
	if _, err := r.CloseTab(r.ctx, 1); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Errorf("a tab that hangs: %v", err)
	}
	r.lists(r.ok(r.Read(r.ctx, 1)), "1 2")
}

func TestTheCleanWindowOpensAgainAfterItsLastTab(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/home"))
	r.allow()
	r.lists(r.ok(r.Open(r.ctx, r.here+"/next")), "1 2")
	r.ok(r.CloseTab(r.ctx, 2))
	r.has(r.ok(r.Open(r.ctx, r.here+"/next")), "Window: clean", "The next page")
}

func TestAPageThatCrashedMeanwhileIsSaidToHaveCrashed(t *testing.T) {
	r := newRig(t)
	address := r.here + "/form"
	r.ok(r.Open(r.ctx, address))
	id := r.tab(address)
	r.Detach()
	r.crash(address)
	r.attach(id)
	r.has(r.ok(r.Read(r.ctx, 1)), "the page crashed", address)
	page := r.ok(r.Open(r.ctx, r.here+"/uses"))
	r.lists(page, "2")
	// Its events are heard again too.
	r.has(r.ok(r.Click(r.ctx, r.ref(page, `button "Ask"`))), "A dialog is open")
}

func TestACallThatIsCutOffFindsNoPageWithAnError(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/next"))
	ctx, cancel := context.WithCancel(r.ctx)
	cancel()
	if found, err := r.PageShown(ctx); found || !errors.Is(err, context.Canceled) {
		t.Errorf("found %v, %v", found, err)
	}
}

func TestATabIsClosedByItsNumberUnlessItIsTheLast(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/opens"))
	if _, err := r.CloseTab(r.ctx, 1); err == nil || !strings.Contains(err.Error(), "last") {
		t.Errorf("the last tab: %v", err)
	}
	r.opens(1, `link "Result"`)
	got := r.ok(r.CloseTab(r.ctx, 2))
	r.has(got, "Address: "+strconv.Quote(r.here+"/opens"))
	r.lists(got, "1")
	// A number is not given twice.
	r.lists(r.opens(1, `link "Result"`), "1 3")
	if _, err := r.CloseTab(r.ctx, 2); err == nil {
		t.Error("a tab that is gone was closed")
	}
}

func TestClosingATabLeavesItsQuestionOpen(t *testing.T) {
	r := newRig(t)
	r.allow("127.0.0.1", "localhost")
	leave := func(site string) {
		page := r.ok(r.Open(r.ctx, site+"/leave"))
		r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}}, false))
	}
	leave(r.here)
	r.theirs(r.here+"/next", r.here+"/next")
	got := r.ok(r.CloseTab(r.ctx, 1))
	r.has(got, "A dialog is open (beforeunload)", "Address: "+strconv.Quote(r.here+"/leave"))
	r.lists(r.ok(r.AnswerDialog(r.ctx, false, "")), "1 2")
	r.ok(r.CloseTab(r.ctx, 1))
	got = r.ok(r.AnswerDialog(r.ctx, true, ""))
	r.has(got, "The next page")
	r.lists(got, "2")

	// Nor is it told of a site not added, or answered.
	leave(r.there)
	r.theirs(r.there+"/leave", r.here+"/next")
	r.allow("127.0.0.1")
	if _, err := r.CloseTab(r.ctx, 2); err == nil || !strings.Contains(err.Error(), "ask them to close it") {
		t.Errorf("a site not added: %v", err)
	}
	r.lists(r.ok(r.Read(r.ctx, 1)), "2 3")
}

func TestARefusedNewWindowLeavesClaudeWhereItWas(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/next"))
	r.theirs(r.here+"/opens", r.here+"/opens")
	page := r.ok(r.Read(r.ctx, 1))
	got := r.ok(r.Click(r.ctx, r.ref(page, `button "Pop elsewhere"`)))
	r.has(got, `"localhost" is not a site the person added`, "Address: "+strconv.Quote(r.here+"/opens"), "Tab 2 (shown)")
	r.lists(got, "1 2")
}

func TestANewWindowThatASitesWorkerAnswersForIsClosed(t *testing.T) {
	r := newRig(t)
	r.allow("127.0.0.1", "localhost")
	r.ok(r.Open(r.ctx, r.there+"/worker"))
	r.hears("ready")
	home := r.ok(r.Open(r.ctx, r.here+"/home"))
	r.allow("127.0.0.1")
	got := r.ok(r.Click(r.ctx, r.ref(home, `button "Pop elsewhere"`)))
	r.has(got, `"localhost" is not a site the person added`)
	r.lacks(got, "from the worker")
	for !strings.Contains(got, "Address: "+strconv.Quote(r.here+"/home")) && r.ctx.Err() == nil {
		got = r.ok(r.Read(r.ctx, 1))
	}
	r.lists(got, "1")
}

func TestAClockThatRunsInANameIsNoOtherName(t *testing.T) {
	r := newRig(t)
	now := time.Date(2027, 3, 4, 12, 0, 0, 0, time.UTC)
	r.SetClock(func() time.Time { return now }, func(long time.Duration) {
		now = now.Add(long)
		r.step()
	})
	address := r.here + "/clock"
	r.has(r.ok(r.Open(r.ctx, address)), "Pay now 10:00")
	for button, name := range map[string]string{
		"pay": `button "Pay now 10:00"`, "train": `button "Train 08:30"`,
		"price": `button "Reserve for 90`, "fast": `button "Left: 100"`, "jump": `button "Held 10:00"`,
	} {
		page := r.ok(r.Open(r.ctx, address))
		now = now.Add(9 * time.Second)
		r.step()
		got, err := r.Click(r.ctx, r.ref(page, name))
		if button == "pay" {
			r.has(r.ok(got, err), "pressed Pay now")
		} else if !errors.Is(err, drive.ErrStale) {
			t.Errorf("%s: %v", button, err)
		}
	}
}

func TestACardIsNotGivenAndAPictureIs(t *testing.T) {
	r := newRig(t)
	got := r.ok(r.Open(r.ctx, r.here+"/card"))
	r.has(got, `textbox "Card number" value "1234" (card number, filled`,
		`textbox "Security code" (card security code, filled)`, `textbox "Code" (card security code, filled)`,
		`textbox "On the back" (card security code, empty)`, `textbox "Box one" (card number, filled`,
		// Only in the field itself.
		"Order 6543 of table 987")
	r.lacks(got, "4111", "5500")
	if _, err := r.Picture(r.ctx); err != nil {
		t.Errorf("no picture of a page to pay on: %v", err)
	}
}

// leaves has the person go to an address that has no page for them, and give back there.
func (r *rig) leaves(address string) {
	r.t.Helper()
	tab := r.visits(r.here + "/form")[0]
	p := r.person()
	s, err := p.Session(r.ctx, tab)
	if err != nil {
		r.t.Fatal(err)
	}
	_ = s.Navigate(r.ctx, address) // back once it has failed, or the answer is there
	p.Close()
	r.attach(tab)
}

func TestAnAddressThatTheProxyRefusesDidNotLoad(t *testing.T) {
	for _, path := range []string{"/refused", "/refused#part"} {
		t.Run(path, func(t *testing.T) {
			r := newRig(t)
			if _, err := r.Open(r.ctx, r.here+path); err == nil || !strings.Contains(err.Error(), "net::ERR_HTTP_RESPONSE_CODE_FAILURE") {
				t.Errorf("opened: %v", err)
			}
			got := r.ok(r.Read(r.ctx, 1))
			r.has(got, "did not load", strconv.Quote(r.here+path), "private network")
			r.lacks(got, "Page, part")
			if page, _ := r.Front(); page.Loaded || page.URL != r.here+path {
				t.Errorf("in front: %+v", page)
			}

			// Nor where the person left it, on a site not added.
			r.leaves(r.there + "/refused?who=sam")
			got = r.ok(r.Read(r.ctx, 1))
			r.has(got, "did not load", `"localhost"`)
			r.lacks(got, "ask_person", "open_page to see it", "who=sam")
		})
	}
}

func TestAFormsAnswerThatChromeDidNotKeepIsNotSaidToBeOutOfReach(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/book"))
	taken := r.ok(r.Click(r.ctx, r.ref(page, `button "Book it"`)))
	r.has(taken, "Payment taken")
	r.ok(r.Click(r.ctx, r.ref(taken, `link "Next"`)))
	is := func(got string) {
		t.Helper()
		r.has(got, "the form was sent", "look what came of it", strconv.Quote(r.here+"/book"), "(shown), signed-in, pressed, a sent form's answer that is gone")
		r.lacks(got, "could not be reached", "may be down", "did not load")
	}
	is(r.ok(r.Back(r.ctx)))
	if _, err := r.Press(r.ctx, "Enter"); err == nil || !strings.Contains(err.Error(), "the form was sent") {
		t.Errorf("pressed there: %v", err)
	}

	// Told so on a connection that did not see it go, and in the list from another tab.
	lost := r.tab(r.here + "/book")
	r.visits(r.here + "/next")
	r.attach(r.tab(r.here + "/next"))
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "The next page", "a sent form's answer that is gone: \"127.0.0.1\"")
	r.lacks(got, "did not load")
	// Claude can go to it, and then reads what it was told.
	n, _ := strconv.Atoi(regexp.MustCompile(`Tab (\d+), .*answer that is gone`).FindStringSubmatch(got)[1])
	for _, got := range []string{r.ok(r.SwitchTab(r.ctx, n)), r.ok(r.Read(r.ctx, 1))} {
		r.has(got, "the form was sent", fmt.Sprintf("Tab %d (shown)", n))
	}
	r.Detach()
	r.attach(lost)
	got = r.ok(r.Read(r.ctx, 1))
	r.has(got, "the form was sent", "look what came of it")
	r.lacks(got, "could not be reached")

	// Nor is more told of it on a site not added.
	r.allow()
	got = r.ok(r.Read(r.ctx, 1))
	r.has(got, "the form was sent", "look what came of it")
	r.lacks(got, "/book")
	if n := r.booked.Load(); n != 1 {
		t.Errorf("the form was sent %d times", n)
	}
}

func TestAPageThatDidNotLoadIsToldByWhereItWasToGo(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/next"))
	dead := "http://127.0.0.1:81/rooms"
	if _, err := r.Open(r.ctx, dead); err == nil {
		t.Fatal("something is there")
	}
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "did not load", strconv.Quote(dead), `(shown), signed-in, did not load: "127.0.0.1"`)
	r.lacks(got, "not added")

	r.leaves("http://nowhere.invalid/?who=sam")
	got = r.ok(r.Read(r.ctx, 1))
	r.has(got, "did not load", `"nowhere.invalid" could not be reached`, `did not load: a site not added, "nowhere.invalid"`)
	r.lacks(got, "who=sam", "ask_person", "open_page to see it")
}
