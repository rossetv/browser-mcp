package drive

import (
	"context"
	"encoding/json"
	"errors"
	"math"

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
			"read the page again and act on the one meant in it, or use choose where it is a drop-down list"
	}
	return c.by + " covers that, so nothing was pressed: read the page again and deal with what covers it first, " +
		"or find another way there"
}

// or is the refusal that tells more of the two, and the first where both do.
func (c *covered) or(other *covered) *covered {
	tells := func(c *covered) int {
		switch {
		case c == nil:
			return 0
		case c.by == "":
			return 1
		case c.inside:
			return 3
		}
		return 2
	}
	if tells(other) > tells(c) {
		return other
	}
	return c
}

// trial finds what presses would land on, without one, for the sake of one element.
type trial struct {
	d     *Driver
	p     *page
	r     ref
	el    held
	wheel bool // it is turned there, not pressed, so what is in the element is no matter
	known map[int]error
}

func (d *Driver) trial(p *page, r ref, el held, wheel bool) *trial {
	return &trial{d: d, p: p, r: r, el: el, wheel: wheel, known: map[int]error{}}
}

// level is a frame that the element is in, 0 for its own: its session, and the
// element there that holds the one before.
func (t *trial) level(i int) hop {
	if i == 0 {
		return hop{s: t.r.s}
	}
	return t.r.hops[len(t.r.hops)-i]
}

// at refuses a spot where a press would not be plainly on the element. Chrome itself
// is asked what lies there, as no script of ours sees into every tree of a page.
func (t *trial) at(ctx context.Context, at spot) error {
	for i := len(at) - 1; ; i-- {
		s := t.level(i).s
		node, frame, err := t.hit(ctx, s, at[i])
		if err != nil {
			return err
		}
		for i > 0 && t.level(i-1).s == s {
			i--
		}
		if i == 0 {
			return t.lands(ctx, node, frame, at[0])
		}
		// A frame of another process is seen from here as its holder alone.
		if node != t.level(i).owner {
			return t.refuse(ctx, s, node, false)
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

// lands judges a node of the session's outermost frame, or of one in it, and the
// place in the element's own frame where it was hit.
func (t *trial) lands(ctx context.Context, hit int, frame string, at point) error {
	// In a frame inside the element's own, its holder there is what counts.
	node := hit
	if frame != t.r.frame {
		tree, err := t.d.frames(ctx, t.p, t.r.s)
		if err != nil {
			return t.lost(err)
		}
		for around := ""; frame != t.r.frame; frame = around {
			if around = tree.around(frame); around == "" {
				return t.refuse(ctx, t.r.s, hit, false) // which lies outside
			}
			err := t.d.call(ctx, t.p, func(ctx context.Context) (err error) {
				node, err = t.r.s.FrameOwner(ctx, frame)
				return err
			})
			if err != nil {
				return t.lost(err)
			}
		}
	}
	if _, ok := t.known[node]; !ok {
		t.known[node] = t.judge(ctx, node)
	}
	if err := t.known[node]; err != nil || t.wheel {
		return err
	}
	h, err := t.d.hold(ctx, t.p, t.r.s, node)
	if err != nil {
		return t.lost(err)
	}
	var bar bool
	if err := t.d.ask(ctx, t.p, h, onBar, &bar, at.X, at.Y); err != nil {
		return t.lost(err)
	}
	if bar {
		return &covered{"a scroll bar", true}
	}
	return nil
}

// judge refuses a node of the element's own frame unless it is in the element, or in
// a label of it, and nothing on the way there acts by itself or holds what cannot be
// seen into: a page, or a tree that is closed to scripts.
func (t *trial) judge(ctx context.Context, node int) error {
	hit, err := t.d.hold(ctx, t.p, t.r.s, node)
	if err != nil {
		return t.lost(err)
	}
	// Chrome gives nodes only in a form of its own.
	var r struct {
		Result struct {
			Deep struct {
				Value []struct {
					Type  string          `json:"type"`
					Value json.RawMessage `json:"value"`
				} `json:"value"`
			} `json:"deepSerializedValue"`
		} `json:"result"`
	}
	err = t.call(ctx, t.r.s, "Runtime.callFunctionOn", map[string]any{
		"objectId": t.el.object, "functionDeclaration": findWay, "arguments": []map[string]any{{"objectId": hit.object}},
		"serializationOptions": map[string]any{"serialization": "deep", "maxDepth": 2, //nolint:misspell // the browser spells it so
			"additionalParameters": map[string]any{"maxNodeDepth": 0, "includeShadowTree": "none"}},
	}, &r)
	if err != nil {
		return err
	}
	var way []int
	acting := -1
	for _, v := range r.Result.Deep.Value {
		var n struct {
			BackendNodeID int `json:"backendNodeId"`
		}
		if v.Type == "node" && json.Unmarshal(v.Value, &n) == nil {
			way = append(way, n.BackendNodeID)
		} else if v.Type == "number" {
			_ = json.Unmarshal(v.Value, &acting)
		}
	}
	switch {
	case len(way) == 0:
		return t.refuse(ctx, t.r.s, node, false)
	case t.wheel:
		return nil
	case acting >= 0 && acting < len(way):
		return t.refuse(ctx, t.r.s, way[acting], true)
	}
	for _, n := range way {
		if hides, err := t.hides(ctx, n); err != nil {
			return err
		} else if hides {
			return t.refuse(ctx, t.r.s, n, true)
		}
	}
	return nil
}

// hides says that a node holds what no script of ours sees.
func (t *trial) hides(ctx context.Context, node int) (bool, error) {
	var r struct {
		Node struct {
			FrameID     string `json:"frameId"`
			ShadowRoots []struct {
				Type string `json:"shadowRootType"`
			} `json:"shadowRoots"`
		} `json:"node"`
	}
	err := t.call(ctx, t.r.s, "DOM.describeNode", map[string]any{"backendNodeId": node}, &r)
	hides := r.Node.FrameID != "" && r.Node.FrameID != t.r.frame
	for _, root := range r.Node.ShadowRoots {
		// The asked-for element's own tree is part of it.
		hides = hides || root.Type == "closed" && node != t.r.node
	}
	return hides, err
}

// refuse names what a press would be on.
func (t *trial) refuse(ctx context.Context, s *cdp.Session, node int, inside bool) error {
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
	if words := []rune(t.d.veil().mask(is.Words)); len(words) > 0 {
		what += " that says " + quote(string(words[:min(len(words), 60)]))
	}
	return &covered{what, inside}
}
