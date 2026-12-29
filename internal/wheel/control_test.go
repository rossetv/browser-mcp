package wheel

import (
	"context"
	"slices"
	"testing"
	"time"

	"browser-mcp/internal/wire"
)

// popping is a hand whose page in front is a pop-up.
type popping struct{ *fake }

func (h popping) State(ctx context.Context) (wire.State, error) {
	s, err := h.fake.State(ctx)
	if s.Page != nil {
		s.Page.Popup = true
	}
	return s, err
}

// The page does not show the line about new sites while a second page is in front.
func TestASecondPageInFrontIsNotAdded(t *testing.T) {
	r := newRig(t)
	r.hand = popping{r.f}
	r.take("harbourstays.example")
	r.f.screen = "https://bayrooms.example/offer"
	want := []string{"harbourstays.example"}
	if got := r.View("p1", &wire.Page{URL: r.f.screen, Popup: true}).Adds; !slices.Equal(got, want) {
		t.Errorf("Adds = %q, want %q", got, want)
	}
	r.must(r.Give(ctx, "p1"))
	if !slices.Equal(r.sites, want) {
		t.Errorf("sites added = %q, want %q", r.sites, want)
	}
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
