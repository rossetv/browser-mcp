package drive

import (
	"context"
	"errors"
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
	gone string
	// again is how to go on where it did not.
	again string
}

func (r *Restarted) Error() string {
	if r.back {
		return r.gone + " Nothing was done now: call read_page to see the page before you go on."
	}
	return r.gone + " Nothing was done now. " + r.again
}

// lost is the page Claude was on in a Chrome that is gone.
type lost struct {
	tab
	address string // "" for one that cannot be opened
	told    string // address without its secrets
	inClean bool   // it was in the clean window
	clean   bool   // there was a clean window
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
	veil := d.veil()
	d.mu.Lock()
	defer d.mu.Unlock()
	p := was.pages[d.current]
	if p == nil {
		return nil
	}
	for _, t := range targets {
		if was.pages[t.TargetID] != nil {
			return nil
		}
	}
	gone := &lost{tab: *d.tabOf(p.id), inClean: d.isClean(p.context), clean: d.clean != ""}
	if isWeb(p.url) {
		gone.address, gone.told = p.url, veil.address(p.url)
	}
	d.current = ""
	if gone.address != "" || gone.clean {
		d.lost = gone
	}
	return nil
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
	if gone == nil {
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
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lost, d.current = nil, back
	if back != "" {
		t := d.tabOf(back)
		t.earlier, t.theirs, t.filled, t.pressed = gone.earlier, gone.theirs, gone.filled, gone.pressed
	}
	return l, &Restarted{back: back != "", gone: said, again: openAgain(gone.told) + " with open_page. " +
		"If something was sent from the page you were on, look what came of that before you send it again."}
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
		front := d.front(ctx, l, web)
		found := ""
		for _, t := range web {
			if t.URL == address && (found == "" || t.TargetID == front) {
				found = t.TargetID
			}
		}
		// Chrome answers before it has brought back every tab.
		if found != "" || look == looks {
			return found, nil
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
