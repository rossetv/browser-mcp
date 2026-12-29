package drive

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"runtime/debug"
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

var errFault = errors.New("something on this page brought out a fault in these tools")

// sound runs a part of the work so that a mistake of ours costs that part alone.
func sound(run func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("drive panic", "panic", fmt.Sprintf("%T", p), "stack", string(debug.Stack()))
			err = errFault
		}
	}()
	return run()
}

// acts says an element is one to act on.
func acts(n *cdp.AXNode) bool {
	role := plain(text(n.Role))
	return actRoles[role] || role != "RootWebArea" && slices.ContainsFunc(n.Properties, func(p cdp.AXProperty) bool {
		return p.Name == "focusable" && text(p.Value) == "true"
	})
}

// signs gives the sign of each element of a frame that can be acted on. clickable are
// those that only a look at the page tells of.
func signs(nodes []cdp.AXNode, clickable map[int]string) map[int]sign {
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
		}
		for _, id := range n.ChildIDs {
			if c, ok := byID[id]; ok {
				visit(c, i)
			}
		}
		places[i].end, places[i].lastText = len(places), len(texts)
		_, listed := clickable[n.BackendNodeID]
		if n.BackendNodeID == 0 || !listed && (n.Ignored || !acts(n)) {
			return
		}
		if n.Ignored || name == "" && listed {
			name = strings.Join(texts[places[i].firstText:], " ")
		}
		found[n.BackendNodeID] = sign{role: role, name: wordsOf(name)}
		same[called{role, name}] = append(same[called{role, name}], i)
		element[i] = n.BackendNodeID
	}
	if len(nodes) > 0 {
		visit(&nodes[0], -1)
	}
	for _, twins := range same {
		if len(twins) == 1 {
			continue
		}
		slices.Sort(twins)
		for k, i := range twins {
			err := sound(func() error {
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
					// The one before may be around this one, and end after it.
					if k > 0 {
						from = max(from, min(places[twins[k-1]].lastText, row.firstText))
					}
					around = texts[max(from, 0):row.lastText]
				}
				s := found[element[i]]
				s.around = wordsOf(strings.Join(around, "\n"))
				found[element[i]] = s
				return nil
			})
			// One that cannot be told from its twins is given no number.
			if err != nil {
				delete(found, element[i])
			}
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
			var clickable map[int]string
			if slices.ContainsFunc(refs, func(r ref) bool { return r.clickable && in == document{r.s, r.frame} }) {
				if clickable, nodes, err = d.clickable(ctx, p, r.s, r.frame, nodes); err != nil {
					return nil, err
				}
			}
			now[in] = signs(nodes, clickable)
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

// controls is what takes a press by what it is.
const controls = `a[href], area[href], button, input, select, option, textarea, summary, iframe, audio[controls], ` +
	`video[controls], [contenteditable=""], [contenteditable="true"], [role="button"], [role="link"], [role="checkbox"], ` +
	`[role="radio"], [role="switch"], [role="tab"], [role="listbox"], [role="option"], [role="menuitem"], [role="menuitemcheckbox"], ` +
	`[role="menuitemradio"], [role="treeitem"], [role="combobox"], [role="textbox"], [role="searchbox"], ` +
	`[role="spinbutton"], [role="slider"]`

// sees is how a page looks, whatever trees its elements are in, and which of them
// are things of their own. What is listed and what a press may land on both go by
// that, so that no press on one thing lands on another that has a number.
const sees = `
	const controls = '` + controls + `'
	// real is the element of what a style draws before or after it.
	const real = n => 'nodeType' in n ? n : n.element
	const control = n => n.nodeType === 1 && n.matches(controls)
	const up = n => n.assignedSlot || n.parentNode || n.host
	const parent = n => { let p = up(n); while (p && p.nodeType !== 1) p = up(p); return p }
	const hand = n => n?.nodeType === 1 && getComputedStyle(n).cursor === 'pointer'
	// told says that the page itself says a press on this does something. A negative
	// tabindex says only that a script may move the focus there.
	const told = n => control(n) || n.nodeType === 1 &&
		(n.matches('[onclick]') || n.tabIndex >= 0 && n.matches('[tabindex]') || n.localName === 'label' && !!n.control)
	// pointed is a hand that the mouse turns into there and not around it. A label is
	// there to be pressed, so in one the hand must be on a part alone.
	const pointed = n => {
		if (!hand(n) || hand(parent(n))) return false
		const label = n.closest('label')
		return !label?.control || shows(label, k => hand(k) || k === label.control)
	}
	const kids = n => {
		if (n.shadowRoot) return [...n.shadowRoot.childNodes]
		const given = n.localName === 'slot' ? n.assignedNodes() : []
		return given.length ? given : [...n.childNodes]
	}
	// styled gives the words that a style puts before and after what is in an element.
	const styled = n => ['::before', '::after'].map(p => /^"(.*[\p{L}\p{N}].*)"$/u.exec(getComputedStyle(n, p).content)?.[1]).join(' ')
	// shown gives the words that can be seen in a node, with a mark for a picture
	// or a field, but for those of what is left out.
	const shown = (n, out) => {
		if (n.nodeType === 3) return n.data
		if (n.nodeType === 1) {
			if (out?.(n)) return ''
			if (getComputedStyle(n).display !== 'contents') {
				const b = n.getBoundingClientRect()
				if (!n.checkVisibility() || b.width <= 1 && b.height <= 1 && getComputedStyle(n).overflow === 'hidden') return ''
			}
			if (n.matches('img, svg, canvas, video, iframe, input, select, textarea')) return '\u25a1'
		}
		return [...kids(n).map(k => shown(k, out)), n.nodeType === 1 ? styled(n) : ''].join(' ')
	}
	const shows = (n, out) => kids(n).some(k => shown(k, out).trim()) || !!styled(n).trim()
	const words = s => s.toLowerCase().match(/[\p{L}\p{N}]+/gu) ?? []
	const label = n => n.getAttribute('aria-label') || (n.ariaLabelledByElements ?? []).map(l => l.textContent).join(' ')
	// fills says that one thing is all that shows in another.
	const fills = (inner, outer) => !shows(outer, n => n === inner || n === outer.control)
	// The nearest control around a thing, or the label of one.
	const holder = n => { do n = parent(n); while (n && !control(n) && !(n.localName === 'label' && n.control)); return n }
	// acts says that a press on this is of its own. What fills a control is a part of
	// it, unless it is one itself or says what the control's label does not.
	const acts = n => {
		if (control(n)) return true
		if (!told(n) && !pointed(n)) return false
		const over = holder(n)
		if (!over || !fills(n, over)) return true
		const all = words(label(over))
		return all.length > 0 && words(label(n) || shown(n)).some(w => !all.includes(w))
	}
`

// moves has still, which waits while an element moves.
const moves = `
	const frame = () => new Promise(done => { requestAnimationFrame(done); setTimeout(done, 100) })
	// Two frames in the same place are still. What never stops is pressed where it is.
	const still = async el => {
		const place = () => { const b = el.getBoundingClientRect(); return [b.x, b.y, b.width, b.height].join() }
		for (let i = 0, last = ''; i < 120 && last !== place(); i++) { last = place(); await frame() }
	}
`

// findPoints gives points where a press may reach an element: in its own boxes and
// those of its labels, and then in those of what it holds, as the content of a link
// may lie outside the link's box, or be all there is to it. A few are given for
// each thing that lies there, those in the element first.
//
//nolint:misspell // the browser spells behavior so
const findPoints = `async function(middle) {` + sees + moves + `
	if (!this.isConnected) return { gone: true }
	const boxes = n => {
		let of = n
		if (n.nodeType === 3) (of = document.createRange()).selectNodeContents(n)
		return n.nodeType === 1 || n.nodeType === 3 ? [...of.getClientRects()].slice(0, 4).filter(b => b.width > 0 && b.height > 0) : []
	}
	const within = kids(this)
	for (let i = 0; i < within.length && within.length < 200; i++) within.push(...kids(within[i]))
	const own = [this, ...this.labels || []]
	if (middle) {
		const first = [...own, ...within].find(n => boxes(n).length)
		const el = first?.nodeType === 3 ? first.parentElement : first
		el?.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' })
	}
	await still(this)
	const inside = [], others = [], times = new Map()
	let hidden = true
	for (const n of [...own, ...within.slice(0, 60)]) {
		for (const b of boxes(n)) {
			hidden = false
			const left = Math.max(b.left, 0), right = Math.min(b.right, innerWidth)
			const top = Math.max(b.top, 0), bottom = Math.min(b.bottom, innerHeight)
			if (left >= right || top >= bottom) continue
			for (const [fx, fy] of [[.5, .5], [.2, .5], [.8, .5], [.5, .2], [.5, .8], [.05, .05], [.95, .05], [.05, .95], [.95, .95]]) {
				const x = left + fx * (right - left), y = top + fy * (bottom - top)
				const hit = this.getRootNode().elementFromPoint(x, y)
				times.set(hit, (times.get(hit) ?? 0) + 1)
				if (hit && times.get(hit) <= 3) (this.contains(hit) ? inside : others).push({ x, y, left: scrollX, top: scrollY })
			}
		}
	}
	return { hidden, points: [...inside, ...others].slice(0, 60) }
}`

// outward takes a point of the frame that this element holds to the frame it is in.
const outward = `async function(x, y, wait) {` + moves + `
	if (wait) await still(this)
	const b = this.getBoundingClientRect(), s = getComputedStyle(this)
	return {
		x: b.x + (this.clientLeft + parseFloat(s.paddingLeft) + x) * (b.width / this.offsetWidth || 1),
		y: b.y + (this.clientTop + parseFloat(s.paddingTop) + y) * (b.height / this.offsetHeight || 1),
		left: scrollX, top: scrollY,
	}
}`

const follows = `
	// A link that does no more than lead to another page. One to the page itself is
	// a button by another look.
	const page = address => address.split('#')[0]
	const leads = n => n.matches('a[href]') && /^https?:$/.test(n.protocol) && page(n.href) !== page(n.ownerDocument.URL)
`

const isLink = `function() {` + follows + `return leads(this) }`

// findBetween gives what is on the way up from a node that a press hits: as far as
// this element, a label of it, or else the first thing that is around both.
const findBetween = `function(drawn) {` + sees + follows + `
	const hit = real(drawn)
	const around = new Set(), path = []
	for (let n = up(this); n; n = up(n)) around.add(n)
	let end = hit
	while (end && end !== this && !(end.localName === 'label' && end.control === this) && !around.has(end)) {
		path.push(end)
		end = up(end)
	}
	const way = [...path]
	for (let n = end; n; n = up(n)) way.push(n)
	const between = path.filter(acts)
	const reaches = end === this || end?.localName === 'label' && end.control === this
	while (!reaches && end && !control(end)) end = parent(end)

	const [outer, inner] = [end, reaches ? between[0] : this]
	const field = outer?.matches('[role="combobox"]') && inner?.matches('input, textarea')
	// Where a link leads, but for a word that only tells the site which link it was.
	const to = a => {
		const url = new URL(a.href)
		for (const [k, v] of [...url.searchParams]) if (/^(ref|utm_\w+)$/.test(k) && /^[a-z_-]*$/i.test(v)) url.searchParams.delete(k)
		return url.href
	}
	const twins = (a, b) => [a, b].every(n => leads(n) &&
		!n.matches('[onclick], [download], [data-method], [data-turbo-method], [data-remote]')) &&
		(a.href === b.href || b.closest('[aria-hidden="true"]') && to(a) === to(b))
	// A box to tick that cannot be seen itself is drawn by what stands beside it,
	// or around it alone.
	const pictured = () => {
		if (!this.matches('input[type="checkbox"], input[type="radio"]') || this.checkVisibility({ opacityProperty: true })) return false
		for (const next of ['nextElementSibling', 'previousElementSibling']) {
			for (let n = this[next]; n && !control(n) && !n.querySelector(controls); n = n[next]) {
				if (path.includes(n)) return getComputedStyle(n).position !== 'fixed'
			}
		}
		return hit === this.parentElement && [...hit.querySelectorAll(controls)].every(n => n === this)
	}
	const drawnText = n => {
		const all = document.createRange()
		all.selectNode(n)
		return all.getClientRects().length > 0
	}
	// Chrome tells a node only the first time that it is in what is given.
	return [way, path.length, reaches, end ? way.indexOf(end) : -1, !!inner && !!outer && fills(inner, outer), !!field,
		!reaches && between.length === 1 && twins(this, between[0]), !reaches && pictured(), shown(this),
		between.map(n => [way.indexOf(n), control(n), shown(n)]),
		[...hit.childNodes].find(n => n.nodeType === 3 && n.data.trim() && drawnText(n)) ?? null]
}`

const describe = `function() {` + sees + `
	const n = real(this)
	return { tag: n.localName ?? '', words: ((n.nodeType === 1 && label(n)) || n.innerText || '').trim().slice(0, 2000) }
}`

// maxClickable is where findClickable stops.
const maxClickable = 500

// findClickable gives the elements of a frame that a person would press though
// nothing says so but a listener or the hand that the mouse turns into: each with
// what is ticked where it is the label of a box that does not show. A listener
// alone is not enough, as sites have them on whole regions, and one may be out of
// sight for us.
const findClickable = `function() {` + sees + `
	const found = [], roots = [this.document]
	for (let i = 0; i < roots.length; i++) {
		for (const el of roots[i].querySelectorAll('*')) {
			if (el.shadowRoot) roots.push(el.shadowRoot)
			if (found.length >= 500) return found
			if (el.matches('html, body') || control(el)) continue
			const box = el.localName === 'label' ? el.control : null
			if (el.localName === 'label' ? !box || box.checkVisibility() :
				!el.hasAttribute('onclick') && !pointed(el)) continue
			if (!el.checkVisibility({ visibilityProperty: true }) || el.closest('[aria-hidden="true"]')) continue
			// What only wraps a control is pressed by that.
			if (!acts(el) || el.querySelector(controls) && !shows(el, control)) continue
			const inside = [...el.querySelectorAll('*'), el].flatMap(n => [...n.childNodes]).filter(n => n.nodeType === 1 || n.data?.trim())
			const around = []
			for (let n = parent(el); n && !inside.length && around.length < 10; n = parent(n)) around.push(n)
			found.push([el, box && ['checkbox', 'radio'].includes(box.type) ? box.checked : null,
				inside.length > 8 ? [...inside.slice(0, 4), ...inside.slice(-4)] : inside, around])
		}
	}
	return found
}`

// clickable are the elements that findClickable finds, with what is to be said of
// each, and the frame's nodes with those elements among them. A page that it
// cannot look through has none.
func (d *Driver) clickable(ctx context.Context, p *page, s *cdp.Session, frame string, nodes []cdp.AXNode) (map[int]string, []cdp.AXNode, error) {
	var picked []cdp.Picked
	err := d.call(ctx, p, func(ctx context.Context) (err error) {
		picked, err = s.PickIn(ctx, frame, findClickable)
		return err
	})
	if ctx.Err() != nil || errors.Is(err, ErrDialog) || errors.Is(err, errGone) || errors.Is(err, cdp.ErrClosed) {
		return nil, nil, cmp.Or(ctx.Err(), err)
	}
	said := make(map[int]string, len(picked))
	for _, e := range picked {
		said[e.BackendNodeID] = ""
		if e.Says != nil {
			said[e.BackendNodeID] = fmt.Sprintf(" checked=%v", *e.Says)
		}
	}
	return said, graft(nodes, picked), nil
}

// graft puts picked elements into the tree that Chrome left out of it, as it does
// with a span: each around the nodes in it, or else last in what is around it.
func graft(nodes []cdp.AXNode, picked []cdp.Picked) []cdp.AXNode {
	at, parent := map[int]int{}, map[string]int{}
	for i, n := range nodes {
		if n.BackendNodeID != 0 {
			at[n.BackendNodeID] = i
		}
		for _, id := range n.ChildIDs {
			parent[id] = i
		}
	}
	for _, e := range picked {
		if _, there := at[e.BackendNodeID]; there || len(nodes) == 0 {
			continue
		}
		into, from, to := -1, 0, 0
		for _, n := range e.Around {
			if i, ok := at[n]; ok {
				into, from, to = i, len(nodes[i].ChildIDs), len(nodes[i].ChildIDs)
				break
			}
		}
		for _, n := range e.Inside {
			i, ok := at[n]
			if !ok {
				continue
			}
			up, ok := parent[nodes[i].NodeID]
			if !ok {
				continue
			}
			k := slices.Index(nodes[up].ChildIDs, nodes[i].NodeID)
			switch into {
			case -1:
				into, from, to = up, k, k+1
			case up:
				from, to = min(from, k), max(to, k+1)
			}
		}
		if into == -1 {
			continue
		}
		added := cdp.AXNode{NodeID: fmt.Sprint("picked ", e.BackendNodeID), Ignored: true, BackendNodeID: e.BackendNodeID,
			ChildIDs: slices.Clone(nodes[into].ChildIDs[from:to])}
		for _, id := range added.ChildIDs {
			parent[id] = len(nodes)
		}
		parent[added.NodeID] = into
		at[e.BackendNodeID] = len(nodes)
		nodes[into].ChildIDs = slices.Replace(slices.Clone(nodes[into].ChildIDs), from, to, added.NodeID)
		nodes = append(nodes, added)
	}
	return nodes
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

// point is a place in a frame's window, whose document is scrolled that far.
type point struct{ X, Y, Left, Top float64 }

// spot is a place in an element's own frame, and in each frame around that, the
// page's last.
type spot []point

// up follows a point from the element's frame to the page, through the frames'
// holders.
func (d *Driver) up(ctx context.Context, p *page, holders []held, from point, wait bool) (spot, error) {
	at := spot{from}
	for i, h := range holders {
		var next point
		if err := d.ask(ctx, p, h, outward, &next, at[i].X, at[i].Y, wait); err != nil {
			return nil, err
		}
		at = append(at, next)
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
// a mouse reaches it, or its wheel. middle scrolls it away from bars at the edges.
func (d *Driver) aim(ctx context.Context, p *page, r ref, el held, holders []held, middle, wheel bool) (spot, error) {
	if !middle {
		err := gone(d.call(ctx, p, func(ctx context.Context) error { return r.s.ScrollIntoView(ctx, r.node) }))
		// One that has no box may still have a label.
		if err != nil && !errors.Is(err, ErrStale) {
			return nil, err
		}
	}
	var found struct {
		Gone, Hidden bool
		Points       []point
	}
	if err := d.ask(ctx, p, el, findPoints, &found, middle); err != nil {
		return nil, err
	}
	switch {
	case found.Gone:
		return nil, ErrStale
	case found.Hidden:
		return nil, errors.New("that does not show on the page")
	}
	t := d.trial(p, r, el, wheel)
	var refusal error = &covered{}
	var second spot
	for i, from := range found.Points {
		at, err := d.up(ctx, p, holders, from, i == 0)
		if err != nil {
			return nil, err
		}
		reached, err := t.at(ctx, at)
		var c *covered
		switch {
		case errors.As(err, &c):
			if refusal.Error() == (&covered{}).Error() {
				refusal = err
			}
		case err != nil:
			return nil, err
		case reached:
			return at, nil
		case second == nil:
			second = at
		}
	}
	if second != nil {
		return second, nil
	}
	return nil, refusal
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
		at, err := d.aim(ctx, p, r, el, holders, try > 0, false)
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
		if err := d.move(ctx, p, at[len(at)-1]); err != nil {
			return err
		}
		// What opens under a mouse, or came meanwhile, may cover it now.
		if err = d.still(ctx, p, r, el, holders, at); errors.As(err, &c) {
			continue
		}
		if err != nil {
			return err
		}
		return d.button(ctx, p, at[len(at)-1])
	}
	return c
}

// still says that a press would still reach the element at a point.
func (d *Driver) still(ctx context.Context, p *page, r ref, el held, holders []held, at spot) error {
	from := at[0]
	if err := d.ask(ctx, p, el, `function() { return { left: scrollX, top: scrollY } }`, &from); err != nil {
		return err
	}
	again, err := d.up(ctx, p, holders, from, false)
	if err != nil {
		return err
	}
	if !slices.Equal(again, at) {
		return &covered{} // it moved, or its frame did
	}
	_, err = d.trial(p, r, el, false).at(ctx, at)
	return err
}

func (d *Driver) move(ctx context.Context, p *page, at point) error {
	return d.call(ctx, p, func(ctx context.Context) error {
		return p.s.DispatchMouseEvent(ctx, cdp.MouseEvent{Type: "mouseMoved", X: at.X, Y: at.Y})
	})
}

// button presses and lets go in one, so that no stop comes in between and leaves
// the button down.
func (d *Driver) button(ctx context.Context, p *page, at point) error {
	e := cdp.MouseEvent{Type: "mousePressed", X: at.X, Y: at.Y, Button: "left", Buttons: 1, ClickCount: 1}
	return d.send(ctx, p, func(ctx context.Context) error {
		if err := p.s.DispatchMouseEvent(ctx, e); err != nil {
			return err
		}
		e.Type, e.Buttons = "mouseReleased", 0
		return p.s.DispatchMouseEvent(ctx, e)
	})
}
