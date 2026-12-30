package drive_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser-mcp/internal/cdp"
	"browser-mcp/internal/drive"
)

// hears waits until the page tells the site something.
func (r *rig) hears(want string) {
	r.t.Helper()
	select {
	case got := <-r.said:
		if got != want {
			r.t.Fatalf("the site was told %q, want %q", got, want)
		}
	case <-r.ctx.Done():
		r.t.Fatalf("the site was never told %q", want)
	}
}

// step lets a page that waits for /when go on, and waits until it has.
func (r *rig) step() {
	r.t.Helper()
	select {
	case r.when <- struct{}{}:
	case <-r.ctx.Done():
		r.t.Fatal("the page does not wait")
	}
	r.hears("changed")
}

func TestAClickPressesNothingButWhatWasAskedFor(t *testing.T) {
	r := newRig(t)
	// Under a bar that stays at the bottom, in the page and in frames of its own and of another site.
	for element, want := range map[string]string{
		`button "Row 25"`: "row pressed", `button "Near"`: "near clicked", `button "Far"`: "far clicked",
	} {
		page := r.ok(r.Open(r.ctx, r.here+"/covered"))
		got := r.ok(r.Click(r.ctx, r.ref(page, element)))
		r.has(got, want)
		r.lacks(got, "booked")
	}

	page := r.ok(r.Open(r.ctx, r.here+"/covered"))
	_, err := r.Click(r.ctx, r.ref(page, `button "Under"`))
	if err == nil || !strings.Contains(err.Error(), "cover") {
		t.Errorf("a click on what is covered: %v", err)
	}
	r.has(r.ok(r.Read(r.ctx, 1)), "nothing yet")
}

func TestOrdinaryControlsArePressed(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/ordinary"))
	for _, c := range [][2]string{
		{`checkbox "Breakfast"`, "breakfast"},
		{`checkbox "Parking"`, "parking"},
		{`checkbox "Sauna"`, "sauna"},
		{`button "Save"`, "heart"},
		{`button "Component"`, "component"},
		{`link "See the room"`, "stretched"},
		{`checkbox "I agree`, "terms"},
		{`button "Whole card"`, "card"},
		{`button "Pay in card"`, "nested"},
		{`link "A link of so many words`, "wrapped"},
	} {
		got, err := r.Click(r.ctx, r.ref(page, c[0]))
		if err != nil {
			t.Errorf("%s: %v", c[0], err)
			continue
		}
		r.has(got, `"pressed `+c[1]+`"`)
	}
	got := r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Town"`), Value: "Lisbon"}}, false))
	r.has(got, `"pressed town Lisbon"`)

	r.ok(r.Click(r.ctx, r.ref(page, `button "Slide"`)))
	r.has(r.ok(r.Click(r.ctx, r.ref(page, `button "Mover"`))), `"pressed mover"`)
}

func TestFillingPressesNoButton(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/pay"))
	name := drive.Field{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}
	if _, err := r.Fill(r.ctx, []drive.Field{name, {Ref: r.ref(page, `button "Pay now"`), Value: "x"}}, true); err == nil {
		t.Error("a button was filled")
	}
	// Nor is a field before the wrong one filled.
	r.lacks(r.ok(r.Read(r.ctx, 1)), `"paid"`, `"Sam"`)

	// Enter is for the field, wherever the page has moved the focus.
	got := r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Voucher"`), Value: "TEN"}}, true))
	r.has(got, "nothing yet", `value "TEN"`)
	// And for no other page than the field's.
	got = r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Post code"`), Value: "1"}}, true))
	r.has(got, "The next page")
}

func TestTheKeysOfAFilledFieldAreHeard(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/typed"))
	for _, c := range []struct{ field, value, want string }{
		{`textbox "Station"`, "Cork", "Cork"},
		{`spinbutton "Nights"`, "12.5", "12.5"},
		{`textbox "Short"`, "abcdef", "abcd"},
		{`textbox "Card"`, "12345678", "1234 5678"},
		{`textbox "Digits"`, "12345", "12345"},
		{`textbox "Pincode"`, "560001", "[hidden]"},
		{`textbox "Note"`, "one\ntwo", "one\\\\ntwo"},
		{`textbox "Free"`, "words", "words"},
	} {
		got := r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, c.field), Value: c.value}}, false))
		name := strings.Trim(strings.SplitN(c.field, " ", 2)[1], `"`)
		r.has(got, "after a key: "+name+" holds "+c.want+" and has the focus")
		r.lacks(got, "sent", "untrusted")
	}
	r.has(r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `Date "Day"`), Value: "2027-03-01"}}, false)), `2027-03-01`)
}

func TestANumberMeansWhatItMeantWhenItWasGiven(t *testing.T) {
	r := newRig(t)
	address := r.here + "/changes"
	page := r.ok(r.Open(r.ctx, address))
	end := r.ok(r.Read(r.ctx, 2))
	last := r.ref(end, `button "Last A 100"`)
	// The numbers of the first Book, of the hotel on the quay, and of the first Reserve.
	book, one, flat := r.ref(page, `button "Book"`), r.ref(page, `button "Book A 100"`), r.ref(page, `button "Reserve"`)

	r.step()
	page = r.ok(r.Click(r.ctx, book))
	r.has(page, "booked Hotel Quay")

	r.step()
	for name, n := range map[string]int{"another name": one, "another row": book, "other words before it": flat} {
		if _, err := r.Click(r.ctx, n); !errors.Is(err, drive.ErrStale) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Read again, a number means what was just said, and no more than was said.
	page = r.ok(r.Read(r.ctx, 1))
	if _, err := r.Click(r.ctx, last); !errors.Is(err, drive.ErrStale) {
		t.Errorf("one that changed in a part not given: %v", err)
	}
	r.has(r.ok(r.Click(r.ctx, r.ref(page, `button "Book B 300"`))), "booked Book B 300")
}

func TestNumbersAreNotGivenTwice(t *testing.T) {
	r := newRig(t)
	pay := r.ref(r.ok(r.Open(r.ctx, r.here+"/pay")), `button "Pay now"`)
	r.Detach()
	r.ok(r.Open(r.ctx, r.here+"/next"))
	if _, err := r.Click(r.ctx, pay); !errors.Is(err, drive.ErrStale) {
		t.Errorf("a number of before the connection was made again: %v", err)
	}
}

func TestEveryAddressOnTheWayOfClaudesPageIsPassedOn(t *testing.T) {
	r := newRig(t)
	var mu sync.Mutex
	var passed []string
	d := drive.New(drive.Options{URL: r.url, Added: func(string) bool { return true }, Passed: func(address string) {
		mu.Lock()
		defer mu.Unlock()
		passed = append(passed, address)
	}})
	defer d.Detach()
	seen := func(address string) bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(passed, address)
	}
	r.ok(d.Open(r.ctx, r.here+"/go"))
	page := r.ok(d.Open(r.ctx, r.here+"/opens"))
	r.ok(d.Click(r.ctx, r.ref(page, `link "Result"`)))
	// One that the site's own worker answers is asked of no server.
	r.ok(d.Open(r.ctx, r.there+"/worker"))
	r.hears("ready")
	r.ok(d.Open(r.ctx, r.there+"/worked"))
	r.ok(d.SwitchTab(r.ctx, 1))
	r.ok(d.Open(r.ctx, r.here+"/home"))
	for _, address := range []string{r.here + "/go", r.there + "/other", r.here + "/next", r.there + "/worked"} {
		if !seen(address) {
			t.Errorf("%s is not among %q", address, passed)
		}
	}

	// What another tab does by itself says nothing of where Claude goes.
	p := r.person()
	s, err := p.Session(r.ctx, r.tab(r.there+"/worked"))
	if err == nil {
		err = s.Navigate(r.ctx, r.here+"/form")
	}
	if err != nil {
		t.Fatal(err)
	}
	if seen(r.here + "/form") {
		t.Error("the address of another tab was passed on")
	}
}

func TestABlockedLinkSaysItsAddress(t *testing.T) {
	r := newRig(t)
	home := r.ok(r.Open(r.ctx, r.here+"/home"))
	got := r.ok(r.Click(r.ctx, r.ref(home, `link "Elsewhere"`)))
	r.has(got, strconv.Quote(r.there+"/other"))
}

func TestAnAddressChromeTakesIsOfItsSite(t *testing.T) {
	r := newRig(t)
	r.has(r.ok(r.Open(r.ctx, r.here+"/a%-b")), "Window: signed-in", "Address: "+strconv.Quote(r.here+"/a%-b"))
}

func TestAnAddressThatGivesNoPageIsSaid(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/next"))
	r.has(r.ok(r.Open(r.ctx, r.here+"/nothing")), "gave no page", "The next page")
	// A site not added is another matter, and is said by itself.
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/go")), "gave no page")
}

func TestThePagesOwnRequestOutlivesItsDismissedDialog(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/asks"))
	r.ok(r.Click(r.ctx, r.ref(page, `button "Ask"`)))
	if err := r.DismissDialog(r.ctx); err != nil {
		t.Fatal(err)
	}
	go func() {
		select {
		case r.when <- struct{}{}:
		case <-r.ctx.Done():
		}
	}()
	r.hears("kept")
}

func TestADialogOfASiteNotAddedIsNotToldAndBlocksNothing(t *testing.T) {
	r := newRig(t)
	r.allow("127.0.0.1", "localhost")
	page := r.ok(r.Open(r.ctx, r.there+"/asks"))
	r.has(r.ok(r.Click(r.ctx, r.ref(page, `button "Ask"`))), "Cancel the booking of Sam?")
	r.allow("127.0.0.1")

	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, `"localhost" is not a site the person added`)
	r.lacks(got, "Sam", "/asks")
	var blocked *drive.Blocked
	if _, err := r.AnswerDialog(r.ctx, true, ""); !errors.As(err, &blocked) {
		t.Errorf("its answer: %v", err)
	}
	r.has(r.ok(r.Open(r.ctx, r.here+"/next")), "Window: signed-in", "The next page")
}

func TestASiteNotAddedThatItsWorkerAnsweredForIsLeft(t *testing.T) {
	r := newRig(t)
	r.allow("127.0.0.1", "localhost")
	r.ok(r.Open(r.ctx, r.there+"/worker"))
	r.hears("ready")
	home := r.ok(r.Open(r.ctx, r.here+"/home"))
	r.allow("127.0.0.1")

	got := r.ok(r.Click(r.ctx, r.ref(home, `link "Elsewhere"`)))
	r.has(got, `"localhost" is not a site the person added`)
	r.lacks(got, "from the worker")
	for {
		if address, _ := r.Where(); address == "about:blank" {
			return
		} else if r.ctx.Err() != nil {
			t.Fatalf("the signed-in window was left at %s", address)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestATabThatIsSlowToCloseIsNotShownAgain(t *testing.T) {
	r := newRig(t)
	c, err := cdp.Dial(r.ctx, r.url, cdp.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Browser().CreateTarget(r.ctx, r.there+"/slow", "", false); err != nil {
		t.Fatal(err)
	}
	for loaded := false; !loaded && r.ctx.Err() == nil; {
		targets, _ := c.Browser().GetTargets(r.ctx)
		for _, info := range targets {
			loaded = loaded || info.Title == "Slow to go"
		}
	}
	c.Close()
	if err := r.Attach(r.ctx, r.tab("about:blank")); err != nil {
		t.Fatal(err)
	}
	if got := r.ok(r.Read(r.ctx, 1)); tabs(got) != 1 {
		t.Errorf("tabs:\n%s", got)
	}
}

func TestNoPictureOfASiteThatWasTakenAwayMeanwhile(t *testing.T) {
	r := newRig(t)
	var left atomic.Int64
	left.Store(1 << 30)
	d := drive.New(drive.Options{URL: r.url, Added: func(string) bool { return left.Add(-1) >= 0 }})
	defer d.Detach()
	r.ok(d.Open(r.ctx, r.here+"/next"))
	left.Store(1)
	var blocked *drive.Blocked
	if picture, err := d.Picture(r.ctx); !errors.As(err, &blocked) || picture != nil {
		t.Errorf("%d bytes, %v", len(picture), err)
	}
}

func TestAnActThatReachedThePageIsNotCalledUndone(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/pay"))
	ctx, cancel := context.WithCancel(r.ctx)
	failed := make(chan error, 1)
	go func() {
		_, err := r.Click(ctx, r.ref(page, `button "Pay now"`))
		failed <- err
	}()
	r.hears("paid")
	cancel()
	var sent *drive.Sent
	if err := <-failed; !errors.As(err, &sent) {
		t.Errorf("err = %v", err)
	}
	// What was refused before it was sent is another matter.
	if _, err := r.Click(ctx, r.ref(page, `button "Pay now"`)); err == nil || errors.As(err, &sent) {
		t.Errorf("a click never sent: %v", err)
	}
}

func TestAPageThatShowsLittleBesideItsNoticeIsWaitedForWhileItsScriptsCome(t *testing.T) {
	r := newRig(t)
	r.has(r.ok(r.Open(r.ctx, r.here+"/hollow?/later")), "and here they are")
	// Where the page is there under the notice, a script that never comes is no matter.
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/hollow?/hang|filled")), "still looks unfinished")
}

func TestAScriptThatWillNotComeDoesNotMakeAShortPageUnfinished(t *testing.T) {
	r := newRig(t)
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/thanks")), "still looks unfinished")
	r.SetClock(func() time.Time { return time.Now().Add(time.Minute) }, nil)
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/hollow?/hang")), "still looks unfinished")
}

func TestAPageThatStillLoadsIsWaitedForWhenItIsReadAtOnce(t *testing.T) {
	r := newRig(t)
	r.has(r.ok(r.Open(r.ctx, r.here+"/coming")), "Loading your results...", "still looks unfinished")
	// The results come only after the read has looked at the page once.
	var looks atomic.Int32
	r.SetClock(func() time.Time {
		if looks.Add(1) == 2 {
			r.when <- struct{}{}
		}
		return time.Now()
	}, nil)
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "forty rooms found")
	r.lacks(got, "unfinished")
}
