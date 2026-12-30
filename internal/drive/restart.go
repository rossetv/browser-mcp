package drive

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"browser-mcp/internal/cdp"
)

// ErrStarting is for a Chrome that is not there yet.
var ErrStarting = errors.New("the browser is starting")

// Restarted is told once, to the first act of a task after Chrome was started
// again under it. That act did nothing.
type Restarted struct {
	// back says that the tab Claude was in came back.
	back bool
	// Gone says what is lost with the Chrome of before.
	Gone string
	// linked says that a link for the person leads to that page all the same.
	linked bool
	// again is how to go on where it did not.
	again string
}

// ForLink says it beside a link for the person, which goes to the page Claude was on.
func (r *Restarted) ForLink() string {
	if !r.linked {
		return r.Gone
	}
	return r.Gone + " The link opens the page you were on."
}

func (r *Restarted) Error() string {
	if r.back {
		return r.Gone + " Nothing was done now: call read_page to see the page before you go on."
	}
	return r.Gone + " Nothing was done now. " + r.again
}

// lost is the page Claude was on in a Chrome that is gone. It is kept until Claude
// is on another.
type lost struct {
	address string // "" for one that cannot be opened
	told    string // address, "" too for one with a secret in it
	inClean bool   // it was in the clean window
	clean   bool   // there was a clean window
	said    bool   // Claude was told
}

// losing notes what the task lost, if Chrome was started again since the last
// connection: a new Chrome gives every tab another id.
func (d *Driver) losing(ctx context.Context, was, l *link) error {
	if was == nil {
		return nil
	}
	targets, err := l.c.Browser().GetTargets(ctx)
	if err != nil {
		return err
	}
	veil := d.veil() // now, as what is known of a tab goes with it
	d.mu.Lock()
	defer d.mu.Unlock()
	if slices.ContainsFunc(targets, func(t cdp.TargetInfo) bool { return was.pages[t.TargetID] != nil }) {
		return nil
	}
	d.keep(was)
	p := was.pages[d.current]
	if p == nil {
		return nil
	}
	gone := &lost{inClean: d.isClean(p.context), clean: d.clean != ""}
	if isWeb(p.url) {
		gone.address, gone.told = p.url, veil.whole(p.url)
	}
	d.current, d.lost = "", nil
	if gone.address != "" || gone.clean {
		d.lost = gone
	}
	return nil
}

// keep notes what somebody did in the tabs of a Chrome that is gone, for those
// that it brings back. d.mu is held.
func (d *Driver) keep(was *link) {
	went := map[string]tab{}
	for id, p := range was.pages {
		if p.over() || d.isClean(p.context) || !isWeb(p.url) {
			continue
		}
		t := *d.tabOf(id)
		// Of several at one address nothing tells which is which.
		if other, ok := went[p.url]; ok {
			t.earlier = t.earlier && other.earlier
			t.theirs, t.filled, t.pressed = t.theirs || other.theirs, t.filled || other.filled, t.pressed || other.pressed
		}
		went[p.url] = t
	}
	d.went = went
}

// Resume gives a Restarted if Chrome was started again under the task and nothing
// has said so yet.
func (d *Driver) Resume(ctx context.Context) error {
	ctx, done := d.begin(ctx)
	defer done()
	_, err := d.resume(ctx)
	return err
}

// resume is connected for an act of the task at hand. After a new start of
// Chrome it goes to the tab Claude was in, if that came back, and gives a
// Restarted beside the link.
func (d *Driver) resume(ctx context.Context) (*link, error) {
	l, err := d.connected(ctx)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	gone := d.lost
	d.mu.Unlock()
	if gone == nil || gone.said {
		return l, nil
	}
	said, back := "The browser was started again.", ""
	if gone.clean {
		said += " The clean window is gone, and what was filled in there."
	}
	if !gone.inClean && gone.address != "" {
		if back, err = d.cameBack(ctx, l, gone.address); err != nil {
			return nil, err
		}
		if back != "" {
			said += " The tab you were in came back, but what was typed or chosen there may be gone."
		} else {
			said += " The tab you were in did not come back."
		}
	}
	// Always, as the tab may have come back to a form that was sent already.
	said += " If something was sent from the page you were on, look what came of that before you send it again."
	d.mu.Lock()
	defer d.mu.Unlock()
	gone.said, d.current = true, back
	return l, &Restarted{back: back != "", Gone: said, linked: gone.address != "", again: openAgain(gone.told) + " with open_page."}
}

// cameBack finds the tab that Chrome brought back for the one at an address, of
// several the one in front. "" is for none.
func (d *Driver) cameBack(ctx context.Context, l *link, address string) (string, error) {
	const looks = 20
	for look := 1; ; look++ {
		web, err := d.web(ctx, l)
		if err != nil {
			return "", err
		}
		there := slices.DeleteFunc(web, func(t cdp.TargetInfo) bool { return t.URL != address })
		if len(there) > 1 {
			return cmp.Or(d.front(ctx, l, there), there[0].TargetID), nil
		}
		if len(there) == 1 {
			return there[0].TargetID, nil
		}
		// Chrome answers before it has brought back every tab.
		if look == looks {
			return "", nil
		}
		if err := d.wait(ctx, 100*time.Millisecond); err != nil {
			return "", err
		}
	}
}

// front is the signed-in tab that is on the screen, "" where none says so.
func (d *Driver) front(ctx context.Context, l *link, web []cdp.TargetInfo) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for _, t := range web {
		d.mu.Lock()
		p, clean := l.pages[t.TargetID], d.isClean(t.BrowserContextID)
		d.mu.Unlock()
		if p == nil || clean {
			continue
		}
		var visible bool
		short, stop := context.WithTimeout(ctx, 500*time.Millisecond)
		err := d.onDocument(short, p, `function() { return this.visibilityState === 'visible' }`, &visible)
		stop()
		if err == nil && visible {
			return t.TargetID
		}
	}
	return ""
}
