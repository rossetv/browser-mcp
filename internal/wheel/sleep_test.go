package wheel

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// slept looks once, as the gate does each minute, and says whether that put Chrome to sleep.
func (r *rig) slept() bool {
	r.t.Helper()
	r.f.took()
	r.must(r.Sweep(ctx))
	return slices.Contains(r.f.took(), "sleep")
}

func TestChromeSleepsOnlyFiveMinutesAfterItsLastUse(t *testing.T) {
	for name, x := range map[string]struct {
		use func(*rig)
		// awake is for how long the use itself holds Chrome up.
		awake time.Duration
	}{
		"a finished task": {use: func(r *rig) {
			r.begin()
			r.must(r.Finish(ctx, r.task))
		}},
		"a page that closed": {use: func(r *rig) {
			r.must(r.Hello(ctx, "p1", ""))
			r.k.pass(3 * time.Hour)
			if r.slept() {
				r.t.Error("under the eyes of the person")
			}
			r.Gone("p1")
		}},
		"a task that left something typed for the person": {awake: 55 * time.Minute, use: func(r *rig) {
			r.begin()
			r.f.typed = true
			r.must(r.Finish(ctx, r.task))
			r.k.pass(30 * time.Minute)
			r.t.Helper()
			if r.Free() {
				r.t.Error("an update may take it")
			}
			r.k.pass(-30 * time.Minute)
		}},
		"a task left alone with something typed": {awake: 75 * time.Minute, use: func(r *rig) {
			r.begin()
			r.f.typed = true
			r.k.pass(20 * time.Minute)
			if r.slept() {
				r.t.Error("with what it typed")
			}
			r.k.pass(-20 * time.Minute)
		}},
		"a hand-back": {use: func(r *rig) {
			r.take("")
			r.must(r.Give(ctx, "p1"))
			r.Gone("p1")
		}},
		"a lock, with the page open": {use: func(r *rig) {
			r.must(r.Hello(ctx, "p1", ""))
			r.must(r.Lock(ctx))
		}},
		"a person who left while in control": {awake: 55 * time.Minute, use: func(r *rig) {
			r.take("")
			r.Gone("p1")
		}},
		"a task left alone": {awake: 15 * time.Minute, use: func(r *rig) { r.begin() }},
		"a link nobody opened": {awake: 55 * time.Minute, use: func(r *rig) {
			r.begin()
			r.ask()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			x.use(r)
			r.k.pass(x.awake + restAfter - time.Second)
			if r.slept() {
				t.Fatal("too early")
			}
			r.k.pass(time.Second)
			if !r.slept() {
				t.Fatal("never")
			}
			if r.slept() {
				t.Error("again, though it sleeps")
			}
			if !r.Free() {
				t.Error("a browser that sleeps holds off an update")
			}
		})
	}
}

// sleeping is a rig whose Chrome has been put to sleep.
func sleeping(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.k.pass(time.Hour)
	if !r.slept() {
		t.Fatal("Chrome does not sleep")
	}
	return r
}

func TestWhoeverNeedsChromeWakesIt(t *testing.T) {
	r := sleeping(t)
	r.begin()
	if got := r.f.took(); !slices.Equal(got, []string{"wake", "up", "closeClean"}) {
		t.Errorf("a new task: steps = %q, want it to wait for Chrome", got)
	}

	r = sleeping(t)
	r.must(r.Hello(ctx, "p1", ""))
	r.must(r.Wake(ctx))
	if got := r.f.took(); !slices.Equal(got, []string{"wake"}) {
		t.Errorf("a page: steps = %q", got)
	}
	if r.k.pass(time.Hour); r.slept() {
		t.Error("asleep under the page")
	}
}

func TestATaskThatChromeDoesNotWakeForIsNone(t *testing.T) {
	r := sleeping(t)
	r.f.fails["up"] = errNot
	if _, err := r.Begin(ctx); !errors.Is(err, errNot) {
		t.Fatalf("Begin = %v", err)
	}
	clear(r.f.fails)
	r.begin()
}

func TestALockHoldsOverASleepAndNothingWakesABrowserThatIsLocked(t *testing.T) {
	r := newRig(t)
	r.must(r.Lock(ctx))
	r.k.pass(restAfter)
	if !r.slept() {
		t.Fatal("a locked browser does not sleep")
	}
	if _, err := r.Begin(ctx); !errors.Is(err, ErrLocked) {
		t.Errorf("Begin = %v", err)
	}
	r.must(r.Hello(ctx, "p1", ""))
	r.must(r.Wake(ctx))
	r.restart()
	r.must(r.Hello(ctx, "p1", ""))
	r.must(r.Start(ctx))
	if got := r.f.took(); slices.Contains(got, "wake") || slices.Contains(got, "letIn") {
		t.Errorf("steps = %q", got)
	}
	r.is(l)

	r.must(r.Unlock(ctx))
	if got := r.f.took(); !slices.Contains(got, "wake") {
		t.Errorf("unlocked: steps = %q", got)
	}
}

func TestChromeThatWasStartedAgainWithItsContainerWakesOnlyForWhoeverUsesIt(t *testing.T) {
	for name, x := range map[string]struct {
		use   func(*rig)
		wakes bool
	}{
		"nobody":                       {func(*rig) {}, false},
		"a task":                       {func(r *rig) { r.begin() }, true},
		"a page":                       {func(r *rig) { r.must(r.Hello(ctx, "p1", "")) }, true},
		"a person who closed the page": {func(r *rig) { r.take(""); r.Gone("p1") }, false},
	} {
		r := newRig(t)
		x.use(r)
		r.f.took()
		r.must(r.Start(ctx))
		if got := slices.Contains(r.f.took(), "wake"); got != x.wakes {
			t.Errorf("%s: wakes = %v", name, got)
		}
	}
}

func TestAPageThatOpensWhileChromeGoesToSleepWakesItAfterwards(t *testing.T) {
	r := newRig(t)
	r.k.pass(time.Hour)
	woken := make(chan error, 1)
	r.f.on["sleep"] = func() {
		r.must(r.Hello(ctx, "p1", ""))
		early := make(chan struct{})
		go func() {
			woken <- r.Wake(ctx)
			close(early)
		}()
		select {
		case <-early:
			t.Error("woken before the sleep has ended, which then counts as the last word")
		case <-time.After(20 * time.Millisecond):
		}
	}
	r.must(r.Sweep(ctx))
	r.must(<-woken)
	if got := r.f.took(); !slices.Equal(got, []string{"rest", "sleep", "wake"}) {
		t.Errorf("steps = %q", got)
	}
	delete(r.f.on, "sleep")
	if r.k.pass(time.Hour); r.slept() {
		t.Error("asleep under the page")
	}
}
