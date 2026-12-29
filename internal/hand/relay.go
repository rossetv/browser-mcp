package hand

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// relay is one connection of Claude's to Chrome. h.mu guards it.
type relay struct {
	closed       bool     // nothing more from the client is passed on
	gate, chrome net.Conn // the sockets to the gate and to Chrome
	// pending counts, by id, the commands Chrome was sent and has not answered;
	// each may still take effect. idle counts those that cannot, so that an
	// answer to one is not taken for an answer to another with its id.
	pending, idle map[string]int
	over          chan struct{} // closed once no more answers can come
}

// idleMethods read, or set up what ends with their session, their document or
// letRun, so one that runs late changes nothing. Chrome often never answers them
// when a frame goes. It does run a script or an input after reporting its frame
// gone, so those are waited for.
var idleMethods = map[string]bool{
	"Accessibility.getFullAXTree":     true,
	"Accessibility.getPartialAXTree":  true,
	"DOM.describeNode":                true,
	"DOM.getContentQuads":             true,
	"DOM.getDocument":                 true,
	"DOM.getFrameOwner":               true,
	"DOM.getNodeForLocation":          true,
	"DOM.resolveNode":                 true,
	"Fetch.enable":                    true,
	"Page.enable":                     true,
	"Page.getFrameTree":               true,
	"Page.getLayoutMetrics":           true,
	"Page.getNavigationHistory":       true,
	"Page.createIsolatedWorld":        true, // an empty world, which runs nothing
	"Runtime.runIfWaitingForDebugger": true,
	"Target.getBrowserContexts":       true,
	"Target.getTargets":               true,
	"Target.setAutoAttach":            true,
}

// The method is read only where our client writes it.
var methodRe = regexp.MustCompile(`^\{"id":\d+,(?:"sessionId":"[^"\\]*",)?"method":"([^"\\]*)"`)

var errCut = errors.New("claude is out")

// setClaude lets Claude in or puts it out. When it returns with in false,
// nothing Claude sent can still take effect.
func (h *hand) setClaude(in bool) {
	// A second call must not answer before the cut under way is done.
	h.turn.Lock()
	defer h.turn.Unlock()
	if !in {
		h.cut()
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.in = true
}

// cut shuts the client off at once and waits for Chrome to answer what it was
// sent. Chrome also carries out commands it has read after their socket is
// closed, so one with a command left unanswered has to be ended.
func (h *hand) cut() {
	waiting := h.shut()

	ctx, cancel := context.WithTimeout(context.Background(), h.cutWait)
	defer cancel()
	for _, r := range waiting {
		select {
		case <-r.over:
		case <-ctx.Done():
		}
	}

	h.mu.Lock()
	// Those still listed have a command unanswered.
	missing := len(h.relays) > 0
	for r := range h.relays {
		h.finishLocked(r)
	}
	h.mu.Unlock()
	if missing {
		h.Log.Warn("Chrome left commands unanswered and is restarted")
	} else if err := h.letRun(); err != nil {
		h.Log.Warn("Chrome could not be told to run its pages and is restarted", "error", err)
	} else {
		return
	}
	ended := make(chan struct{})
	h.restart <- ended
	<-ended
	h.chromeGone()
}

// letRun has Chrome run every page it may still hold for a relay that is gone:
// a pop-up whose setup was cut short stays blank, and freezes its opener.
func (h *hand) letRun() error {
	h.mu.Lock()
	mayHold := h.mayHold
	h.mu.Unlock()
	if !mayHold {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), h.cutWait)
	defer cancel()
	c, err := h.dialChrome(ctx, &relay{})
	if err != nil {
		return err
	}
	defer func() { _ = c.CloseNow() }()

	type params map[string]any
	id := 0
	send := func(session, method string, p params) error {
		id++
		return wsjson.Write(ctx, c, struct {
			ID        int    `json:"id"`
			SessionID string `json:"sessionId,omitempty"`
			Method    string `json:"method"`
			Params    params `json:"params,omitempty"`
		}{id, session, method, p})
	}
	type answer struct {
		ID     int
		Error  *struct{ Message string }
		Result struct {
			SessionID   string
			TargetInfos []struct{ TargetID, Type string }
		}
	}
	call := func(method string, p params) (a answer, err error) {
		if err := send("", method, p); err != nil {
			return a, err
		}
		for a.ID != id {
			a = answer{}
			if err := wsjson.Read(ctx, c, &a); err != nil {
				return a, err
			}
		}
		return a, nil
	}

	list, err := call("Target.getTargets", nil)
	if err != nil {
		return err
	}
	if list.Error != nil {
		return errors.New(list.Error.Message)
	}
	for _, t := range list.Result.TargetInfos {
		if t.Type != "page" && t.Type != "iframe" {
			continue
		}
		attached, err := call("Target.attachToTarget", params{"targetId": t.TargetID, "flatten": true})
		if err != nil {
			return err
		}
		session := attached.Result.SessionID
		if session == "" {
			continue // it has gone since
		}
		// Not waited for: a held page always takes it, while one that is busy,
		// shows a dialog or has crashed never answers. Chrome itself answers the
		// detach, once it has passed this on.
		if err := send(session, "Runtime.runIfWaitingForDebugger", nil); err != nil {
			return err
		}
		if _, err := call("Target.detachFromTarget", params{"sessionId": session}); err != nil {
			return err
		}
	}
	h.mu.Lock()
	h.mayHold = false
	h.mu.Unlock()
	return nil
}

// shut puts Claude out and gives the relays that still have an answer to come.
func (h *hand) shut() []*relay {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.in = false
	for r := range h.relays {
		h.stopLocked(r)
	}
	return slices.Collect(maps.Keys(h.relays))
}

// chromeGone drops every relay: what Chrome had not done, it never will.
func (h *hand) chromeGone() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.mayHold = false
	for r := range h.relays {
		clear(r.pending)
		h.finishLocked(r)
	}
}

// stopLocked ends the client's part: its socket is closed and nothing more of
// its is passed on. Chrome's stays open while an answer is still to come.
func (h *hand) stopLocked(r *relay) {
	r.closed = true
	abort(r.gate)
	if h.relay == r {
		h.relay = nil
	}
	if len(r.pending) == 0 {
		h.finishLocked(r)
	}
}

// finishLocked closes both sockets. A relay with a command unanswered stays
// listed, for the next cut to find.
func (h *hand) finishLocked(r *relay) {
	r.closed = true
	abort(r.gate)
	abort(r.chrome)
	if h.relay == r {
		h.relay = nil
	}
	if len(r.pending) == 0 {
		delete(h.relays, r)
	}
	select {
	case <-r.over:
	default:
		close(r.over)
	}
}

func (h *hand) stop(r *relay) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopLocked(r)
}

// passOn counts a command that is about to be complete, and refuses it once the
// client is shut off.
func (h *hand) passOn(r *relay, head []byte, id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.closed {
		return false
	}
	if m := methodRe.FindSubmatch(head); m != nil && idleMethods[string(m[1])] {
		r.idle[id]++
	} else {
		r.pending[id]++
	}
	return true
}

func (h *hand) answered(r *relay, id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	// An answer is taken for an idle command first: the other is then waited
	// for until both have one.
	left := r.pending
	if r.idle[id] > 0 {
		left = r.idle
	}
	if left[id]--; left[id] <= 0 {
		delete(left, id)
	}
	if r.closed && len(r.pending) == 0 {
		h.finishLocked(r)
	}
}

// abort closes c, if there is one. It does not reset it: a reset is sent once,
// and an end that misses it waits forever, while a close is sent until it is heard.
func abort(c net.Conn) {
	if c != nil {
		_ = c.Close()
	}
}

// adopt puts Chrome's socket under the cut. It closes it when the client is
// already shut off.
func (h *hand) adopt(r *relay, c net.Conn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.closed {
		abort(c)
		return false
	}
	r.chrome = c
	return true
}

func (h *hand) getCDP(w http.ResponseWriter, req *http.Request) {
	h.mu.Lock()
	if !h.in || h.relay != nil {
		h.mu.Unlock()
		http.Error(w, "refused", http.StatusConflict)
		return
	}
	r := &relay{pending: map[string]int{}, idle: map[string]int{}, over: make(chan struct{})}
	h.relay = r
	h.relays[r] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.finishLocked(r)
	}()

	chrome, err := h.dialChrome(req.Context(), r)
	if err != nil {
		http.Error(w, "chrome is not there", http.StatusServiceUnavailable)
		return
	}
	defer func() { _ = chrome.CloseNow() }()

	h.mu.Lock()
	if r.closed {
		h.mu.Unlock()
		http.Error(w, "refused", http.StatusConflict)
		return
	}
	r.gate = req.Context().Value(connKey{}).(net.Conn)
	h.mayHold = true
	h.mu.Unlock()

	gate, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer func() { _ = gate.CloseNow() }()
	gate.SetReadLimit(-1)

	// Chrome is read on after the client has gone, until it has answered all.
	ctx := context.WithoutCancel(req.Context())
	go func() {
		h.toChrome(ctx, r, chrome, gate)
		h.stop(r)
	}()
	h.toGate(ctx, r, gate, chrome)
}

// toChrome passes the client's commands on.
func (h *hand) toChrome(ctx context.Context, r *relay, chrome, gate *websocket.Conn) {
	for {
		kind, in, err := gate.Reader(ctx)
		if err != nil {
			return
		}
		head, id, err := peekID(in)
		// A command whose id is not found could not be waited for.
		if err != nil || id == "" {
			return
		}
		out, err := chrome.Writer(ctx, kind)
		if err != nil {
			return
		}
		if _, err := out.Write(head); err != nil {
			return
		}
		if _, err := io.Copy(out, in); err != nil {
			return
		}
		// Chrome runs a message only once its end is there, which Close sends.
		if !h.passOn(r, head, id) {
			return
		}
		if err := out.Close(); err != nil {
			return
		}
	}
}

// toGate reads all Chrome says, counting the answers, and passes it on for as
// long as the client takes it.
func (h *hand) toGate(ctx context.Context, r *relay, gate, chrome *websocket.Conn) {
	open := true
	for {
		kind, in, err := chrome.Reader(ctx)
		if err != nil {
			return
		}
		head, id, err := peekID(in)
		if err != nil {
			return
		}
		if id != "" {
			h.answered(r, id)
		}
		if open && forward(ctx, gate, kind, head, in) != nil {
			open = false
			h.stop(r)
		}
		if _, err := io.Copy(io.Discard, in); err != nil {
			return
		}
	}
}

func forward(ctx context.Context, to *websocket.Conn, kind websocket.MessageType, head []byte, rest io.Reader) error {
	out, err := to.Writer(ctx, kind)
	if err != nil {
		return err
	}
	if _, err := out.Write(head); err != nil {
		return err
	}
	if _, err := io.Copy(out, rest); err != nil {
		return err
	}
	return out.Close()
}

// peekID reads the start of a message. A command and its answer both begin with
// their id, as Chrome and our client write them; id is empty for anything else.
func peekID(in io.Reader) (head []byte, id string, err error) {
	// Far enough to hold a command's method.
	head = make([]byte, 256)
	n, err := io.ReadFull(in, head)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = nil
	}
	head = head[:n]
	if rest, ok := bytes.CutPrefix(head, []byte(`{"id":`)); ok {
		id = string(rest[:len(rest)-len(bytes.TrimLeft(rest, "0123456789"))])
	}
	return head, id, err
}

// dialChrome opens a connection to Chrome's browser endpoint, under r's cut.
func (h *hand) dialChrome(ctx context.Context, r *relay) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	address, err := h.debuggerURL(ctx)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			if !h.adopt(r, c) {
				return nil, errCut
			}
			return c, nil
		},
	}}
	c, _, err := websocket.Dial(ctx, address, &websocket.DialOptions{HTTPClient: client}) //nolint:bodyclose // the library closes it
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(-1)
	return c, nil
}

// debuggerURL asks Chrome for its browser endpoint; it fails while Chrome is not up.
func (h *hand) debuggerURL(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+h.CDPAddr+"/json/version", nil)
	if err != nil {
		return "", err
	}
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	var v struct {
		URL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
		return "", err
	}
	if v.URL == "" {
		return "", errors.New("no browser endpoint")
	}
	return v.URL, nil
}

// getRFB relays the screen's bytes. It is the gate's way, not Claude's.
func (h *hand) getRFB(w http.ResponseWriter, r *http.Request) {
	screen, err := (&net.Dialer{}).DialContext(r.Context(), "unix", h.RFBSocket)
	if err != nil {
		http.Error(w, "the screen is not there", http.StatusServiceUnavailable)
		return
	}
	defer func() { _ = screen.Close() }()
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = c.CloseNow() }()
	c.SetReadLimit(-1)
	gate := websocket.NetConn(r.Context(), c, websocket.MessageBinary)

	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(screen, gate); done <- struct{}{} }()
	go func() { _, _ = io.Copy(gate, screen); done <- struct{}{} }()
	<-done
}
