package drive

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"browser-mcp/internal/cdp"
)

const (
	quiet   = 500 * time.Millisecond
	longest = 10 * time.Second
	// fill is how much longer an opened page that looks unfinished is given.
	fill = 5 * time.Second
)

// Open goes to an address: in the signed-in window for an added site, and in the
// task's clean window for any other.
func (d *Driver) Open(ctx context.Context, address string) (string, error) {
	if !isWeb(address) {
		return "", errors.New("only an http or https address can be opened, its host in ASCII")
	}
	ctx, done := d.begin(ctx)
	defer done()
	l, err := d.connected(ctx)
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
	d.opened = ""
	p.refused = false
	d.mu.Unlock()
	err = d.call(ctx, p, func(ctx context.Context) error { return p.s.Navigate(ctx, address) })
	// A load the first lock stopped, or that opened a dialog, is told by the page read.
	aborted := err != nil && strings.Contains(err.Error(), "ERR_ABORTED")
	if err != nil && !aborted && !errors.Is(err, cdp.ErrDetached) && !errors.Is(err, errGone) && !errors.Is(err, ErrDialog) {
		return "", fmt.Errorf("the page did not load: %w", err)
	}
	d.mu.Lock()
	if aborted && !p.refused {
		d.noteLocked("That address gave no page: it may be a download, or its answer was empty. This is what the tab shows now.")
	}
	d.mu.Unlock()
	return d.after(ctx, l, true)
}

// tabFor picks a tab of the window wanted, or makes one.
func (d *Driver) tabFor(ctx context.Context, l *link, clean bool) (*page, error) {
	made := false
	d.mu.Lock()
	id := d.clean
	d.mu.Unlock()
	if clean && id == "" {
		var err error
		if id, err = l.c.Browser().CreateBrowserContext(ctx); err != nil {
			return nil, err
		}
		made = true
		d.mu.Lock()
		d.clean = id
		d.mu.Unlock()
	}
	web, err := d.web(ctx, l)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	current := d.current
	d.mu.Unlock()
	var pick string
	for _, t := range web {
		if in := id != "" && t.BrowserContextID == id; in != clean {
			continue
		}
		blank := t.URL == "about:blank" || strings.HasPrefix(t.URL, "chrome://new")
		d.mu.Lock()
		p := l.pages[t.TargetID]
		dialog := p != nil && p.dialog != nil
		d.mu.Unlock()
		// The person's own page on a site not added is left as it is, and a tab
		// with a dialog open would load nothing.
		if !clean && (dialog || !blank && !d.added(t.URL)) {
			continue
		}
		switch {
		case t.TargetID == current:
			return d.pageOf(ctx, l, current)
		// In the signed-in window only an empty tab is taken over, or the one shown.
		case pick == "" && (clean || blank):
			pick = t.TargetID
		}
	}
	if pick == "" {
		in := ""
		if clean {
			in = id
		}
		if pick, err = l.c.Browser().CreateTarget(ctx, "about:blank", in, made); err != nil {
			return nil, err
		}
	}
	return d.pageOf(ctx, l, pick)
}

func (d *Driver) activate(ctx context.Context, l *link, p *page) error {
	d.mu.Lock()
	d.current = p.id
	d.mu.Unlock()
	return l.c.Browser().ActivateTarget(ctx, p.id)
}

// act runs one act on the page shown, and reads the page once it has settled.
func (d *Driver) act(ctx context.Context, do func(context.Context, *link, *page) error) (string, error) {
	ctx, done := d.begin(ctx)
	defer done()
	l, err := d.connected(ctx)
	if err != nil {
		return "", err
	}
	p, err := d.shown(ctx, l)
	if err != nil {
		return "", err
	}
	d.mu.Lock()
	open := p.dialog != nil
	d.opened = ""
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
	// Changes count from before the act.
	d.quietFor(ctx, p)
	err = do(ctx, l, p)
	var sent *Sent
	if err != nil && !errors.As(err, &sent) {
		return "", err
	}
	// An act that opens a dialog is answered only once that is closed, and one
	// that closes its own tab is not answered at all.
	if err != nil && !errors.Is(err, ErrDialog) && !errors.Is(err, cdp.ErrDetached) {
		d.note("The page did not say whether that was done: look before doing it again.")
	}
	return d.outcome(ctx, l)
}

// outcome reads the page after an act that was sent to it.
func (d *Driver) outcome(ctx context.Context, l *link) (string, error) {
	text, err := d.after(ctx, l, false)
	if err != nil {
		return "", &Sent{err}
	}
	return text, nil
}

// after waits for the page to settle, follows a pop-up, and reads. A page just
// opened is waited for longer while it looks unfinished.
func (d *Driver) after(ctx context.Context, l *link, opened bool) (string, error) {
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
		if open {
			break
		}
		settledNow := false
		if loading {
			calm = time.Now()
		} else if since, ok := d.quietFor(ctx, p); ok {
			settledNow = since >= quiet && time.Since(calm) >= quiet
		}
		if settledNow || time.Since(start) >= longest {
			if !opened || !d.unfinished(ctx, p) {
				break
			}
			if settled.IsZero() {
				settled = time.Now()
			}
			if time.Since(settled) >= fill {
				d.note("This page still looks unfinished: read it again in a moment.")
				break
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := d.activate(ctx, l, p); err != nil {
		return "", err
	}
	return d.read(ctx, l, p, 1)
}

// A skeleton is told from a page that is simply short by saying it is busy, by
// an animation without end, or by showing nothing at all.
const looksUnfinished = `function() {
	if (this.readyState !== 'complete') return true
	const roots = [this]
	let length = 0, things = false, busy = false
	for (let i = 0; i < roots.length; i++) {
		for (const el of roots[i].querySelectorAll('*')) {
			if (el.shadowRoot) roots.push(el.shadowRoot)
			if (!el.checkVisibility({ visibilityProperty: true })) continue
			for (const n of el.childNodes) if (n.nodeType === 3) length += n.data.trim().length
			things ||= el.matches('input, textarea, select, iframe, video, canvas, img[alt]:not([alt=""])')
			busy ||= el.matches('[aria-busy="true"], progress:not([value]), [role="progressbar"]:not([aria-valuenow])')
		}
	}
	const endless = () => this.getAnimations().some(a =>
		a.playState === 'running' && a.effect?.getComputedTiming().iterations === Infinity)
	return length === 0 && !things || length < 500 && (busy || endless())
}`

// unfinished says the page has next to nothing on it yet. It is false where the
// page may not be read.
func (d *Driver) unfinished(ctx context.Context, p *page) bool {
	if _, err := d.check(ctx, p); err != nil {
		return false
	}
	var yes bool
	err := d.onDocument(ctx, p, looksUnfinished, &yes)
	return err == nil && yes
}

// onDocument runs a function of ours on the page's document.
func (d *Driver) onDocument(ctx context.Context, p *page, function string, result any) error {
	return d.call(ctx, p, func(ctx context.Context) error {
		root, err := p.s.GetDocument(ctx)
		if err != nil {
			return err
		}
		object, err := p.s.ResolveNode(ctx, root.BackendNodeID)
		if err != nil {
			return err
		}
		return p.s.CallFunctionOn(ctx, object, function, result)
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
	if errors.Is(err, cdp.ErrDetached) {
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

// Dates cannot be typed, so their value is set.
const typing = `
	const dated = this.tagName === 'INPUT' && ['date', 'time', 'datetime-local', 'month', 'week'].includes(this.type)
	const typed = this.tagName === 'TEXTAREA' || this.isContentEditable ||
		(this.tagName === 'INPUT' && ['text', 'email', 'password', 'tel', 'number', 'search', 'url'].includes(this.type))
	const field = (typed || dated) && !this.disabled && !this.readOnly
`

const isField = `function() {` + typing + `return field }`

// takeText gets a field ready to be typed over.
const takeText = `function(value) {` + typing + `
	if (!field) return 'not'
	this.focus()
	if (this.getRootNode().activeElement !== this) return 'lost'
	if (dated) {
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
		refs := make([]ref, len(fields))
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
			var ok bool
			if err := d.ask(ctx, p, h, isField, &ok); err != nil {
				return err
			}
			if !ok {
				return notField(field.Ref)
			}
			refs[i] = r
		}
		if err := d.same(ctx, p, refs...); err != nil {
			return err
		}
		for i, field := range fields {
			// What is typed in one field changes the words around the next.
			refs[i].sign.around = ""
			err := d.fill(ctx, p, refs[i], field)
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

func (d *Driver) fill(ctx context.Context, p *page, r ref, field Field) error {
	if err := d.there(ctx, p, r); err != nil {
		return err
	}
	// Some pages lay words over a field: it takes the focus without a press.
	var c *covered
	if err := d.press(ctx, p, r); err != nil && !errors.As(err, &c) {
		return err
	}
	state, err := d.on(ctx, p, r, takeText, field.Value)
	switch {
	case err != nil:
		return err
	case state == "not":
		return notField(field.Ref)
	case state == "lost":
		return fmt.Errorf("[%d] did not take the focus", field.Ref)
	case state == "ok" && field.Value == "":
		return d.key(ctx, p, r.s, keys["Delete"])
	case state == "ok":
		return d.send(ctx, p, func(ctx context.Context) error { return r.s.InsertText(ctx, field.Value) })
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

func (d *Driver) key(ctx context.Context, p *page, s *cdp.Session, e cdp.KeyEvent) error {
	down, up := e, e
	down.Type, up.Type, up.Text = "keyDown", "keyUp", ""
	if down.Text == "" {
		down.Type = "rawKeyDown"
	}
	return d.send(ctx, p, func(ctx context.Context) error {
		if err := s.DispatchKeyEvent(ctx, down); err != nil {
			return err
		}
		return s.DispatchKeyEvent(ctx, up)
	})
}

// Press presses one key, such as Enter or ArrowDown.
func (d *Driver) Press(ctx context.Context, key string) (string, error) {
	e, ok := keys[key]
	if !ok {
		return "", errors.New("no such key: Enter, Tab, Escape, Backspace, Delete, Space, the arrows, Home, End, PageUp or PageDown")
	}
	return d.act(ctx, func(ctx context.Context, _ *link, p *page) error { return d.key(ctx, p, p.s, e) })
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
			at, err := d.aim(ctx, p, r, el, holders, false)
			var c *covered
			if errors.As(err, &c) {
				at, err = d.aim(ctx, p, r, el, holders, true)
			}
			if err != nil {
				return err
			}
			x, y = at.pageX, at.pageY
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
		clean := d.clean != "" && p.context == d.clean
		d.mu.Unlock()
		// A page Chrome kept comes back without a load for the first lock to see.
		if to := history[at-1]; !clean && !d.added(to.URL) {
			return &Blocked{Site: siteOf(to.URL)}
		}
		return d.send(ctx, p, func(ctx context.Context) error { return p.s.NavigateToHistoryEntry(ctx, history[at-1].ID) })
	})
}

// SwitchTab shows the tab of a number in the list that Read gives.
func (d *Driver) SwitchTab(ctx context.Context, n int) (string, error) {
	ctx, done := d.begin(ctx)
	defer done()
	l, err := d.connected(ctx)
	if err != nil {
		return "", err
	}
	web, err := d.web(ctx, l)
	if err != nil {
		return "", err
	}
	var id string
	d.mu.Lock()
	for _, t := range web {
		if d.tabs[t.TargetID] == n {
			id = t.TargetID
		}
	}
	d.opened = ""
	d.mu.Unlock()
	if id == "" {
		return "", errors.New("there is no such tab")
	}
	p, err := d.pageOf(ctx, l, id)
	if err != nil {
		return "", err
	}
	if _, err := d.check(ctx, p); err != nil {
		return "", err
	}
	if err := d.activate(ctx, l, p); err != nil {
		return "", err
	}
	return d.after(ctx, l, false)
}

// AnswerDialog accepts or dismisses the page's dialog; text is for a prompt.
func (d *Driver) AnswerDialog(ctx context.Context, accept bool, text string) (string, error) {
	ctx, done := d.begin(ctx)
	defer done()
	l, err := d.connected(ctx)
	if err != nil {
		return "", err
	}
	p, err := d.shown(ctx, l)
	if err != nil {
		return "", err
	}
	d.mu.Lock()
	open := p.dialog
	d.opened = ""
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
	return d.outcome(ctx, l)
}

// Picture photographs what the page shows, as a JPEG at one pixel for each CSS px.
func (d *Driver) Picture(ctx context.Context) ([]byte, error) {
	ctx, done := d.begin(ctx)
	defer done()
	l, err := d.connected(ctx)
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
