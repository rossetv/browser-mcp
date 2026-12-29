package wheel

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"browser-mcp/internal/wire"
)

// popping is a hand whose page in front was opened by another, in a window of its own or not.
type popping struct {
	*fake
	window bool
}

func (h popping) State(ctx context.Context) (wire.State, error) {
	s, err := h.fake.State(ctx)
	if s.Page != nil {
		s.Page.Popup, s.Page.Window = true, h.window
	}
	return s, err
}

func TestATabOpenedByAPageIsAddedAndAPopUpWindowIsNot(t *testing.T) {
	const google = "https://accounts.google.com/o/auth"
	for name, x := range map[string]struct {
		screen string
		window bool
		adds   []string
	}{
		"a tab":                  {"https://bayrooms.example/in", false, []string{"harbourstays.example", "bayrooms.example"}},
		"a window":               {"https://bayrooms.example/in", true, []string{"harbourstays.example"}},
		"a provider in a tab":    {google, false, []string{"harbourstays.example"}},
		"a provider in a window": {google, true, []string{"harbourstays.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.hand = popping{r.f, x.window}
			r.take("harbourstays.example")
			r.f.screen = x.screen
			if got := r.View("p1", &wire.Page{URL: x.screen, Popup: true, Window: x.window}).Adds; !slices.Equal(got, x.adds) {
				t.Errorf("Adds = %q, want %q", got, x.adds)
			}
			r.must(r.Give(ctx, "p1"))
			if !slices.Equal(r.sites, x.adds) {
				t.Errorf("sites added = %q, want %q", r.sites, x.adds)
			}
		})
	}
}

func TestAProviderIsAddedWhenClaudeOpenedItUnderAnyOfItsNames(t *testing.T) {
	const google, shop = "https://accounts.google.com/signin", "https://harbourstays.example/"
	for name, x := range map[string]struct {
		opened string
		passed []string
		lands  string
		adds   []string
	}{
		"its own name":                       {"https://google.com/", nil, google, []string{"google.com"}},
		"its mail's name":                    {"https://gmail.com/", nil, google, []string{"google.com"}},
		"its old name":                       {"https://twitter.com/", nil, "https://x.com/login", []string{"x.com"}},
		"its old name, which stays":          {"https://twitter.com/", nil, "https://twitter.com/login", []string{"twitter.com"}},
		"a second name, seen on the way":     {"https://www.icloud.com/", []string{"https://www.icloud.com/"}, "https://idmsa.apple.com/", []string{"apple.com"}},
		"its own pages on the way":           {"https://google.com/", []string{google, "https://www.google.com/search"}, google, []string{"google.com"}},
		"a shop that sends on to it":         {shop, []string{shop, google}, google, []string{}},
		"a shop between its page and itself": {"https://google.com/", []string{"https://www.google.com/url", shop, google}, google, []string{}},
		"a shop that sends on by its mail":   {shop, []string{"https://gmail.com/", google}, google, []string{}},
	} {
		for _, byLink := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, by link %v", name, byLink), func(t *testing.T) {
				r := newRig(t)
				r.begin()
				r.Opened(r.task, x.opened)
				for _, address := range x.passed {
					r.Passed(address)
				}
				r.f.url, r.f.screen = x.lands, x.lands
				r.Visited(r.task, x.lands)
				if byLink {
					r.ask()
					r.must(r.Hello(ctx, "p1", r.asked))
				} else {
					r.take("")
				}
				if got := r.View("p1", &wire.Page{URL: x.lands}).Adds; !slices.Equal(got, x.adds) {
					t.Errorf("Adds = %q, want %q", got, x.adds)
				}
			})
		}
	}
}

func TestAnAddressTypedInControlIsOpenedAndAdded(t *testing.T) {
	r := newRig(t)
	r.take("harbourstays.example")
	r.f.took()
	r.must(r.Take(ctx, "p1", "accounts.google.com"))
	if got := r.f.took(); !slices.Equal(got, []string{"up", "open https://accounts.google.com"}) {
		t.Errorf("steps = %q", got)
	}
	want := []string{"google.com"}
	if got := r.View("p1", nil).Adds; !slices.Equal(got, want) {
		t.Errorf("Adds = %q, want %q", got, want)
	}
	r.restart()
	if got := r.View("", nil).Adds; !slices.Equal(got, want) {
		t.Errorf("Adds after a restart = %q, want %q", got, want)
	}

	// From a page without control it only moves control, as before.
	r.f.took()
	r.must(r.Hello(ctx, "p1", ""))
	r.must(r.Take(ctx, "p2", "bayrooms.example"))
	if got := r.f.took(); len(got) > 0 || !r.Mine("p2") {
		t.Errorf("steps = %q, Mine = %v", got, r.Mine("p2"))
	}
	if err := r.Take(ctx, "p2", "file:///etc/passwd"); err == nil || !r.View("p2", nil).Failed {
		t.Errorf("an address that is none: %v", err)
	}
	r.is(p)
}

func TestChromeIsNotRenewedUnderAnybodyAfterARestart(t *testing.T) {
	for name, x := range map[string]struct {
		before  func(*rig)
		renewed bool
	}{
		"nobody was there":   {func(*rig) {}, true},
		"Claude was at work": {func(r *rig) { r.begin(); r.must(r.use()) }, false},
		"Claude had ended":   {func(r *rig) { r.begin(); r.must(r.use()); r.must(r.Finish(ctx, r.task)) }, true},
		"the person had it":  {func(r *rig) { r.take("") }, false},
		"the person gave it back": {func(r *rig) {
			r.take("")
			r.Touch()
			r.must(r.Give(ctx, "p1"))
			r.begin()
			r.must(r.Finish(ctx, r.task))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			x.before(r)
			r.k.pass(5 * time.Minute)
			r.restart()
			r.f.took()
			r.must(r.Renew(ctx))
			if got := slices.Contains(r.f.took(), "restart"); got != x.renewed {
				t.Errorf("Chrome restarted: %v", got)
			}
			if x.renewed {
				return
			}
			r.k.pass(time.Hour)
			r.f.on["restart"] = func() {
				if r.act.TryLock() {
					r.act.Unlock()
					t.Error("somebody could take the browser as Chrome restarts")
				}
			}
			r.must(r.Renew(ctx))
			if got := r.f.took(); !slices.Contains(got, "restart") {
				t.Errorf("Chrome is never restarted: %q", got)
			}
		})
	}
}

// use is one call of Claude's.
func (r *rig) use() error {
	_, done, err := r.Use(ctx, r.task)
	if err != nil {
		return err
	}
	return done()
}

func TestOnlyTheSitesThePageShowedAreAdded(t *testing.T) {
	r := newRig(t)
	r.take("harbourstays.example")
	r.f.screen = "https://bayrooms.example/"
	r.must(r.GiveShown(ctx, "p1", []string{"harbourstays.example", "shown-before.example"}))
	if want := []string{"harbourstays.example"}; !slices.Equal(r.sites, want) {
		t.Errorf("sites added = %q, want %q", r.sites, want)
	}
}

func TestDuringAHandBackThePageIsStillSaidToBeInControl(t *testing.T) {
	r := newRig(t)
	r.take("")
	r.f.on["letIn"] = func() {
		if !r.View("p1", nil).Mine || r.View("p2", nil).Mine {
			t.Error("View does not name the page in control")
		}
		if r.Mine("p1") {
			t.Error("its touches still count")
		}
	}
	r.must(r.Give(ctx, "p1"))
	if r.View("p1", nil).Mine {
		t.Error("the page is still said to be in control")
	}
}

func TestAFailureIsForgottenByTheNextPageAndTheNextTake(t *testing.T) {
	for name, next := range map[string]func(*rig){
		"a page connects":    func(r *rig) { r.must(r.Hello(ctx, "p2", "")) },
		"another page takes": func(r *rig) { r.must(r.Take(ctx, "p2", "")) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.take("")
			r.f.fails["letIn"] = errNot
			if err := r.Give(ctx, "p1"); err == nil {
				t.Fatal("no error")
			}
			changed := r.Changed()
			next(r)
			if r.View("p1", nil).Failed {
				t.Error("still said to have failed")
			}
			select {
			case <-changed:
			default:
				t.Error("no page is told")
			}
		})
	}
}

// deadlined notes how long each change of Claude's way in is given.
type deadlined struct {
	*fake
	given *[]time.Duration
}

func (h deadlined) Claude(ctx context.Context, in bool) error {
	if d, ok := ctx.Deadline(); ok {
		*h.given = append(*h.given, time.Until(d))
	}
	return h.fake.Claude(ctx, in)
}

// hand can take about 21 s over it, and the recovery must not give up first.
func TestUndoingAFailedChangeHasTimeToFinish(t *testing.T) {
	for name, fail := range map[string]struct {
		step string
		do   func(*rig) error
	}{
		"the cut after a failed hand-back": {"attach", func(r *rig) error { r.take(""); return r.Give(ctx, "p1") }},
		"Claude let back after a lock":     {"cut", func(r *rig) error { return r.Lock(ctx) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			var given []time.Duration
			r.hand = deadlined{r.f, &given}
			r.f.fails[fail.step] = errNot
			if err := fail.do(r); err == nil {
				t.Fatal("no error")
			}
			if last := given[len(given)-1]; last < 22*time.Second {
				t.Errorf("the undoing was given %v", last)
			}
		})
	}
}
