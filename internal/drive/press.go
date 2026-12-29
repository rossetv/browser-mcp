package drive

import (
	"context"
	"crypto/sha256"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"browser-mcp/internal/cdp"
)

// sign is what an element was said to be along with its number. A page can put
// another thing in the same element, so an act compares it first.
type sign struct {
	role string
	name words
	// around is the text that tells the element from others of the same role and
	// name, such as one "Book" of many: that of its row. It is empty for the only one.
	around words
}

// words stands for a text that is kept only to be compared, as a sign outlives
// the page and the text may hold a secret.
type words struct {
	whole, shape string  // digests of the text, and of it without its numbers
	numbers      []int64 // a time counts as one, in its smallest unit
}

// clockRe is for a number, or for a time such as 1:04:59 or 4 min 59.
var clockRe = regexp.MustCompile(`(?i)\d+(\s*(:|h|hrs?|hours?|m|mins?|minutes?)[\s,]*\d+){0,2}`)

func wordsOf(s string) words {
	if s == "" {
		return words{}
	}
	w := words{whole: digest(s)}
	w.shape = digest(clockRe.ReplaceAllStringFunc(s, func(clock string) string {
		var n int64
		for _, part := range numberRe.FindAllString(clock, -1) {
			if len(part) > 9 {
				return clock
			}
			unit, _ := strconv.ParseInt(part, 10, 64)
			n = n*60 + unit
		}
		w.numbers = append(w.numbers, n)
		return "\x00"
	}))
	return w
}

var numberRe = regexp.MustCompile(`\d+`)

func (s sign) is(other sign) bool {
	return s.role == other.role && s.name.whole == other.name.whole && s.around.whole == other.around.whole
}

// but says two signs are the same but for their numbers.
func (s sign) but(other sign) bool {
	return s.role == other.role && s.name.shape == other.name.shape && s.around.shape == other.around.shape
}

func (s sign) numbers() []int64 { return slices.Concat(s.name.numbers, s.around.numbers) }

// ticked says that every number that changed is a clock: from what was read to a
// first look, and on to a second one, it went one way by the time that passed.
func ticked(read, first, second []int64, before, between time.Duration) bool {
	near := func(steps int64, passed, slack time.Duration) bool {
		off := time.Duration(max(steps, -steps))*time.Second - passed
		return max(off, -off) <= slack
	}
	for i := range read {
		a, b := first[i]-read[i], second[i]-first[i]
		if a == 0 && b == 0 {
			continue
		}
		// A page counts in its own time, which falls behind a little.
		if b == 0 || a != 0 && (a < 0) != (b < 0) ||
			!near(b, between, 1500*time.Millisecond) || !near(a, before, 2*time.Second+before/20) {
			return false
		}
	}
	return true
}

// A row holds no more texts than this: with more it is a region of the page,
// where something unrelated changes all the time.
const rowTexts = 40

// acts says an element is one to act on.
func acts(n *cdp.AXNode) bool {
	role := plain(text(n.Role))
	return actRoles[role] || role != "RootWebArea" && slices.ContainsFunc(n.Properties, func(p cdp.AXProperty) bool {
		return p.Name == "focusable" && text(p.Value) == "true"
	})
}

// signs gives the sign of each element of a frame that can be acted on.
func signs(nodes []cdp.AXNode) map[int]sign {
	// place is where a node and all in it lie, in the page's order.
	type place struct{ parent, end, firstText, lastText int }
	byID := make(map[string]*cdp.AXNode, len(nodes))
	for i := range nodes {
		byID[nodes[i].NodeID] = &nodes[i]
	}
	var places []place
	var texts []string
	found := map[int]sign{}
	type called struct{ role, name string }
	same := map[called][]int{}
	element := map[int]int{}
	var visit func(n *cdp.AXNode, parent int)
	visit = func(n *cdp.AXNode, parent int) {
		i := len(places)
		places = append(places, place{parent: parent, firstText: len(texts)})
		role, name := plain(text(n.Role)), strings.TrimSpace(text(n.Name))
		if !n.Ignored {
			if (role == "StaticText" || role == "image") && name != "" {
				texts = append(texts, name)
			}
			if acts(n) && n.BackendNodeID != 0 {
				found[n.BackendNodeID] = sign{role: role, name: wordsOf(name)}
				same[called{role, name}] = append(same[called{role, name}], i)
				element[i] = n.BackendNodeID
			}
		}
		for _, id := range n.ChildIDs {
			if c, ok := byID[id]; ok {
				visit(c, i)
			}
		}
		places[i].end, places[i].lastText = len(places), len(texts)
	}
	if len(nodes) > 0 {
		visit(&nodes[0], -1)
	}
	for _, twins := range same {
		if len(twins) == 1 {
			continue
		}
		for k, i := range twins {
			// The row is the largest thing around it with no other of its kind in it.
			row := places[i]
			for a := row.parent; a >= 0; a = places[a].parent {
				p := places[a]
				if k > 0 && twins[k-1] >= a || k+1 < len(twins) && twins[k+1] < p.end || p.lastText-p.firstText > rowTexts {
					break
				}
				row = p
			}
			around := texts[row.firstText:row.lastText]
			if len(around) == places[i].lastText-places[i].firstText {
				// Not in a row: what stands before it is all there is.
				from := row.firstText - 3
				if k > 0 {
					from = max(from, places[twins[k-1]].lastText)
				}
				around = texts[max(from, 0):row.lastText]
			}
			s := found[element[i]]
			s.around = wordsOf(strings.Join(around, "\n"))
			found[element[i]] = s
		}
	}
	return found
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return string(sum[:])
}

// same says that elements still are what Claude was told they are. Where only
// numbers differ it looks twice, as a clock may run in a name.
func (d *Driver) same(ctx context.Context, p *page, refs ...ref) error {
	first, err := d.signsOf(ctx, p, refs)
	if err != nil {
		return err
	}
	at, equal := d.now(), true
	for i, r := range refs {
		if !r.sign.but(first[i]) {
			return ErrStale
		}
		equal = equal && r.sign.is(first[i])
	}
	if equal {
		return nil
	}
	if err := d.wait(ctx, time.Second+100*time.Millisecond); err != nil {
		return err
	}
	second, err := d.signsOf(ctx, p, refs)
	if err != nil {
		return err
	}
	between := d.now().Sub(at)
	for i, r := range refs {
		if !r.sign.but(second[i]) ||
			!ticked(r.sign.numbers(), first[i].numbers(), second[i].numbers(), at.Sub(r.read), between) {
			return ErrStale
		}
	}
	return nil
}

// signsOf gives the signs that elements have now, as far as the refs' own go.
func (d *Driver) signsOf(ctx context.Context, p *page, refs []ref) ([]sign, error) {
	type document struct {
		s     *cdp.Session
		frame string
	}
	now := map[document]map[int]sign{}
	list := make([]sign, len(refs))
	for i, r := range refs {
		in := document{r.s, r.frame}
		if now[in] == nil {
			var tree cdp.AXTree
			err := d.call(ctx, p, func(ctx context.Context) (err error) {
				tree, err = r.s.GetAXTree(ctx, r.frame)
				return err
			})
			if err != nil {
				return nil, gone(err)
			}
			nodes, err := tree.Nodes()
			if err != nil {
				return nil, err
			}
			now[in] = signs(nodes)
		}
		list[i] = now[in][r.node]
		if r.sign.around.whole == "" {
			list[i].around = words{}
		}
	}
	return list, nil
}

// gone makes of Chrome's own errors about an element that it is no longer there.
func gone(err error) error {
	var refused *cdp.Error
	if errors.As(err, &refused) || errors.Is(err, cdp.ErrDetached) || errors.Is(err, cdp.ErrCrashed) {
		return ErrStale
	}
	return err
}

// covered is the refusal of a press that something else would take.
type covered struct{ by string }

func (c *covered) Error() string {
	if c.by == "" {
		return "that cannot be brought into view, so nothing was pressed"
	}
	return c.by + " covers that, so nothing was pressed: deal with what covers it first"
}

// reach has at, which says how a press at a point of el's own frame would reach
// el: 2 is as
// itself, or by its label, 1 is through another control in it, 0 is not at all.
const reach = `
	const control = 'a[href], button, input, select, textarea, summary, [role="button"], [role="link"], [role="checkbox"], [role="switch"], [role="tab"], [role="menuitem"]'
	const under = (n, top) => {
		const path = []
		for (; n; n = n.assignedSlot || n.parentNode || n.host) {
			if (n === top) return path
			path.push(n)
		}
		return null
	}
	const at = (el, x, y) => {
		const root = el.getRootNode(), hit = root.elementFromPoint(x, y)
		if (!hit) return { how: 0, by: null }
		const others = path => path.some(n => n.nodeType === 1 && n.matches(control))
		const inside = under(hit, el)
		if (inside) return { how: others(inside) ? 1 : 2 }
		for (const label of el.labels || []) {
			const path = under(hit, label)
			if (path && !others(path)) return { how: 2 }
		}
		// Words given to a component lie in it, though they are not of its tree.
		if (hit === root.host && el.querySelector('slot')) return { how: 2 }
		return { how: 0, by: { tag: hit.localName, words: (hit.getAttribute('aria-label') || hit.innerText || '').trim().slice(0, 2000) } }
	}
	const frame = () => new Promise(done => { requestAnimationFrame(done); setTimeout(done, 100) })
	// Two frames in the same place are still. What never stops is pressed where it is.
	const still = async el => {
		const place = () => { const b = el.getBoundingClientRect(); return [b.x, b.y, b.width, b.height].join() }
		for (let i = 0, last = ''; i < 120 && last !== place(); i++) { last = place(); await frame() }
	}
`

// findPoints gives points of an element, or of its label, where a press reaches it.
//
//nolint:misspell // the browser spells behavior so
const findPoints = `async function(middle) {` + reach + `
	if (!this.isConnected) return { gone: true }
	if (middle) this.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' })
	await still(this)
	const boxes = [this, ...this.labels || []].flatMap(el => [...el.getClientRects()].slice(0, 4))
		.filter(b => b.width > 0 && b.height > 0)
	if (!boxes.length) return { hidden: true }
	const points = [[], []]
	let by = null
	for (const b of boxes) {
		const left = Math.max(b.left, 0), right = Math.min(b.right, innerWidth)
		const top = Math.max(b.top, 0), bottom = Math.min(b.bottom, innerHeight)
		if (left >= right || top >= bottom) continue
		for (const [fx, fy] of [[.5, .5], [.2, .5], [.8, .5], [.5, .2], [.5, .8]]) {
			const x = left + fx * (right - left), y = top + fy * (bottom - top)
			const a = at(this, x, y)
			if (a.how) points[2 - a.how].push([x, y])
			else by ||= a.by
		}
	}
	return { points: points.flat().slice(0, 6), by }
}`

const reached = `function(x, y) {` + reach + `
	const a = at(this, x, y)
	return { ok: a.how > 0, x, y, by: a.by }
}`

// outward takes a point of the frame that this element holds to the frame it is in.
const outward = `async function(x, y, wait) {` + reach + `
	if (wait) await still(this)
	const b = this.getBoundingClientRect(), s = getComputedStyle(this)
	x = b.x + (this.clientLeft + parseFloat(s.paddingLeft) + x) * (b.width / this.offsetWidth || 1)
	y = b.y + (this.clientTop + parseFloat(s.paddingTop) + y) * (b.height / this.offsetHeight || 1)
	const a = at(this, x, y)
	return { ok: a.how > 0, x, y, by: a.by }
}`

type cover struct {
	Tag   string `json:"tag"`
	Words string `json:"words"`
}

func (d *Driver) refusal(c *cover) *covered {
	if c == nil {
		return &covered{}
	}
	what := "something (" + plain(c.Tag) + ")"
	// Hidden before it is cut, or the start of a secret would be left.
	if words := []rune(d.veil().mask(c.Words)); len(words) > 0 {
		what += " that says " + quote(string(words[:min(len(words), 60)]))
	}
	return &covered{what}
}

// held is an element of a page as a function of ours gets it.
type held struct {
	s      *cdp.Session
	object string
}

func (d *Driver) hold(ctx context.Context, p *page, s *cdp.Session, node int) (held, error) {
	h := held{s: s}
	err := d.call(ctx, p, func(ctx context.Context) (err error) {
		h.object, err = s.ResolveNode(ctx, node)
		return err
	})
	if err != nil {
		return held{}, gone(err)
	}
	return h, nil
}

// ask runs a fixed function of ours that only looks at the element, or scrolls to it.
func (d *Driver) ask(ctx context.Context, p *page, h held, function string, result any, args ...any) error {
	return gone(d.call(ctx, p, func(ctx context.Context) error {
		return h.s.CallFunctionOn(ctx, h.object, function, result, args...)
	}))
}

// spot is a point of an element: in its own frame, and in the page.
type spot struct{ x, y, pageX, pageY float64 }

// up follows a point from the element's frame to the page, through the frames'
// holders. It gives the refusal of the first one that something covers.
func (d *Driver) up(ctx context.Context, p *page, holders []held, x, y float64, wait bool) (spot, error) {
	at := spot{x, y, x, y}
	for _, h := range holders {
		var next struct {
			OK   bool
			X, Y float64
			By   *cover
		}
		if err := d.ask(ctx, p, h, outward, &next, at.pageX, at.pageY, wait); err != nil {
			return at, err
		}
		if !next.OK {
			return at, d.refusal(next.By)
		}
		at.pageX, at.pageY = next.X, next.Y
	}
	return at, nil
}

// target is an element and the holders of the frames it is in, inside out.
func (d *Driver) target(ctx context.Context, p *page, r ref) (el held, holders []held, err error) {
	if el, err = d.hold(ctx, p, r.s, r.node); err != nil {
		return el, nil, err
	}
	for _, h := range slices.Backward(r.hops) {
		holder, err := d.hold(ctx, p, h.s, h.owner)
		if err != nil {
			return el, nil, err
		}
		holders = append(holders, holder)
	}
	return el, holders, nil
}

// aim brings an element into view, waits while it moves, and finds a point where
// a mouse reaches it. middle scrolls it away from bars at the edges.
func (d *Driver) aim(ctx context.Context, p *page, r ref, el held, holders []held, middle bool) (spot, error) {
	if !middle {
		err := gone(d.call(ctx, p, func(ctx context.Context) error { return r.s.ScrollIntoView(ctx, r.node) }))
		// One that has no box may still have a label.
		if err != nil && !errors.Is(err, ErrStale) {
			return spot{}, err
		}
	}
	var found struct {
		Gone, Hidden bool
		Points       [][2]float64
		By           *cover
	}
	if err := d.ask(ctx, p, el, findPoints, &found, middle); err != nil {
		return spot{}, err
	}
	switch {
	case found.Gone:
		return spot{}, ErrStale
	case found.Hidden:
		return spot{}, errors.New("that does not show on the page")
	}
	var refusal error = d.refusal(found.By)
	for i, point := range found.Points {
		at, err := d.up(ctx, p, holders, point[0], point[1], i == 0)
		var c *covered
		if !errors.As(err, &c) {
			return at, err
		}
		refusal = err
	}
	return spot{}, refusal
}

// press is the one way a mouse button goes down: on an element that still is
// what Claude was told, at a point where nothing else takes it.
func (d *Driver) press(ctx context.Context, p *page, r ref) error {
	el, holders, err := d.target(ctx, p, r)
	if err != nil {
		return err
	}
	var c *covered
	for try := range 3 {
		at, err := d.aim(ctx, p, r, el, holders, try > 0)
		if errors.As(err, &c) {
			continue
		}
		if err != nil {
			return err
		}
		// After the scrolling, which can make a long list use its rows again.
		if err := d.same(ctx, p, r); err != nil {
			return err
		}
		if err := d.move(ctx, p, at); err != nil {
			return err
		}
		// What opens under a mouse, or came meanwhile, may cover it now.
		if err = d.still(ctx, p, el, holders, at); errors.As(err, &c) {
			continue
		}
		if err != nil {
			return err
		}
		return d.button(ctx, p, at)
	}
	return c
}

// still says that a press would still reach the element at a point.
func (d *Driver) still(ctx context.Context, p *page, el held, holders []held, at spot) error {
	var now struct {
		OK bool
		By *cover
	}
	if err := d.ask(ctx, p, el, reached, &now, at.x, at.y); err != nil {
		return err
	}
	if !now.OK {
		return d.refusal(now.By)
	}
	again, err := d.up(ctx, p, holders, at.x, at.y, false)
	if err == nil && again != at {
		return &covered{} // its frame moved
	}
	return err
}

func (d *Driver) move(ctx context.Context, p *page, at spot) error {
	return d.call(ctx, p, func(ctx context.Context) error {
		return p.s.DispatchMouseEvent(ctx, cdp.MouseEvent{Type: "mouseMoved", X: at.pageX, Y: at.pageY})
	})
}

// button presses and lets go in one, so that no stop comes in between and leaves
// the button down.
func (d *Driver) button(ctx context.Context, p *page, at spot) error {
	e := cdp.MouseEvent{Type: "mousePressed", X: at.pageX, Y: at.pageY, Button: "left", Buttons: 1, ClickCount: 1}
	return d.send(ctx, p, func(ctx context.Context) error {
		if err := p.s.DispatchMouseEvent(ctx, e); err != nil {
			return err
		}
		e.Type, e.Buttons = "mouseReleased", 0
		return p.s.DispatchMouseEvent(ctx, e)
	})
}
