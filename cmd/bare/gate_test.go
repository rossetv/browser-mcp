package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"browser-mcp/internal/wire"
)

const testSecret = "the-link-of-a-test-the-link-of-a-test"

// fakeHand notes each change to the relay. Its screen is not there.
type fakeHand struct {
	url string

	mu      sync.Mutex
	claude  []bool
	refuses bool // POST /claude fails
}

func (f *fakeHand) calls() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.claude)
}

// start serves a gate over TLS in front of a fake hand.
func start(t *testing.T) (*gate, *fakeHand, *httptest.Server) {
	f := &fakeHand{}
	hand := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/claude":
			var req wire.ClaudeRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.refuses {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			f.claude = append(f.claude, req.In)
			w.WriteHeader(http.StatusNoContent)
		case "/state":
			_, _ = w.Write([]byte(`{"chrome":"up"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(hand.Close)
	f.url = hand.URL

	server := httptest.NewUnstartedServer(nil)
	g := newGate(f.url, server.Listener.Addr().String(), testSecret, func(string) {})
	server.Config.Handler = g.handler()
	server.StartTLS()
	t.Cleanup(server.Close)
	return g, f, server
}

// phoneClient is a browser of its own, with its own cookies.
func phoneClient(server *httptest.Server) *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Transport: server.Client().Transport, Jar: jar}
}

func status(t *testing.T, c *http.Client, url string) int {
	t.Helper()
	res, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func TestOnlyTheFirstPhoneWithTheLinkGetsAnything(t *testing.T) {
	t.Parallel()
	_, _, server := start(t)
	paths := []string{"/", "/static/app.js", "/ws", "/rfb", "/k/", "/k/0123", "/anything"}
	stranger := phoneClient(server)
	for _, p := range paths {
		if got := status(t, stranger, server.URL+p); got != http.StatusNotFound {
			t.Errorf("a stranger got %d for %s", got, p)
		}
	}

	owner := phoneClient(server)
	if got := status(t, owner, server.URL+"/k/"+testSecret); got != http.StatusOK {
		t.Fatalf("the link gave %d", got)
	}
	if got := status(t, owner, server.URL+"/static/app.js"); got != http.StatusOK {
		t.Errorf("the page's script gave %d", got)
	}
	// The same link again, from the same phone and from another.
	if got := status(t, owner, server.URL+"/k/"+testSecret); got != http.StatusOK {
		t.Errorf("a reload of the link gave the owner %d", got)
	}
	for _, p := range append(paths, "/k/"+testSecret) {
		if got := status(t, stranger, server.URL+p); got != http.StatusNotFound {
			t.Errorf("after the link was used, a stranger got %d for %s", got, p)
		}
	}
}

func TestSocketsNeedThePagesOwnOrigin(t *testing.T) {
	t.Parallel()
	_, f, server := start(t)
	owner := phoneClient(server)
	status(t, owner, server.URL+"/k/"+testSecret)
	for _, origin := range []string{"", "https://evil.example", "http://" + server.Listener.Addr().String()} {
		for _, path := range []string{"/ws", "/rfb"} {
			header := http.Header{}
			if origin != "" {
				header.Set("Origin", origin)
			}
			ws, _, err := websocket.Dial(t.Context(), server.URL+path, &websocket.DialOptions{HTTPClient: owner, HTTPHeader: header}) //nolint:bodyclose
			if err == nil {
				_ = ws.CloseNow()
				t.Errorf("%s opened with the origin %q", path, origin)
			}
		}
	}
	if calls := f.calls(); len(calls) != 0 {
		t.Errorf("a refused socket reached hand: %v", calls)
	}
}

type page struct {
	t  *testing.T
	ws *websocket.Conn
}

// hello opens a page's socket and says hello.
func hello(t *testing.T, c *http.Client, server *httptest.Server, id string) *page {
	t.Helper()
	ws, _, err := websocket.Dial(t.Context(), server.URL+"/ws", &websocket.DialOptions{ //nolint:bodyclose
		HTTPClient: c, HTTPHeader: http.Header{"Origin": {server.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	p := &page{t, ws}
	p.send(wire.PageMessage{T: wire.Hello, Page: id, W: 390, H: 655})
	return p
}

func (p *page) send(m wire.PageMessage) {
	p.t.Helper()
	b, _ := json.Marshal(m)
	if err := p.ws.Write(p.t.Context(), websocket.MessageText, b); err != nil {
		p.t.Fatal(err)
	}
}

// until reads messages until one satisfies ok.
func (p *page) until(what string, ok func(wire.PageState) bool) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 5*time.Second)
	defer cancel()
	for {
		_, b, err := p.ws.Read(ctx)
		if err != nil {
			p.t.Fatalf("waiting for %s: %v", what, err)
		}
		var s wire.PageState
		if json.Unmarshal(b, &s) == nil && ok(s) {
			return
		}
	}
}

func TestAPageHasControlOnlyOnceClaudeIsCutOff(t *testing.T) {
	t.Parallel()
	_, f, server := start(t)
	owner := phoneClient(server)
	status(t, owner, server.URL+"/k/"+testSecret)

	p := hello(t, owner, server, "a")
	p.until("control", func(s wire.PageState) bool { return s.Mine })
	if calls := f.calls(); len(calls) != 1 || calls[0] {
		t.Errorf("the relay was set %v before the page had control", calls)
	}

	f.mu.Lock()
	f.refuses = true
	f.mu.Unlock()
	q := hello(t, owner, server, "b")
	q.until("a state", func(s wire.PageState) bool {
		if s.Mine {
			t.Error("a page got control though Claude could not be cut off")
		}
		return s.T == wire.StateType
	})
}

func TestOnlyThePageInControlHandsBack(t *testing.T) {
	t.Parallel()
	_, f, server := start(t)
	owner := phoneClient(server)
	status(t, owner, server.URL+"/k/"+testSecret)

	old := hello(t, owner, server, "a")
	old.until("control", func(s wire.PageState) bool { return s.Mine })
	current := hello(t, owner, server, "b")
	current.until("control", func(s wire.PageState) bool { return s.Mine })
	old.until("the loss of control", func(s wire.PageState) bool { return !s.Mine })

	old.send(wire.PageMessage{T: wire.Give})
	// Its messages are handled in turn, so the next one tells that the hand-back was.
	old.send(wire.PageMessage{T: wire.Close})
	current.send(wire.PageMessage{T: wire.Give})
	current.until("the hand-back", func(s wire.PageState) bool { return s.Holder == wire.HolderClaude })
	// Two cuts for the two pages; the one hand-back lets Claude in and cuts it again.
	want := []string{"false", "false", "true", "false"}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var got []string
		for _, in := range f.calls() {
			got = append(got, strconv.FormatBool(in))
		}
		if strings.Join(got, ",") == strings.Join(want, ",") {
			return
		}
		if len(got) > len(want) || time.Now().After(deadline) {
			t.Fatalf("the relay was set %v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
