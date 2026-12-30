package drive

import (
	"context"
	"errors"
	"slices"

	"browser-mcp/internal/cdp"
)

// ErrStarting is for a Chrome that is not there yet.
var ErrStarting = errors.New("the browser is starting")

// Restarted is told in place of an act after Chrome was started again under the task,
// until Claude has picked a tab or opened a page.
type Restarted struct {
	Tabs string // those there are now, one on a line
}

// Again is what a new start of Chrome means, whatever came back.
const Again = "The browser was started again: any clean window is gone, and what was typed or chosen may be. " +
	"If you sent anything, look what came of it before you send it again, as in the site's own list of orders, bookings or messages."

func (r *Restarted) Error() string {
	return Again + " Nothing was done now, and you are in no tab: " +
		"open a page with open_page, or go on in one that is open with switch_tab."
}

// lost is that Chrome was started again and Claude is in no tab since.
type lost struct {
	address string // of a page of the clean window, which alone does not come back
	told    bool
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
	d.current, d.lost = "", &lost{}
	if d.isClean(p.context) && isWeb(p.url) {
		d.lost.address = p.url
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
			t.unsure = t.unsure || other.unsure || t.earlier != other.earlier ||
				t.theirs != other.theirs || t.filled != other.filled || t.pressed != other.pressed
			t.earlier = t.earlier && other.earlier
			t.theirs, t.filled, t.pressed = t.theirs || other.theirs, t.filled || other.filled, t.pressed || other.pressed
		}
		went[p.url] = t
	}
	d.went = went
}

// Rest lets go of Chrome before it is put to sleep: the clean window goes, and the
// tabs that Close would close. For the next task it is no new start to be told of.
func (d *Driver) Rest(ctx context.Context) {
	d.mu.Lock()
	open := d.live() != nil
	d.mu.Unlock()
	if open {
		_, _ = d.Close(ctx) // what stays goes to sleep with Chrome
	}
	// Where an answer still holds the turn, it ends with the connection.
	if _, done, err := d.begin(ctx); err == nil {
		defer done()
	}
	d.mu.Lock()
	for _, t := range d.tabs {
		t.filled, t.typed = false, "" // the tab comes back without it
	}
	if d.link != nil {
		d.keep(d.link)
	}
	d.clean, d.current, d.lost = "", "", nil
	d.mu.Unlock()
	d.Detach()
}

// Holds says that a tab still shows what Claude typed or chose in it. That goes
// when Chrome ends, unlike the tab. A page that changed its address has moved on, as
// from a search to what it found. A task begins and ends with a Close, so what was
// typed before the last two is an earlier task's, and had its time then.
func (d *Driver) Holds(ctx context.Context) bool {
	ctx, done, err := d.begin(ctx)
	if err == nil {
		defer done()
	}
	d.mu.Lock()
	l := d.live()
	var typed []string
	for id, t := range d.tabs {
		if t.typed != "" && t.typedIn >= d.closes-1 {
			typed = append(typed, id)
		}
	}
	d.mu.Unlock()
	if err != nil || l == nil {
		return len(typed) > 0 // nobody can look
	}
	for _, id := range typed {
		d.mu.Lock()
		p := l.pages[id]
		stays := p != nil && !d.isClean(p.context)
		d.mu.Unlock()
		if !stays {
			continue
		}
		f, err := d.document(ctx, p)
		d.mu.Lock()
		t := d.tabOf(id)
		if err != nil || f.Loader == t.typed && f.URL == t.typedAt {
			d.mu.Unlock()
			return true
		}
		t.typed = ""
		d.mu.Unlock()
	}
	return false
}

// Resume gives a Restarted if Chrome was started again under the task and nothing
// has said so yet.
func (d *Driver) Resume(ctx context.Context) error {
	ctx, done, err := d.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	_, err = d.resume(ctx, true)
	return err
}

// resume is connected for an act of the task at hand, or gives a Restarted. Which of
// the tabs is Claude's then nothing tells, so once told it may only pick one.
func (d *Driver) resume(ctx context.Context, picks bool) (*link, error) {
	l, err := d.connected(ctx)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	goOn := d.lost == nil || d.lost.told && picks
	d.mu.Unlock()
	if goOn {
		return l, nil
	}
	web, err := d.web(ctx, l)
	if err != nil {
		return nil, err
	}
	tabs := d.list(ctx, l, web, "")
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lost.told = true
	return nil, &Restarted{tabs}
}
