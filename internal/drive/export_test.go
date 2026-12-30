package drive

import (
	"context"
	"time"
)

func (d *Driver) SetFrameTimeout(to time.Duration) { d.frameTimeout = to }

func (d *Driver) SetMaxSize(n int) { d.maxSize = n }

// SetClock has the driver go by a clock of the test's, and run pass in place of a wait.
func (d *Driver) SetClock(now func() time.Time, pass func(time.Duration)) {
	d.now = now
	d.wait = func(_ context.Context, long time.Duration) error {
		pass(long)
		return nil
	}
}

// NamesSecret says what a field of these names is taken for.
func NamesSecret(names ...string) bool { return contentOf(false, names) == secret }

// PageShown looks for the page shown with a context of its own.
func (d *Driver) PageShown(ctx context.Context) (found bool, err error) {
	l, err := d.connected(context.Background())
	if err != nil {
		return false, err
	}
	p, err := d.pageOf(ctx, l, d.current)
	return p != nil, err
}

// Forget has every tab be one that nobody acted on.
func (d *Driver) Forget() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.tabs {
		t.theirs, t.filled, t.pressed = false, false, false
	}
}

// Hide gives a text as Claude is told it, on a page where these secrets are known.
func Hide(s string, known ...string) string {
	d := New(Options{})
	d.learn(d.knownOf("tab", "page"), known...)
	return d.veil().mask(s)
}

// Hold takes the turn, as an answer that is slow does.
func (d *Driver) Hold() { d.turn <- struct{}{} }
