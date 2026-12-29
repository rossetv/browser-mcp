package cdp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// The typed calls. Target calls go to Browser(), the rest to a target's session.

type params = map[string]any

// CreateTarget opens a page in the browser context, or in the default one if
// contextID is empty. Conn.Session then waits for its session.
func (s *Session) CreateTarget(ctx context.Context, url, contextID string, newWindow bool) (string, error) {
	p := params{"url": url, "newWindow": newWindow}
	if contextID != "" {
		p["browserContextId"] = contextID
	}
	var r struct {
		TargetID string `json:"targetId"`
	}
	err := s.Call(ctx, "Target.createTarget", p, &r)
	return r.TargetID, err
}

// CloseTarget closes a page.
func (s *Session) CloseTarget(ctx context.Context, targetID string) error {
	return s.Call(ctx, "Target.closeTarget", params{"targetId": targetID}, nil)
}

// ActivateTarget brings a page to the front.
func (s *Session) ActivateTarget(ctx context.Context, targetID string) error {
	return s.Call(ctx, "Target.activateTarget", params{"targetId": targetID}, nil)
}

// GetTargets lists the targets as they are now.
func (s *Session) GetTargets(ctx context.Context) ([]TargetInfo, error) {
	var r struct {
		TargetInfos []TargetInfo `json:"targetInfos"`
	}
	err := s.Call(ctx, "Target.getTargets", nil, &r)
	return r.TargetInfos, err
}

// CreateBrowserContext makes a context with cookies of its own.
func (s *Session) CreateBrowserContext(ctx context.Context) (string, error) {
	var r struct {
		BrowserContextID string `json:"browserContextId"`
	}
	err := s.Call(ctx, "Target.createBrowserContext", nil, &r)
	return r.BrowserContextID, err
}

// GetBrowserContexts lists the contexts made by CreateBrowserContext.
func (s *Session) GetBrowserContexts(ctx context.Context) ([]string, error) {
	var r struct {
		BrowserContextIDs []string `json:"browserContextIds"`
	}
	err := s.Call(ctx, "Target.getBrowserContexts", nil, &r)
	return r.BrowserContextIDs, err
}

// DisposeBrowserContext closes a context's pages and forgets its cookies.
func (s *Session) DisposeBrowserContext(ctx context.Context, id string) error {
	return s.Call(ctx, "Target.disposeBrowserContext", params{"browserContextId": id}, nil)
}

// PageEnable turns on the Page events.
func (s *Session) PageEnable(ctx context.Context) error {
	return s.Call(ctx, "Page.enable", nil, nil)
}

// Navigate opens url. It fails when Chrome could not load it.
func (s *Session) Navigate(ctx context.Context, url string) error {
	var r struct {
		ErrorText string `json:"errorText"`
	}
	if err := s.Call(ctx, "Page.navigate", params{"url": url}, &r); err != nil {
		return err
	}
	if r.ErrorText != "" {
		return fmt.Errorf("cdp: navigate: %s", r.ErrorText)
	}
	// The event that says so may come after the answer.
	s.setCrashed(false)
	return nil
}

// ClosePage closes the page as a person would: it may ask, with a dialog, whether
// to leave it. CloseTarget never asks.
func (s *Session) ClosePage(ctx context.Context) error {
	return s.Call(ctx, "Page.close", nil, nil)
}

// Reload loads the page again.
func (s *Session) Reload(ctx context.Context) error {
	return s.Call(ctx, "Page.reload", nil, nil)
}

// Frame is a document in a page. Frames of another site are not in a page's
// tree: they have sessions of their own.
type Frame struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// FrameTree is a frame and those inside it.
type FrameTree struct {
	Frame    Frame       `json:"frame"`
	Children []FrameTree `json:"childFrames"`
}

// GetFrameTree returns the session's frames.
func (s *Session) GetFrameTree(ctx context.Context) (FrameTree, error) {
	var r struct {
		FrameTree FrameTree `json:"frameTree"`
	}
	err := s.Call(ctx, "Page.getFrameTree", nil, &r)
	return r.FrameTree, err
}

// HistoryEntry is a place the page has been.
type HistoryEntry struct {
	ID    int    `json:"id"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

// GetNavigationHistory returns the page's history and the index it is at.
func (s *Session) GetNavigationHistory(ctx context.Context) (int, []HistoryEntry, error) {
	var r struct {
		CurrentIndex int            `json:"currentIndex"`
		Entries      []HistoryEntry `json:"entries"`
	}
	err := s.Call(ctx, "Page.getNavigationHistory", nil, &r)
	return r.CurrentIndex, r.Entries, err
}

// NavigateToHistoryEntry goes back or forward.
func (s *Session) NavigateToHistoryEntry(ctx context.Context, id int) error {
	return s.Call(ctx, "Page.navigateToHistoryEntry", params{"entryId": id}, nil)
}

// Viewport is what the page shows, in CSS px of the page.
type Viewport struct {
	PageX        float64 `json:"pageX"`
	PageY        float64 `json:"pageY"`
	ClientWidth  float64 `json:"clientWidth"`
	ClientHeight float64 `json:"clientHeight"`
}

// GetViewport returns the visible part of the page.
func (s *Session) GetViewport(ctx context.Context) (Viewport, error) {
	var r struct {
		CSSVisualViewport Viewport `json:"cssVisualViewport"`
	}
	err := s.Call(ctx, "Page.getLayoutMetrics", nil, &r)
	return r.CSSVisualViewport, err
}

// Clip is the part of a page to photograph, and by how much to scale it.
type Clip struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
	Scale  float64 `json:"scale"`
}

// CaptureJPEG photographs the page, or the clip of it.
func (s *Session) CaptureJPEG(ctx context.Context, quality int, clip *Clip) ([]byte, error) {
	p := params{"format": "jpeg", "quality": quality}
	if clip != nil {
		p["clip"] = clip
	}
	var r struct {
		Data []byte `json:"data"`
	}
	err := s.Call(ctx, "Page.captureScreenshot", p, &r)
	return r.Data, err
}

// HandleDialog answers the page's dialog; text is for a prompt.
func (s *Session) HandleDialog(ctx context.Context, accept bool, text string) error {
	return s.Call(ctx, "Page.handleJavaScriptDialog", params{"accept": accept, "promptText": text}, nil)
}

// Node is an element of a document. BackendNodeID stays the same while it lives.
type Node struct {
	BackendNodeID   int      `json:"backendNodeId"`
	NodeName        string   `json:"nodeName"`
	NodeValue       string   `json:"nodeValue"`  // of a text
	Attributes      []string `json:"attributes"` // name, value, name, value
	FrameID         string   `json:"frameId"`
	ContentDocument *Node    `json:"contentDocument"`
	Children        []Node   `json:"children"`
	ShadowRoots     []Node   `json:"shadowRoots"`
}

// GetDocument returns the root of the session's document.
func (s *Session) GetDocument(ctx context.Context) (Node, error) {
	var r struct {
		Root Node `json:"root"`
	}
	err := s.Call(ctx, "DOM.getDocument", params{"depth": 0}, &r)
	return r.Root, err
}

// DescribeNode returns an element's name and attributes.
func (s *Session) DescribeNode(ctx context.Context, backendNodeID int) (Node, error) {
	var r struct {
		Node Node `json:"node"`
	}
	err := s.Call(ctx, "DOM.describeNode", params{"backendNodeId": backendNodeID}, &r)
	return r.Node, err
}

// FieldText returns what a text field holds, as its user typed it: Chrome keeps
// that in a shadow tree of its own, masked only when it is drawn.
func (s *Session) FieldText(ctx context.Context, backendNodeID int) (string, error) {
	var r struct {
		Node Node `json:"node"`
	}
	err := s.Call(ctx, "DOM.describeNode", params{"backendNodeId": backendNodeID, "depth": -1, "pierce": true}, &r)
	var b strings.Builder
	var add func(Node)
	add = func(n Node) {
		b.WriteString(n.NodeValue)
		for _, c := range n.Children {
			add(c)
		}
	}
	for _, root := range r.Node.ShadowRoots {
		add(root)
	}
	return b.String(), err
}

// ResolveNode returns an object id for CallFunctionOn, in a JavaScript world of
// ours that the page can neither see nor change: the world of the node's own
// frame. It lasts as long as the document does.
func (s *Session) ResolveNode(ctx context.Context, backendNodeID int) (string, error) {
	tree, err := s.GetFrameTree(ctx)
	if err != nil {
		return "", err
	}
	// Chrome does not say which frame a node is in, and lets no world call an
	// object of another origin's frame, so each frame is asked in turn.
	frames := []FrameTree{tree}
	for i := 0; i < len(frames); i++ {
		frames = append(frames, frames[i].Children...)
	}
	for _, f := range frames {
		var object, frame string
		object, err = s.resolveIn(ctx, f.Frame.ID, backendNodeID)
		if err != nil {
			continue
		}
		if len(frames) == 1 {
			return object, nil
		}
		frame, err = s.frameOf(ctx, object)
		if err == nil && (frame == f.Frame.ID || frame == "") {
			return object, nil
		}
	}
	if err == nil {
		err = fmt.Errorf("cdp: node %d is in no frame of this session", backendNodeID)
	}
	return "", err
}

// resolveIn resolves a node in our world of a frame. Chrome gives the same world
// for the same name until the frame's document goes, so asking every time never
// uses one of an old document.
func (s *Session) resolveIn(ctx context.Context, frameID string, backendNodeID int) (string, error) {
	world, err := s.world(ctx, frameID)
	if err != nil {
		return "", err
	}
	var r struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	err = s.Call(ctx, "DOM.resolveNode", params{"backendNodeId": backendNodeID, "executionContextId": world}, &r)
	return r.Object.ObjectID, err
}

func (s *Session) world(ctx context.Context, frameID string) (int, error) {
	var r struct {
		ExecutionContextID int `json:"executionContextId"`
	}
	err := s.Call(ctx, "Page.createIsolatedWorld", params{"frameId": frameID, "worldName": "w"}, &r)
	return r.ExecutionContextID, err
}

// frameOf returns the frame of the document that an object's node is in, or ""
// if that document is empty.
func (s *Session) frameOf(ctx context.Context, objectID string) (string, error) {
	var root struct {
		Result struct {
			ObjectID string `json:"objectId"`
		} `json:"result"`
	}
	err := s.Call(ctx, "Runtime.callFunctionOn", params{
		"objectId":            objectID,
		"functionDeclaration": "function() { return (this.ownerDocument || this).documentElement }",
	}, &root)
	if err != nil || root.Result.ObjectID == "" {
		return "", err
	}
	var r struct {
		Node Node `json:"node"`
	}
	err = s.Call(ctx, "DOM.describeNode", params{"objectId": root.Result.ObjectID}, &r)
	return r.Node.FrameID, err
}

// FrameOwner returns the element that holds a frame.
func (s *Session) FrameOwner(ctx context.Context, frameID string) (int, error) {
	var r struct {
		BackendNodeID int `json:"backendNodeId"`
	}
	err := s.Call(ctx, "DOM.getFrameOwner", params{"frameId": frameID}, &r)
	return r.BackendNodeID, err
}

// ScrollIntoView scrolls until the element shows.
func (s *Session) ScrollIntoView(ctx context.Context, backendNodeID int) error {
	return s.Call(ctx, "DOM.scrollIntoViewIfNeeded", params{"backendNodeId": backendNodeID}, nil)
}

// GetContentQuads returns where an element is: four corners, as x and y, for
// each of its boxes, in CSS px of the session's viewport.
func (s *Session) GetContentQuads(ctx context.Context, backendNodeID int) ([][]float64, error) {
	var r struct {
		Quads [][]float64 `json:"quads"`
	}
	err := s.Call(ctx, "DOM.getContentQuads", params{"backendNodeId": backendNodeID}, &r)
	return r.Quads, err
}

// Focus gives an element the focus.
func (s *Session) Focus(ctx context.Context, backendNodeID int) error {
	return s.Call(ctx, "DOM.focus", params{"backendNodeId": backendNodeID}, nil)
}

// AXValue is a value in the accessibility tree.
type AXValue struct {
	Value any `json:"value"`
}

// AXProperty is a named value, such as checked or disabled.
type AXProperty struct {
	Name  string  `json:"name"`
	Value AXValue `json:"value"`
}

// AXNode is a node of the accessibility tree. It names only what is used, as a
// page can have very many.
type AXNode struct {
	NodeID        string       `json:"nodeId"`
	ChildIDs      []string     `json:"childIds"`
	Ignored       bool         `json:"ignored"`
	Role          AXValue      `json:"role"`
	Name          AXValue      `json:"name"`
	Value         AXValue      `json:"value"`
	Properties    []AXProperty `json:"properties"`
	BackendNodeID int          `json:"backendDOMNodeId"`
}

// AXTree is the accessibility tree of a frame as Chrome sent it. Nodes unpacks
// it, which takes several times its size, so only what is still wanted should be.
type AXTree json.RawMessage

// GetAXTree returns the accessibility tree of a frame, or of the session's top
// frame if frameID is empty.
func (s *Session) GetAXTree(ctx context.Context, frameID string) (AXTree, error) {
	p := params{}
	if frameID != "" {
		p["frameId"] = frameID
	}
	var raw json.RawMessage
	err := s.Call(ctx, "Accessibility.getFullAXTree", p, &raw)
	return AXTree(raw), err
}

// Nodes returns the tree's nodes, its root first.
func (t AXTree) Nodes() ([]AXNode, error) {
	var r struct {
		Nodes []AXNode `json:"nodes"`
	}
	if err := json.Unmarshal(t, &r); err != nil {
		return nil, fmt.Errorf("cdp: accessibility tree: %w", err)
	}
	return r.Nodes, nil
}

// MouseEvent is as Input.dispatchMouseEvent takes it.
type MouseEvent struct {
	Type       string  `json:"type"` // mousePressed, mouseReleased, mouseMoved, mouseWheel
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	Button     string  `json:"button,omitempty"`
	Buttons    int     `json:"buttons,omitempty"`
	ClickCount int     `json:"clickCount,omitempty"`
	DeltaX     float64 `json:"deltaX"`
	DeltaY     float64 `json:"deltaY"`
}

// DispatchMouseEvent moves, presses or scrolls as a mouse would.
func (s *Session) DispatchMouseEvent(ctx context.Context, e MouseEvent) error {
	return s.Call(ctx, "Input.dispatchMouseEvent", e, nil)
}

// KeyEvent is as Input.dispatchKeyEvent takes it.
type KeyEvent struct {
	Type      string `json:"type"` // keyDown, keyUp, rawKeyDown, char
	Modifiers int    `json:"modifiers,omitempty"`
	Key       string `json:"key,omitempty"`
	Code      string `json:"code,omitempty"`
	Text      string `json:"text,omitempty"`
	KeyCode   int    `json:"windowsVirtualKeyCode,omitempty"`
}

// DispatchKeyEvent presses or releases a key.
func (s *Session) DispatchKeyEvent(ctx context.Context, e KeyEvent) error {
	return s.Call(ctx, "Input.dispatchKeyEvent", e, nil)
}

// InsertText puts text in the focused field.
func (s *Session) InsertText(ctx context.Context, text string) error {
	return s.Call(ctx, "Input.insertText", params{"text": text}, nil)
}

// FetchPattern says which requests to hold.
type FetchPattern struct {
	URLPattern   string `json:"urlPattern,omitempty"`
	ResourceType string `json:"resourceType,omitempty"`
}

// FetchEnable holds matching requests; each comes as a Fetch.requestPaused event
// and waits for ContinueRequest or FailRequest.
func (s *Session) FetchEnable(ctx context.Context, patterns ...FetchPattern) error {
	return s.Call(ctx, "Fetch.enable", params{"patterns": patterns}, nil)
}

// ContinueRequest lets a held request go.
func (s *Session) ContinueRequest(ctx context.Context, requestID string) error {
	return s.Call(ctx, "Fetch.continueRequest", params{"requestId": requestID}, nil)
}

// FailRequest ends a held request with a reason such as Aborted.
func (s *Session) FailRequest(ctx context.Context, requestID, reason string) error {
	return s.Call(ctx, "Fetch.failRequest", params{"requestId": requestID, "errorReason": reason}, nil)
}

// CallFunctionOn runs a function of ours with the object as this, waits for a
// promise, and puts the returned value in result, which may be nil. The
// function must be a fixed one: nothing from outside is ever run. Where it
// throws, the error names only the kind: a message can quote the page.
func (s *Session) CallFunctionOn(ctx context.Context, objectID, function string, result any, args ...any) error {
	return s.callFunction(ctx, params{"objectId": objectID}, function, result, args)
}

// CallFunctionIn is CallFunctionOn with the window of a frame as this, in the
// world that ResolveNode uses.
func (s *Session) CallFunctionIn(ctx context.Context, frameID, function string, result any, args ...any) error {
	world, err := s.world(ctx, frameID)
	if err != nil {
		return err
	}
	return s.callFunction(ctx, params{"executionContextId": world}, function, result, args)
}

// Picked is an element that a function of ours picked, with what it says of it,
// and nodes inside it or, where there are none, around it from the inside out.
type Picked struct {
	BackendNodeID  int
	Says           *bool
	Inside, Around []int
}

// PickIn runs a function of ours as CallFunctionIn does. It returns a list with,
// for each element, a list of it, of true, false or null, and of the lists of nodes
// inside and around it.
func (s *Session) PickIn(ctx context.Context, frameID, function string) ([]Picked, error) {
	world, err := s.world(ctx, frameID)
	if err != nil {
		return nil, err
	}
	type value struct {
		Type  string          `json:"type"`
		Value json.RawMessage `json:"value"`
	}
	var r struct {
		Result struct {
			Deep value `json:"deepSerializedValue"`
		} `json:"result"`
	}
	err = s.Call(ctx, "Runtime.callFunctionOn", params{
		"executionContextId": world, "functionDeclaration": function,
		// This alone tells which elements they are without a call for each.
		"serializationOptions": params{"serialization": "deep", "maxDepth": 4, //nolint:misspell // the browser spells it so
			"additionalParameters": params{"maxNodeDepth": 0, "includeShadowTree": "none"}},
	}, &r)
	if err != nil || r.Result.Deep.Type != "array" {
		return nil, err
	}
	list := func(v value) (values []value) {
		_ = json.Unmarshal(v.Value, &values)
		return values
	}
	node := func(v value) int {
		var n struct {
			BackendNodeID int `json:"backendNodeId"`
		}
		_ = json.Unmarshal(v.Value, &n)
		return n.BackendNodeID
	}
	var picked []Picked
	for _, one := range list(r.Result.Deep) {
		parts := list(one)
		if len(parts) != 4 || node(parts[0]) == 0 {
			continue
		}
		p := Picked{BackendNodeID: node(parts[0])}
		if parts[1].Type == "boolean" {
			_ = json.Unmarshal(parts[1].Value, &p.Says)
		}
		for _, n := range list(parts[2]) {
			p.Inside = append(p.Inside, node(n))
		}
		for _, n := range list(parts[3]) {
			p.Around = append(p.Around, node(n))
		}
		picked = append(picked, p)
	}
	return picked, nil
}

func (s *Session) callFunction(ctx context.Context, p params, function string, result any, args []any) error {
	list := make([]params, len(args))
	for i, a := range args {
		list[i] = params{"value": a}
	}
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Exception struct {
				ClassName string `json:"className"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	p["functionDeclaration"], p["arguments"] = function, list
	p["returnByValue"], p["awaitPromise"] = true, true
	if err := s.Call(ctx, "Runtime.callFunctionOn", p, &r); err != nil {
		return err
	}
	if e := r.ExceptionDetails; e != nil {
		return fmt.Errorf("cdp: function failed: %s", e.Exception.ClassName)
	}
	if result == nil || r.Result.Value == nil {
		return nil
	}
	if err := json.Unmarshal(r.Result.Value, result); err != nil {
		return fmt.Errorf("cdp: function result: %w", err)
	}
	return nil
}
