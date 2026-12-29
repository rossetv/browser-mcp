package hand

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// relay is one connection of Claude's to Chrome. h.mu guards it.
type relay struct {
	dead  bool
	conns []net.Conn // the sockets to the gate and to Chrome
}

var errCut = errors.New("claude is out")

// setClaude lets Claude in or puts it out. When it returns with in false, both
// sockets of the relay are closed: Close waits for reads and writes under way.
func (h *hand) setClaude(in bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.in = in
	if !in {
		h.cutLocked()
	}
}

func (h *hand) cutLocked() {
	if h.relay == nil {
		return
	}
	h.relay.dead = true
	for _, c := range h.relay.conns {
		abort(c)
	}
	h.relay = nil
}

// abort closes c and drops what is still waiting to be sent on it.
func abort(c net.Conn) {
	if l, ok := c.(interface{ SetLinger(int) error }); ok {
		_ = l.SetLinger(0)
	}
	_ = c.Close()
}

// adopt puts c under the cut. It closes c when the relay is already cut.
func (h *hand) adopt(r *relay, c net.Conn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.dead {
		abort(c)
		return false
	}
	r.conns = append(r.conns, c)
	return true
}

func (h *hand) getCDP(w http.ResponseWriter, req *http.Request) {
	h.mu.Lock()
	if !h.in || h.relay != nil {
		h.mu.Unlock()
		http.Error(w, "refused", http.StatusConflict)
		return
	}
	r := &relay{}
	h.relay = r
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.relay == r {
			h.cutLocked()
		}
	}()

	chrome, err := h.dialChrome(req.Context(), r)
	if err != nil {
		http.Error(w, "chrome is not there", http.StatusServiceUnavailable)
		return
	}
	defer func() { _ = chrome.CloseNow() }()

	h.mu.Lock()
	if r.dead {
		h.mu.Unlock()
		http.Error(w, "refused", http.StatusConflict)
		return
	}
	r.conns = append(r.conns, req.Context().Value(connKey{}).(net.Conn))
	h.mu.Unlock()

	gate, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer func() { _ = gate.CloseNow() }()
	gate.SetReadLimit(-1)

	done := make(chan struct{}, 2)
	go func() { pump(req.Context(), chrome, gate); done <- struct{}{} }()
	go func() { pump(req.Context(), gate, chrome); done <- struct{}{} }()
	<-done
}

func pump(ctx context.Context, to, from *websocket.Conn) {
	for {
		kind, in, err := from.Reader(ctx)
		if err != nil {
			return
		}
		out, err := to.Writer(ctx, kind)
		if err != nil {
			return
		}
		if _, err := io.Copy(out, in); err != nil {
			return
		}
		if err := out.Close(); err != nil {
			return
		}
	}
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
