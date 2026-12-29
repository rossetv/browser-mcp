package drive

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"unicode"

	"browser-mcp/internal/cdp"
)

// covered is the refusal of a press that something else would take, which may be
// a control inside the one meant.
type covered struct {
	by     string
	inside bool
}

func (c *covered) Error() string {
	switch {
	case c.by == "":
		return "that cannot be brought into view, so nothing was pressed"
	case c.inside:
		return "a press there would be on " + c.by + " inside it, which is another thing, so nothing was pressed: " +
			"act on the one meant in it, or use choose where it is a drop-down list"
	}
	return c.by + " covers that, so nothing was pressed: deal with what covers it first, or find another way there"
}

// trial finds what presses would land on, without one, for the sake of one element.
type trial struct {
	d     *Driver
	p     *page
	r     ref
	el    held
	wheel bool // it is turned there, not pressed, so what is in the element is no matter
	known map[int]landing
}

func (d *Driver) trial(p *page, r ref, el held, wheel bool) *trial {
	return &trial{d: d, p: p, r: r, el: el, wheel: wheel, known: map[int]landing{}}
}

// landing is what a press on a node does: reaches says that it is on the element
// itself or a label of it, and not on another thing that does the same.
type landing struct {
	reaches bool
	refusal error
}

// level is a frame that the element is in, 0 for its own: its session, and the
// element there that holds the one before.
func (t *trial) level(i int) hop {
	if i == 0 {
		return hop{s: t.r.s}
	}
	return t.r.hops[len(t.r.hops)-i]
}

// at says what a press at a spot does. Chrome itself is asked what lies there, as
// no script of ours sees into every tree of a page.
func (t *trial) at(ctx context.Context, at spot) (reaches bool, err error) {
	for i := len(at) - 1; ; i-- {
		s := t.level(i).s
		node, frame, err := t.hit(ctx, s, at[i])
		if err != nil {
			return false, err
		}
		for i > 0 && t.level(i-1).s == s {
			i--
		}
		if i == 0 {
			return t.lands(ctx, node, frame)
		}
		// A frame of another process is seen from here as its holder alone.
		if node != t.level(i).owner {
			return false, t.refuse(ctx, s, node, "", false)
		}
	}
}

// hit is the topmost node at a point of a session's outermost frame, or of a frame in it.
func (t *trial) hit(ctx context.Context, s *cdp.Session, at point) (node int, frame string, err error) {
	var r struct {
		BackendNodeID int    `json:"backendNodeId"`
		FrameID       string `json:"frameId"`
	}
	err = t.call(ctx, s, "DOM.getNodeForLocation", map[string]any{
		"x": math.Round(at.X + at.Left), "y": math.Round(at.Y + at.Top),
	}, &r)
	return r.BackendNodeID, r.FrameID, err
}

// call asks about what lies at a point. It may be gone, but the element is not.
func (t *trial) call(ctx context.Context, s *cdp.Session, method string, params, result any) error {
	return t.lost(t.d.call(ctx, t.p, func(ctx context.Context) error { return s.Call(ctx, method, params, result) }))
}

func (t *trial) lost(err error) error {
	if err = gone(err); errors.Is(err, ErrStale) {
		return &covered{}
	}
	return err
}

// lands says what a press on a node of the session's outermost frame, or of one in it, does.
func (t *trial) lands(ctx context.Context, hit int, frame string) (bool, error) {
	// In a frame inside the element's own, its holder there is what counts.
	node := hit
	if frame != t.r.frame {
		tree, err := t.d.frames(ctx, t.p, t.r.s)
		if err != nil {
			return false, t.lost(err)
		}
		for ; frame != t.r.frame; frame = tree.around(frame) {
			if frame == "" {
				return false, t.refuse(ctx, t.r.s, hit, "", false)
			}
			err := t.d.call(ctx, t.p, func(ctx context.Context) (err error) {
				node, err = t.r.s.FrameOwner(ctx, frame)
				return err
			})
			if err != nil {
				return false, t.lost(err)
			}
		}
	}
	l, ok := t.known[node]
	if !ok {
		l.reaches, l.refusal = t.judge(ctx, node)
		t.known[node] = l
	}
	return l.reaches, l.refusal
}

// between is what findBetween says of a node that a press hits.
type between struct {
	reaches bool // the way leads to the element, or to a label of it
	end     int  // where it leads: there, or to the control around both, if any
	// alone says that the outer of the element and the other thing shows nothing
	// but the inner, and field that they are a combobox and its field.
	alone, field bool
	twin, drawn  bool   // the ways in which what covers it may stand for it
	words        string // that show in the element
	things       []thing
	text         int   // a text right in the node hit, 0 for none
	way          []int // up from the node, as far as a script sees
	before       int   // how many of the way are before the end
}

// thing is what a press would act on.
type thing struct {
	node    int
	control bool
	words   string
}

// judge says what a press on a node of the element's own frame does. It is only on
// the element where nothing in between acts by itself. The exceptions:
//   - of two controls one is all there is of the other, and what would be pressed
//     says nothing that the one meant does not;
//   - a combobox and the field that is all of it;
//   - a link over the element that leads where that does;
//   - the picture of a box to tick that cannot be seen itself.
func (t *trial) judge(ctx context.Context, node int) (bool, error) {
	b, err := t.between(ctx, node)
	if err != nil {
		return false, err
	}
	from := node
	if b.text != 0 {
		from = b.text
	}
	var hidden []int // to scripts
	above, err := t.above(ctx, from)
	if err != nil {
		return false, err
	}
	named := map[int]string{}
	for _, n := range above {
		if n.Node == t.r.node {
			// The way through a tree that is closed to scripts.
			if !b.reaches {
				b.reaches, b.alone, b.before = true, false, len(b.way)
			}
			break
		}
		if n.Ignored || !actRoles[plain(text(n.Role))] {
			continue
		}
		named[n.Node] = text(n.Name)
		switch i := slices.Index(b.way, n.Node); {
		case i < 0:
			hidden = append(hidden, n.Node)
		case i < b.before && !slices.ContainsFunc(b.things, func(o thing) bool { return o.node == n.Node }):
			b.things, b.alone = append(b.things, thing{node: n.Node, control: true}), false
		}
	}
	if b.reaches && t.wheel {
		return true, nil
	}
	if len(hidden) > 0 {
		return false, t.refuse(ctx, t.r.s, hidden[0], named[hidden[0]], b.reaches)
	}
	if len(b.things) == 0 && b.reaches {
		return true, nil
	}
	own, err := t.above(ctx, t.r.node)
	if err != nil {
		return false, err
	}
	name := b.words
	if len(own) > 0 && text(own[0].Name) != "" {
		name = text(own[0].Name)
	}
	if b.reaches {
		for _, o := range b.things {
			if !b.alone || !b.field && !says(name, named[o.node]) {
				return false, t.refuse(ctx, t.r.s, o.node, named[o.node], true)
			}
		}
		return true, nil
	}
	if b.twin {
		return false, nil
	}
	same := b.drawn
	if b.end != 0 {
		same = b.alone && (b.field || says(name, named[b.end]))
	}
	for _, o := range b.things {
		same = same && b.drawn && !o.control && (len(wordsIn(o.words)) == 0 || says(name, o.words))
	}
	if !same {
		return false, t.refuse(ctx, t.r.s, node, "", false)
	}
	return false, nil
}

// says is that a name holds every word of another, which has some.
func says(whole, part string) bool {
	all, some := wordsIn(whole), wordsIn(part)
	return len(some) > 0 && !slices.ContainsFunc(some, func(w string) bool { return !slices.Contains(all, w) })
}

func wordsIn(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// between runs findBetween, whose nodes Chrome gives only in a form of its own.
func (t *trial) between(ctx context.Context, node int) (b between, err error) {
	hit, err := t.d.hold(ctx, t.p, t.r.s, node)
	if err != nil {
		return b, t.lost(err)
	}
	var r struct {
		Result struct {
			Deep deep `json:"deepSerializedValue"`
		} `json:"result"`
	}
	err = t.call(ctx, t.r.s, "Runtime.callFunctionOn", map[string]any{
		"objectId": t.el.object, "functionDeclaration": findBetween, "arguments": []map[string]any{{"objectId": hit.object}},
		"serializationOptions": map[string]any{"serialization": "deep", "maxDepth": 4, //nolint:misspell // the browser spells it so
			"additionalParameters": map[string]any{"maxNodeDepth": 0, "includeShadowTree": "none"}},
	}, &r)
	if err != nil {
		return b, err
	}
	said := r.Result.Deep.list()
	if len(said) != 11 {
		return b, &covered{}
	}
	for _, n := range said[0].list() {
		b.way = append(b.way, n.node())
	}
	nth := func(v deep) int {
		i := -1
		if _ = json.Unmarshal(v.Value, &i); i < 0 || i >= len(b.way) {
			return 0
		}
		return b.way[i]
	}
	for i, to := range []any{&b.before, &b.reaches, nil, &b.alone, &b.field, &b.twin, &b.drawn, &b.words} {
		if to != nil {
			_ = json.Unmarshal(said[i+1].Value, to)
		}
	}
	b.end, b.text = nth(said[3]), said[10].node()
	for _, one := range said[9].list() {
		if parts := one.list(); len(parts) == 3 {
			o := thing{node: nth(parts[0])}
			_ = json.Unmarshal(parts[1].Value, &o.control)
			_ = json.Unmarshal(parts[2].Value, &o.words)
			b.things = append(b.things, o)
		}
	}
	return b, nil
}

// deep is a value of a script as Chrome gives it with the nodes in it.
type deep struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

func (v deep) list() (values []deep) {
	if v.Type == "array" {
		_ = json.Unmarshal(v.Value, &values)
	}
	return values
}

func (v deep) node() int {
	var n struct {
		BackendNodeID int `json:"backendNodeId"`
	}
	if v.Type == "node" {
		_ = json.Unmarshal(v.Value, &n)
	}
	return n.BackendNodeID
}

type axNode struct {
	ID      string      `json:"nodeId"`
	Parent  string      `json:"parentId"`
	Ignored bool        `json:"ignored"`
	Role    cdp.AXValue `json:"role"`
	Name    cdp.AXValue `json:"name"`
	Node    int         `json:"backendDOMNodeId"`
}

// above is a node and what is around it as Chrome draws it, through every tree.
func (t *trial) above(ctx context.Context, node int) (list []axNode, err error) {
	var r struct {
		Nodes []axNode `json:"nodes"`
	}
	err = t.call(ctx, t.r.s, "Accessibility.getPartialAXTree", map[string]any{"backendNodeId": node, "fetchRelatives": true}, &r)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]axNode, len(r.Nodes))
	for _, n := range r.Nodes {
		byID[n.ID] = n
		if n.Node == node {
			list = []axNode{n}
		}
	}
	for len(list) > 0 && len(list) <= len(r.Nodes) {
		next, ok := byID[list[len(list)-1].Parent]
		if !ok {
			return list, nil
		}
		list = append(list, next)
	}
	return list, nil
}

// refuse names what a press would be on.
func (t *trial) refuse(ctx context.Context, s *cdp.Session, node int, name string, inside bool) error {
	h, err := t.d.hold(ctx, t.p, s, node)
	if err != nil {
		return t.lost(err)
	}
	var is struct{ Tag, Words string }
	if err := t.d.ask(ctx, t.p, h, describe, &is); err != nil {
		return t.lost(err)
	}
	what := "something (" + plain(is.Tag) + ")"
	// Hidden before it is cut, or the start of a secret would be left.
	if words := []rune(t.d.veil().mask(cmp.Or(strings.TrimSpace(name), is.Words))); len(words) > 0 {
		what += " that says " + quote(string(words[:min(len(words), 60)]))
	}
	return &covered{what, inside}
}
