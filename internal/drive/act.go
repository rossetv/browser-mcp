package drive

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"browser-mcp/internal/cdp"
)

const (
	quiet   = 500 * time.Millisecond
	longest = 10 * time.Second
	// fill is how much longer an opened page that looks unfinished is given.
	fill = 5 * time.Second
	// loads is how old a page may be and still have its scripts and their answers to come.
	loads = 30 * time.Second
)

// Open goes to an address: in the signed-in window for an added site, and in the
// task's clean window for any other.
func (d *Driver) Open(ctx context.Context, address string) (string, error) {
	if !isWeb(address) {
		return "", errors.New("only an http or https address can be opened, its host in ASCII")
	}
	ctx, done, err := d.begin(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	l, err := d.resume(ctx, true)
	if err != nil {
		return "", err
	}
	wantClean := !d.added(address)
	p, err := d.tabFor(ctx, l, wantClean)
	if err != nil {
		return "", err
	}
	if err := d.activate(ctx, l, p); err != nil {
		return "", err
	}
	d.mu.Lock()
	d.opened, d.following, d.doing = "", "", opening
	p.refused = false
	d.mu.Unlock()
	err = d.call(ctx, p, func(ctx context.Context) error { return p.s.Navigate(ctx, address) })
	// A load the first lock stopped, or that opened a dialog, is told by the page read.
	aborted := err != nil && strings.Contains(err.Error(), "ERR_ABORTED")
	if err != nil && !aborted && !errors.Is(err, cdp.ErrDetached) && !errors.Is(err, errGone) && !errors.Is(err, ErrDialog) {
		return "", fmt.Errorf("the page did not load: %w", err)
	}
	d.mu.Lock()
	if err != nil {
		d.doing = itself // nothing of that load is still to come
	}
	refused := p.refused
	if aborted && !refused {
		d.noteLocked("That address gave no page: it may be a download, or its answer was empty. This is what the tab shows now.")
	}
	d.mu.Unlock()
	if refused {
		return d.after(ctx, l, 0) // nothing more comes of a load that was stopped
	}
	return d.after(ctx, l, fill)
}

// tabFor picks a tab of the window wanted, or makes one.
func (d *Driver) tabFor(ctx context.Context, l *link, clean bool) (*page, error) {
	web, err := d.web(ctx, l)
	if err != nil {
		return nil, err
	}
	pick, blank := "", false
	for _, t := range web {
		d.mu.Lock()
		in, current := d.isClean(t.BrowserContextID), t.TargetID == d.current
		p := l.pages[t.TargetID]
		dialog, pressed := p != nil && p.dialog != nil, d.tabOf(t.TargetID).pressed
		d.mu.Unlock()
		// The person's own page on a site not added is left as it is, and a tab
		// with a dialog open would load nothing.
		if in != clean || !clean && (dialog || !isBlank(t.URL) && !d.added(t.URL)) {
			continue
		}
		// In the signed-in window only an empty tab is taken over, or the one
		// shown, and none that a press opened, where a page may be on its way.
		empty := isBlank(t.URL) && !pressed
		if current || pick == "" && (clean || empty) {
			pick, blank = t.TargetID, empty
		}
		if current {
			break
		}
	}
	if pick != "" {
		if blank {
			// Whoever opened it, what is in it from here on is Claude's.
			d.mu.Lock()
			d.tabOf(pick).theirs = false
			d.mu.Unlock()
		}
		p, err := d.pageOf(ctx, l, pick)
		if err != nil || !p.dead {
			return p, err
		}
		// Another in its place.
		in := ""
		if clean {
			in = p.context
		}
		if pick, err = d.newTab(ctx, l, in, false); err != nil {
			return nil, err
		}
		d.closePage(ctx, l, p)
		return d.pageOf(ctx, l, pick)
	}
	if err := d.roomForOne(ctx, l, web); err != nil {
		return nil, err
	}
	in := ""
	if clean {
		d.mu.Lock()
		in = d.clean
		d.mu.Unlock()
		if in == "" {
			if in, err = l.c.Browser().CreateBrowserContext(ctx); err != nil {
				return nil, err
			}
			d.mu.Lock()
			d.clean = in
			d.mu.Unlock()
		}
	}
	// The clean window has gone with its last tab, or was never there.
	if pick, err = d.newTab(ctx, l, in, clean); err != nil {
		return nil, err
	}
	return d.pageOf(ctx, l, pick)
}

// activate shows a tab, which is of the task at hand from then on.
func (d *Driver) activate(ctx context.Context, l *link, p *page) error {
	d.mu.Lock()
	d.current, d.lost = p.id, nil
	d.tabOf(p.id).earlier = false
	d.mu.Unlock()
	return d.raise(ctx, l, p.id)
}

// act runs one act on the page shown, and reads the page once it has settled.
func (d *Driver) act(ctx context.Context, do func(context.Context, *link, *page) error) (string, error) {
	ctx, done, err := d.begin(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	l, err := d.resume(ctx, false)
	if err != nil {
		return "", err
	}
	p, err := d.shown(ctx, l)
	if err != nil {
		return "", err
	}
	d.mu.Lock()
	open := p.dialog != nil
	d.opened, d.following, d.doing = "", "", pressed
	d.mu.Unlock()
	if open {
		return "", ErrDialog
	}
	if _, err := d.check(ctx, p); err != nil {
		return "", err
	}
	if err := d.activate(ctx, l, p); err != nil {
		return "", err
	}
	// Changes count from before the act, and what moves already is no sign of more to come.
	d.quietFor(ctx, p)
	moved, _, _ := d.unfinished(ctx, p)
	err = sound(func() error { return do(ctx, l, p) })
	if errors.Is(err, errFault) {
		return "", &Sent{err} // it may have been
	}
	var sent *Sent
	if err != nil && !errors.As(err, &sent) {
		if p.s.Crashed() {
			_, err = d.check(ctx, p)
		}
		return "", err
	}
	// An act that opens a dialog is answered only once that is closed, and one
	// that closes its own tab is not answered at all.
	if err != nil && !errors.Is(err, ErrDialog) && !errors.Is(err, cdp.ErrDetached) {
		d.note("The page did not say whether that was done: look before doing it again.")
	}
	if moved {
		return d.outcome(ctx, l, 0)
	}
	return d.outcome(ctx, l, fill)
}

// outcome reads the page after an act that was sent to it.
func (d *Driver) outcome(ctx context.Context, l *link, more time.Duration) (text string, err error) {
	err = sound(func() (err error) {
		text, err = d.after(ctx, l, more)
		return err
	})
	if err != nil {
		return "", &Sent{err}
	}
	return text, nil
}

// after waits for the page to settle, follows a pop-up, and reads. While the page
// looks unfinished it is given that much more.
func (d *Driver) after(ctx context.Context, l *link, more time.Duration) (string, error) {
	start := time.Now()
	calm := start
	var settled time.Time
	var p *page
	for {
		var err error
		if p, err = d.shown(ctx, l); err != nil {
			return "", err
		}
		d.mu.Lock()
		if opened := l.pages[d.opened]; opened != nil && !opened.closing {
			d.current, p, d.opened = opened.id, opened, ""
			calm = time.Now()
		}
		loading, open := p.loading, p.dialog != nil
		d.mu.Unlock()
		if open || p.s.Crashed() {
			break
		}
		settledNow := false
		if loading {
			calm, settled = time.Now(), time.Time{}
		} else if since, ok := d.quietFor(ctx, p); ok {
			settledNow = since >= quiet && time.Since(calm) >= quiet
		}
		if settledNow || time.Since(start) >= longest {
			if more == 0 {
				break
			}
			if yes, _, err := d.unfinished(ctx, p); err == nil && !yes {
				break
			}
			if settled.IsZero() {
				settled = time.Now()
			}
			if time.Since(settled) >= more || time.Since(start) >= longest+fill {
				d.note("This page still looks unfinished: read it again in some seconds.")
				d.mu.Lock()
				d.tabOf(p.id).unfinished = time.Now()
				d.mu.Unlock()
				break
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := d.makeRoom(ctx, l, p); err != nil {
		return "", err
	}
	if err := d.activate(ctx, l, p); err != nil {
		return "", err
	}
	return d.read(ctx, l, p, 0)
}

// looksUnfinished says that a page is still loading by what a person sees in the
// window now: next to nothing, a line or a region that says so, or things without
// words that move without end over a good part of it, as placeholders do. Where
// little else shows, one thing that turns is enough. So is a script on its way to a
// young page where the whole of it, but for what stays in the window as a menu or a
// notice does, holds next to nothing, whatever lies over it.
const looksUnfinished = `function(now, loads) {
	const { innerWidth: wide, innerHeight: high } = this.defaultView
	const says = /^(loading|searching|please wait)(.{0,60}(\.\.\.|\u2026)|( (the|your|search|results?|page|content|details|data))*[.!]?)$/i
	// seen is how much of the window an element takes where nothing lies over it.
	const seen = el => {
		if (!el.checkVisibility({ visibilityProperty: true, opacityProperty: true })) return 0
		const b = el.getBoundingClientRect()
		const left = Math.max(b.left, 0), right = Math.min(b.right, wide), top = Math.max(b.top, 0), bottom = Math.min(b.bottom, high)
		if (right - left <= 1 || bottom - top <= 1) return 0
		const hit = el.getRootNode().elementFromPoint((left + right) / 2, (top + bottom) / 2)
		return hit && (el.contains(hit) || hit.contains(el)) ? (right - left) * (bottom - top) / (wide * high) : 0
	}
	const stays = el => {
		for (let n = el; n; n = n.assignedSlot || n.parentElement || n.getRootNode().host) {
			if (/fixed|sticky/.test(getComputedStyle(n).position)) return true
		}
		return false
	}
	const roots = [this]
	let held = 0, beside = false, length = 0, things = false, pictures = false, busy = false, turns = false
	for (let i = 0; i < roots.length; i++) {
		for (const el of roots[i].querySelectorAll('*')) {
			if (el.shadowRoot) roots.push(el.shadowRoot)
			const own = [...el.childNodes].map(n => n.nodeType === 3 ? n.data : '').join('').trim()
			const thing = el.matches('a[href], button, input, textarea, select, iframe, video, canvas'), picture = el.matches('img, svg')
			const wait = el.matches('[aria-busy="true"]'), turning = el.matches('progress:not([value]), [role="progressbar"]:not([aria-valuenow])')
			const across = held < 100 && (own || thing || picture) && el.checkVisibility({ visibilityProperty: true }) ? el.getBoundingClientRect().width : 0
			if (across > 1) {
				if (stays(el)) beside = true
				else held += own.length + ((thing || picture) && across > 100 ? 100 : 0)
			}
			if (!own && !thing && !picture && !wait && !turning || !seen(el)) continue
			length += own.length
			things ||= thing
			pictures ||= picture
			busy ||= wait || says.test(own) && !el.closest('a, button, h1, h2, h3, h4, h5, h6')
			turns ||= turning
		}
	}
	const moving = this.getAnimations().filter(a => a.playState === 'running' && a.effect?.getComputedTiming().iterations === Infinity)
	const empty = [...new Set(moving.map(a => a.effect.target))].filter(el => el && !el.textContent.trim()).map(seen).filter(part => part)
	const covers = empty.reduce((all, part) => all + part, 0)
	const got = new Set(performance.getEntriesByType('resource').map(e => e.name))
	const comes = s => /^https?:/.test(s.src) && !s.noModule && /^$|module|javascript/i.test(s.type) && !got.has(s.src)
	const young = now - performance.timeOrigin < loads
	const hollow = young && beside && held < 100 && [...this.scripts].some(comes)
	const bare = !things && (this.scripts.length ? length < 40 : !length && !pictures)
	const yes = busy || bare || hollow || length < 200 && (turns || covers > .001) || empty.length > 2 && covers > .05
	return { yes, young }
}`

// unfinished says the page still loads, by the look of it, and whether it is young
// enough to. It is false where the page may not be read, and an error where another
// page is just taking its place.
func (d *Driver) unfinished(ctx context.Context, p *page) (yes, young bool, err error) {
	if _, err := d.check(ctx, p); err != nil {
		return false, false, nil
	}
	var is struct{ Yes, Young bool }
	err = d.onDocument(ctx, p, looksUnfinished, &is, d.now().UnixMilli(), loads.Milliseconds())
	return is.Yes, is.Young, err
}

// onDocument runs a function of ours on the page's document.
func (d *Driver) onDocument(ctx context.Context, p *page, function string, result any, args ...any) error {
	return d.call(ctx, p, func(ctx context.Context) error {
		root, err := p.s.GetDocument(ctx)
		if err != nil {
			return err
		}
		object, err := p.s.ResolveNode(ctx, root.BackendNodeID)
		if err != nil {
			return err
		}
		return p.s.CallFunctionOn(ctx, object, function, result, args...)
	})
}

// The observer lives in a world of our own, which the page cannot see.
const sinceChange = `function() {
	const w = this.defaultView
	if (!w.seen) {
		const seen = { at: performance.now() }
		new MutationObserver(records => {
			// An animation that only restyles is not a change.
			if (records.some(r => r.attributeName !== 'style')) seen.at = performance.now()
		}).observe(this, { subtree: true, childList: true, attributes: true, characterData: true })
		w.seen = seen
	}
	return performance.now() - w.seen.at
}`

// quietFor is how long the page's document has not changed.
func (d *Driver) quietFor(ctx context.Context, p *page) (time.Duration, bool) {
	var ms float64
	err := d.onDocument(ctx, p, sinceChange, &ms)
	return time.Duration(ms * float64(time.Millisecond)), err == nil
}

// element finds a ref on the page shown, if its document is still there.
func (d *Driver) element(ctx context.Context, p *page, n int) (ref, error) {
	d.mu.Lock()
	r, ok := d.byRef[n]
	d.mu.Unlock()
	if !ok || r.page != p.id {
		return r, ErrStale
	}
	return r, d.there(ctx, p, r)
}

// there says that the document of an element is still shown.
func (d *Driver) there(ctx context.Context, p *page, r ref) error {
	tree, err := d.frames(ctx, p, r.s)
	if errors.Is(err, cdp.ErrDetached) || errors.Is(err, cdp.ErrCrashed) {
		return ErrStale
	}
	if err != nil {
		return err
	}
	if f := tree.find(r.frame); f == nil || f.Loader != r.loader {
		return ErrStale
	}
	return nil
}

// Click clicks the element of a ref.
func (d *Driver) Click(ctx context.Context, n int) (string, error) {
	return d.act(ctx, func(ctx context.Context, _ *link, p *page) error {
		r, err := d.element(ctx, p, n)
		if err != nil {
			return err
		}
		el, err := d.hold(ctx, p, r.s, r.node)
		if err != nil {
			return err
		}
		var link string
		if err := d.ask(ctx, p, el, leadsTo, &link); err != nil {
			return err
		}
		if link == "" {
			d.use(p, false)
		}
		d.mu.Lock()
		d.following = link
		d.mu.Unlock()
		return d.press(ctx, p, r)
	})
}

// on runs a fixed function of ours that may change the page, with the element as this.
func (d *Driver) on(ctx context.Context, p *page, r ref, function string, args ...any) (string, error) {
	h, err := d.hold(ctx, p, r.s, r.node)
	if err != nil {
		return "", err
	}
	var state string
	err = d.send(ctx, p, func(ctx context.Context) error {
		return h.s.CallFunctionOn(ctx, h.object, function, &state, args...)
	})
	if err != nil {
		return "", err
	}
	return state, nil
}

// Dates and sliders cannot be typed, so their value is set.
const typing = `
	const slider = this.tagName === 'INPUT' && this.type === 'range'
	const dated = this.tagName === 'INPUT' && ['date', 'time', 'datetime-local', 'month', 'week'].includes(this.type)
	const typed = this.tagName === 'TEXTAREA' || this.isContentEditable ||
		(this.tagName === 'INPUT' && ['text', 'email', 'password', 'tel', 'number', 'search', 'url'].includes(this.type))
	const field = (typed || dated || slider) && !this.disabled && !this.readOnly
`

const isField = `function() {` + typing + `return !field ? 'not' : slider ? 'slider' : 'ok' }`

// takeText gets a field ready to be typed over.
const takeText = `function(value) {` + typing + `
	if (!field) return 'not'
	if (slider && !(value.trim() && Number(value) >= Number(this.min || 0) && Number(value) <= Number(this.max || 100))) return 'beyond'
	this.focus()
	if (this.getRootNode().activeElement !== this) return 'lost'
	if (dated || slider) {
		this.value = value
		this.dispatchEvent(new Event('input', { bubbles: true, composed: true }))
		this.dispatchEvent(new Event('change', { bubbles: true }))
		return 'set'
	}
	if (this.isContentEditable) this.ownerDocument.getSelection().selectAllChildren(this)
	else this.select()
	return 'ok'
}`

const focus = `function() {
	const root = this.getRootNode()
	if (root.activeElement !== this || !this.ownerDocument.hasFocus()) this.focus()
	return root.activeElement === this ? 'ok' : 'lost'
}`

// Field is one field to fill.
type Field struct {
	Ref   int
	Value string
}

// Fill types over each field in turn, and presses Enter after them if submit.
func (d *Driver) Fill(ctx context.Context, fields []Field, submit bool) (string, error) {
	return d.act(ctx, func(ctx context.Context, _ *link, p *page) error {
		refs, slides := make([]ref, len(fields)), make([]bool, len(fields))
		// All are looked at before any is touched.
		for i, field := range fields {
			r, err := d.element(ctx, p, field.Ref)
			if err != nil {
				return err
			}
			h, err := d.hold(ctx, p, r.s, r.node)
			if err != nil {
				return err
			}
			var kind string
			if err := d.ask(ctx, p, h, isField, &kind); err != nil {
				return err
			}
			if kind == "not" {
				return notField(field.Ref)
			}
			refs[i], slides[i] = r, kind == "slider"
		}
		if err := d.same(ctx, p, refs...); err != nil {
			return err
		}
		d.use(p, true)
		for i, field := range fields {
			// What is typed in one field changes the words around the next.
			refs[i].sign.around = words{}
			err := d.fill(ctx, p, refs[i], field, slides[i])
			var sent *Sent
			switch {
			case errors.As(err, &sent):
				if submit || i < len(fields)-1 {
					d.note(fmt.Sprintf("Filling stopped at [%d]: what was to come after it was not done.", field.Ref))
				}
				return err
			case err != nil && i > 0:
				return fmt.Errorf("the fields before [%d] were filled, but not that one: %w", field.Ref, err)
			case err != nil:
				return err
			}
		}
		if !submit || len(fields) == 0 {
			return nil
		}
		last := refs[len(refs)-1]
		// Enter is for that field, not for whatever has taken the focus since.
		err := d.there(ctx, p, last)
		if errors.Is(err, ErrStale) {
			d.note("The page went on by itself once the fields were filled, so Enter was not pressed.")
			return nil
		}
		if err == nil {
			var state string
			if state, err = d.on(ctx, p, last, focus); state == "lost" {
				err = errors.New("the last one did not keep the focus")
			}
		}
		if err != nil {
			return fmt.Errorf("the fields were filled, but Enter was not pressed: %w", err)
		}
		return d.key(ctx, p, last.s, keys["Enter"])
	})
}

func notField(n int) error { return fmt.Errorf("[%d] is not a field that can be typed in", n) }

func (d *Driver) fill(ctx context.Context, p *page, r ref, field Field, slider bool) error {
	if err := d.there(ctx, p, r); err != nil {
		return err
	}
	// A press would move a slider. Some pages lay words over a field: it takes the
	// focus without a press.
	var c *covered
	if !slider {
		if err := d.press(ctx, p, r); err != nil && !errors.As(err, &c) {
			return err
		}
	}
	state, err := d.on(ctx, p, r, takeText, field.Value)
	switch {
	case err != nil:
		return err
	case state == "not":
		return notField(field.Ref)
	case state == "beyond":
		return fmt.Errorf("[%d] is a slider: give a number from its lowest to its highest", field.Ref)
	case state == "lost":
		return fmt.Errorf("[%d] did not take the focus", field.Ref)
	case state == "ok" && field.Value == "":
		return d.key(ctx, p, r.s, keys["Delete"])
	case state == "ok":
		return d.send(ctx, p, func(ctx context.Context) error {
			if err := r.s.InsertText(ctx, field.Value); err != nil {
				return err
			}
			return pressKey(ctx, r.s, typedKey)
		})
	}
	return nil
}

const pick = `function(want) {
	if (this.tagName !== 'SELECT' || this.disabled) return 'not'
	const option = [...this.options].find(o => o.label.trim() === want) ?? [...this.options].find(o => o.value === want)
	if (!option || option.disabled) return 'none'
	this.focus()
	if (!option.selected) {
		option.selected = true
		this.dispatchEvent(new Event('input', { bubbles: true, composed: true }))
		this.dispatchEvent(new Event('change', { bubbles: true }))
	}
	return 'ok'
}`

// Choose picks an option of a drop-down list by its words or its value.
func (d *Driver) Choose(ctx context.Context, n int, option string) (string, error) {
	return d.act(ctx, func(ctx context.Context, _ *link, p *page) error {
		r, err := d.element(ctx, p, n)
		if err != nil {
			return err
		}
		if err := d.same(ctx, p, r); err != nil {
			return err
		}
		d.use(p, true)
		switch state, err := d.on(ctx, p, r, pick, option); {
		case err != nil:
			return err
		case state == "not":
			return fmt.Errorf("[%d] is not a drop-down list: click it instead", n)
		case state != "ok":
			return fmt.Errorf("[%d] has no such option", n)
		}
		return nil
	})
}

var keys = map[string]cdp.KeyEvent{
	"Enter":      {Key: "Enter", Code: "Enter", KeyCode: 13, Text: "\r"},
	"Tab":        {Key: "Tab", Code: "Tab", KeyCode: 9},
	"Escape":     {Key: "Escape", Code: "Escape", KeyCode: 27},
	"Backspace":  {Key: "Backspace", Code: "Backspace", KeyCode: 8},
	"Delete":     {Key: "Delete", Code: "Delete", KeyCode: 46},
	"Space":      {Key: " ", Code: "Space", KeyCode: 32, Text: " "},
	"ArrowUp":    {Key: "ArrowUp", Code: "ArrowUp", KeyCode: 38},
	"ArrowDown":  {Key: "ArrowDown", Code: "ArrowDown", KeyCode: 40},
	"ArrowLeft":  {Key: "ArrowLeft", Code: "ArrowLeft", KeyCode: 37},
	"ArrowRight": {Key: "ArrowRight", Code: "ArrowRight", KeyCode: 39},
	"Home":       {Key: "Home", Code: "Home", KeyCode: 36},
	"End":        {Key: "End", Code: "End", KeyCode: 35},
	"PageUp":     {Key: "PageUp", Code: "PageUp", KeyCode: 33},
	"PageDown":   {Key: "PageDown", Code: "PageDown", KeyCode: 34},
}

// typedKey is what a phone's keyboard says of every letter: that some key was
// pressed. It does nothing by itself. Some pages look at what was typed only then.
var typedKey = cdp.KeyEvent{Key: "Unidentified", KeyCode: 229}

func (d *Driver) key(ctx context.Context, p *page, s *cdp.Session, e cdp.KeyEvent) error {
	return d.send(ctx, p, func(ctx context.Context) error { return pressKey(ctx, s, e) })
}

func pressKey(ctx context.Context, s *cdp.Session, e cdp.KeyEvent) error {
	down, up := e, e
	down.Type, up.Type, up.Text = "keyDown", "keyUp", ""
	if down.Text == "" {
		down.Type = "rawKeyDown"
	}
	if err := s.DispatchKeyEvent(ctx, down); err != nil {
		return err
	}
	return s.DispatchKeyEvent(ctx, up)
}

// Press presses one key, such as Enter or ArrowDown.
func (d *Driver) Press(ctx context.Context, key string) (string, error) {
	e, ok := keys[key]
	if !ok {
		return "", errors.New("no such key: Enter, Tab, Escape, Backspace, Delete, Space, the arrows, Home, End, PageUp or PageDown")
	}
	return d.act(ctx, func(ctx context.Context, _ *link, p *page) error {
		d.use(p, false)
		return d.key(ctx, p, p.s, e)
	})
}

// Scroll turns the wheel up, down, left or right, over a ref or else the middle of the page.
func (d *Driver) Scroll(ctx context.Context, n int, direction string) (string, error) {
	turn, ok := map[string][2]float64{"up": {0, -1}, "down": {0, 1}, "left": {-1, 0}, "right": {1, 0}}[direction]
	if !ok {
		return "", errors.New("scroll up, down, left or right")
	}
	return d.act(ctx, func(ctx context.Context, _ *link, p *page) error {
		var v cdp.Viewport
		err := d.call(ctx, p, func(ctx context.Context) (err error) {
			v, err = p.s.GetViewport(ctx)
			return err
		})
		if err != nil {
			return err
		}
		x, y := v.ClientWidth/2, v.ClientHeight/2
		if n != 0 {
			r, err := d.element(ctx, p, n)
			if err != nil {
				return err
			}
			el, holders, err := d.target(ctx, p, r)
			if err != nil {
				return err
			}
			at, err := d.aim(ctx, p, r, el, holders, false, true)
			var c *covered
			if errors.As(err, &c) {
				at, err = d.aim(ctx, p, r, el, holders, true, true)
			}
			if err != nil {
				return err
			}
			x, y = at[len(at)-1].X, at[len(at)-1].Y
		}
		return d.send(ctx, p, func(ctx context.Context) error {
			return p.s.DispatchMouseEvent(ctx, cdp.MouseEvent{Type: "mouseWheel", X: x, Y: y,
				DeltaX: turn[0] * v.ClientWidth * 0.8, DeltaY: turn[1] * v.ClientHeight * 0.8})
		})
	})
}

// Back goes to the page before.
func (d *Driver) Back(ctx context.Context) (string, error) {
	return d.act(ctx, func(ctx context.Context, _ *link, p *page) error {
		var at int
		var history []cdp.HistoryEntry
		err := d.call(ctx, p, func(ctx context.Context) (err error) {
			at, history, err = p.s.GetNavigationHistory(ctx)
			return err
		})
		if err != nil {
			return err
		}
		if at < 1 || at >= len(history) || history[at-1].URL == "about:blank" {
			return errors.New("there is no page to go back to")
		}
		d.mu.Lock()
		clean := d.isClean(p.context)
		d.mu.Unlock()
		// A page Chrome kept comes back without a load for the first lock to see.
		if to := history[at-1]; !clean && !d.added(to.URL) {
			return &Blocked{Site: siteOf(to.URL)}
		}
		return d.send(ctx, p, func(ctx context.Context) error { return p.s.NavigateToHistoryEntry(ctx, history[at-1].ID) })
	})
}

// numbered is the tab of a number in the list that Read gives. The turn is held.
func (d *Driver) numbered(ctx context.Context, n int, picks bool) (*link, *page, error) {
	l, err := d.resume(ctx, picks)
	if err != nil {
		return nil, nil, err
	}
	web, err := d.web(ctx, l)
	if err != nil {
		return nil, nil, err
	}
	d.mu.Lock()
	i := slices.IndexFunc(web, func(t cdp.TargetInfo) bool { return d.tabOf(t.TargetID).n == n })
	d.opened, d.following = "", ""
	d.mu.Unlock()
	if i < 0 {
		return nil, nil, errors.New("there is no such tab")
	}
	p, err := d.pageOf(ctx, l, web[i].TargetID)
	return l, p, err
}

// SwitchTab shows the tab of a number in the list that Read gives.
func (d *Driver) SwitchTab(ctx context.Context, n int) (string, error) {
	ctx, done, err := d.begin(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	l, p, err := d.numbered(ctx, n, true)
	if err != nil {
		return "", err
	}
	// One that crashed or did not load is shown too, so that an address is opened in its place.
	var crash *crashed
	var unloaded *notLoaded
	if _, err := d.check(ctx, p); err != nil && !errors.As(err, &crash) && !errors.As(err, &unloaded) {
		return "", err
	}
	if err := d.activate(ctx, l, p); err != nil {
		return "", err
	}
	if err := d.load(ctx, l, p); err != nil {
		return "", err
	}
	return d.after(ctx, l, fill) // it may load only now
}

// CloseTab closes the tab of a number in the list that Read gives, but not the
// last one. Where its page asks whether to leave it, that dialog is shown.
func (d *Driver) CloseTab(ctx context.Context, n int) (string, error) {
	ctx, done, err := d.begin(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	l, p, err := d.numbered(ctx, n, false)
	if err != nil {
		return "", err
	}
	d.mu.Lock()
	clean, open, opening, empty := d.isClean(p.context), p.dialog, p.opening, p.empty
	d.mu.Unlock()
	switch {
	case !clean && !d.others(l, p.id):
		return "", errors.New("that is the last signed-in tab, and Chrome needs one: open another page in it instead")
	case open != nil && open.unseen:
		return "", errors.New("that tab does not answer: ask the person to close it")
	case open != nil:
		return "", errors.New("that tab shows a dialog: go to it with switch_tab and answer it first")
	case empty:
		d.closePage(ctx, l, p) // it has nothing to ask
		return d.after(ctx, l, 0)
	}
	err = d.send(ctx, p, p.s.ClosePage)
	if err != nil && !errors.Is(err, ErrDialog) && !errors.Is(err, cdp.ErrDetached) {
		return "", err
	}
	select {
	case <-p.s.Gone():
		d.mu.Lock()
		p.closing = true
		d.mu.Unlock()
	case <-opening:
		if _, err := d.check(ctx, p); err != nil {
			return "", errors.New("that tab asks whether to leave its page, which is on a site the person did not add: ask them to close it")
		}
		if err := d.activate(ctx, l, p); err != nil {
			return "", err
		}
	case <-time.After(endTimeout):
		return "", errors.New("that tab has not closed yet")
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return d.after(ctx, l, 0)
}

// AnswerDialog accepts or dismisses the page's dialog; text is for a prompt.
func (d *Driver) AnswerDialog(ctx context.Context, accept bool, text string) (string, error) {
	ctx, done, err := d.begin(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	l, err := d.resume(ctx, false)
	if err != nil {
		return "", err
	}
	p, err := d.shown(ctx, l)
	if err != nil {
		return "", err
	}
	d.mu.Lock()
	open := p.dialog
	d.opened, d.following, d.doing = "", "", pressed
	d.mu.Unlock()
	if open == nil {
		return "", errors.New("no dialog is open")
	}
	if open.unseen {
		return "", errors.New("this dialog cannot be answered from here: ask the person")
	}
	if _, err := d.check(ctx, p); err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	d.use(p, false)
	if err := p.s.HandleDialog(ctx, accept, text); err != nil {
		var refused *cdp.Error
		if errors.As(err, &refused) {
			return "", err
		}
		return "", &Sent{err}
	}
	// Chrome says the dialog closed before it answers, but the event may still be queued.
	d.mu.Lock()
	if p.dialog != nil {
		p.dialog, p.opening = nil, make(chan struct{})
	}
	d.mu.Unlock()
	return d.outcome(ctx, l, fill)
}

// Picture photographs what the page shows, as a JPEG at one pixel for each CSS px.
func (d *Driver) Picture(ctx context.Context) ([]byte, error) {
	ctx, done, err := d.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	l, err := d.resume(ctx, false)
	if err != nil {
		return nil, err
	}
	p, err := d.shown(ctx, l)
	if err != nil {
		return nil, err
	}
	before, err := d.check(ctx, p)
	if err != nil {
		return nil, err
	}
	if err := d.activate(ctx, l, p); err != nil {
		return nil, err
	}
	var v cdp.Viewport
	err = d.call(ctx, p, func(ctx context.Context) (err error) {
		v, err = p.s.GetViewport(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	var ratio float64
	err = d.onDocument(ctx, p, `function() { return this.defaultView.devicePixelRatio }`, &ratio)
	if err != nil || ratio <= 0 {
		return nil, fmt.Errorf("the page could not be photographed: %w", err)
	}
	var jpeg []byte
	err = d.call(ctx, p, func(ctx context.Context) (err error) {
		jpeg, err = p.s.CaptureJPEG(ctx, 80, &cdp.Clip{X: v.PageX, Y: v.PageY, Width: v.ClientWidth, Height: v.ClientHeight, Scale: 1 / ratio})
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := d.hidesNothing(ctx, l, p, before); err != nil {
		return nil, err
	}
	after, err := d.check(ctx, p)
	if err != nil {
		return nil, err
	}
	if after.Loader != before.Loader {
		return nil, errors.New("the page changed while it was photographed: try again")
	}
	return jpeg, nil
}
