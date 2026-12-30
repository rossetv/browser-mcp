package site

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"browser-mcp/internal/access"
	"browser-mcp/internal/devaccess"
	"browser-mcp/internal/handclient"
	"browser-mcp/internal/wheel"
	"browser-mcp/internal/wire"
)

const (
	team  = "example.cloudflareaccess.com"
	owner = "sam@example.com"
	front = "https://harbourstays.example/sign-in"
)

var (
	audiences = map[access.Part]string{access.Site: strings.Repeat("0", 64), access.MCP: strings.Repeat("1", 64)}
	pretend   *devaccess.Access
	direct    = &http.Client{}
)

type teamOrReal struct{ real http.RoundTripper }

func (t teamOrReal) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == team {
		return pretend.RoundTrip(r)
	}
	return t.real.RoundTrip(r)
}

func TestMain(m *testing.M) {
	var err error
	if pretend, err = devaccess.New(team, audiences); err != nil {
		panic(err)
	}
	direct.Transport = http.DefaultTransport
	http.DefaultTransport = teamOrReal{real: http.DefaultTransport}
	os.Exit(m.Run())
}

// clock is the time the test sets.
type clock struct {
	mu    sync.Mutex
	now   time.Time
	waits []*waiting
}

type waiting struct {
	at     time.Time
	period time.Duration
	c      chan time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) wait(d, period time.Duration) (<-chan time.Time, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := &waiting{at: c.now.Add(d), period: period, c: make(chan time.Time, 1)}
	c.waits = append(c.waits, w)
	return w.c, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.waits = slices.DeleteFunc(c.waits, func(o *waiting) bool { return o == w })
	}
}

// jump moves the time on without waking anything.
func (c *clock) jump(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, w := range c.waits {
		if w.at.IsZero() || w.at.After(c.now) {
			continue
		}
		select {
		case w.c <- c.now:
		default:
		}
		if w.period > 0 {
			w.at = c.now.Add(w.period)
		} else {
			w.at = time.Time{}
		}
	}
}

// fakeHand is hand and its screen.
type fakeHand struct {
	mu      sync.Mutex
	state   wire.State
	changed chan struct{}
	calls   []string
	input   []string // what reached the screen: keys, the pointer, its size
	held    map[string]chan struct{}
	broken  map[string]bool
	arrived chan string
}

func newFakeHand() *fakeHand {
	return &fakeHand{
		state:   wire.State{Chrome: wire.ChromeUp, Version: "1", Newest: "1", Page: &wire.Page{URL: front, Loaded: true}, Bars: 87},
		changed: make(chan struct{}), held: map[string]chan struct{}{}, broken: map[string]bool{},
		arrived: make(chan string, 16),
	}
}

func (f *fakeHand) set(change func(*wire.State)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.state)
	close(f.changed)
	f.changed = make(chan struct{})
}

// hold makes the next calls of path wait until release is called.
func (f *fakeHand) hold(path string) (release func()) {
	c := make(chan struct{})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held[path] = c
	return func() { f.release(path) }
}

func (f *fakeHand) release(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.held[path]; c != nil {
		delete(f.held, path)
		close(c)
	}
}

func (f *fakeHand) releaseAll() {
	f.release("/claude")
	f.release("/state")
}

func (f *fakeHand) fail(path string, broken bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.broken[path] = broken
}

func (f *fakeHand) note(to *[]string, s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	*to = append(*to, s)
}

func (f *fakeHand) seen(list *[]string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(*list)
}

func (f *fakeHand) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	f.mu.Lock()
	held, broken := f.held[path], f.broken[path]
	f.mu.Unlock()
	if held != nil {
		f.arrived <- path
		<-held
	}
	switch path {
	case "/state":
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.state)
	case "/events":
		f.events(w, r)
	case "/rfb":
		f.note(&f.calls, "/rfb")
		if broken {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		f.screen(w, r)
	default:
		body, _ := io.ReadAll(r.Body)
		f.note(&f.calls, strings.TrimSpace(path+" "+string(body)))
		if broken {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakeHand) events(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = ws.CloseNow() }()
	ctx := ws.CloseRead(r.Context())
	for {
		f.mu.Lock()
		b, _ := json.Marshal(f.state)
		changed := f.changed
		f.mu.Unlock()
		if ws.Write(ctx, websocket.MessageText, b) != nil {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

// screen speaks as much of RFB as the gate's two connections ask for.
func (f *fakeHand) screen(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = ws.CloseNow() }()
	conn := websocket.NetConn(r.Context(), ws, websocket.MessageBinary)
	read := func(n int) []byte {
		b := make([]byte, n)
		if _, err2 := io.ReadFull(conn, b); err2 != nil && err == nil {
			err = err2
		}
		return b
	}
	write := func(b []byte) {
		if _, err2 := conn.Write(b); err2 != nil && err == nil {
			err = err2
		}
	}
	write([]byte("RFB 003.008\n"))
	read(12)
	write([]byte{1, 1})
	read(1)
	write(make([]byte, 4))
	read(1)
	init := make([]byte, 24)
	binary.BigEndian.PutUint16(init, 1000)
	binary.BigEndian.PutUint16(init[2:], 1800)
	write(init)
	for err == nil {
		switch t := read(1)[0]; {
		case err != nil:
		case t == 2:
			read(4 * int(binary.BigEndian.Uint16(read(3)[1:])))
		case t == 4:
			b := read(7)
			if b[0] == 1 {
				f.note(&f.input, fmt.Sprintf("key %x", binary.BigEndian.Uint32(b[3:])))
			}
		case t == 5:
			b := read(5)
			f.note(&f.input, fmt.Sprintf("pointer %d %d,%d", b[0], binary.BigEndian.Uint16(b[1:]), binary.BigEndian.Uint16(b[3:])))
		case t == 251:
			b := read(7)
			read(16)
			f.note(&f.input, fmt.Sprintf("size %dx%d", binary.BigEndian.Uint16(b[1:]), binary.BigEndian.Uint16(b[3:])))
		default:
			return
		}
	}
}

type fakeDrive struct{}

func (fakeDrive) Page(context.Context) (string, string, error) { return "", "", nil }
func (fakeDrive) DismissDialog(context.Context) error          { return nil }
func (fakeDrive) CloseClean(context.Context) error             { return nil }
func (fakeDrive) Rest(context.Context)                         {}
func (fakeDrive) Holds(context.Context) bool                   { return false }
func (fakeDrive) Attach(context.Context, string) error         { return nil }

type stack struct {
	t     *testing.T
	url   string
	site  *Site
	wheel *wheel.Wheel
	hand  *fakeHand
	clock *clock

	mu     sync.Mutex
	where  wire.Page
	clean  bool
	opened string // the tab in which Claude opened an address
}

func (s *stack) setWhere(url string, clean bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.where, s.clean = wire.Page{URL: url, Loaded: true}, clean
}

func (s *stack) Front() (wire.Page, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.where, s.clean
}

func (s *stack) Opened(target string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return target == s.opened
}

func newStack(t *testing.T) *stack {
	t.Helper()
	s := &stack{t: t, hand: newFakeHand(), clock: &clock{now: time.Now()}}
	handServer := httptest.NewServer(s.hand)
	t.Cleanup(handServer.Close)
	client := handclient.New(handServer.URL)
	s.wheel = wheel.New(filepath.Join(t.TempDir(), "state.json"), client, fakeDrive{}, s.clock.Now)

	server := httptest.NewUnstartedServer(nil)
	s.url = "http://" + server.Listener.Addr().String()
	site, err := New(Options{
		URL: s.url, Access: access.New(team, audiences, owner), Wheel: s.wheel, Hand: client,
		Drive: s, Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	site.now = s.clock.Now
	site.timer = func(d time.Duration) (<-chan time.Time, func()) { return s.clock.wait(d, 0) }
	site.every = func(d time.Duration) (<-chan time.Time, func()) { return s.clock.wait(d, d) }
	s.site = site
	server.Config.Handler = site
	server.Start()
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { defer close(ran); site.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-ran
		server.CloseClientConnections()
		server.Close()
	})
	// A test that failed with a call still held must not hang the closing.
	t.Cleanup(s.hand.releaseAll)
	s.eventually("the browser's state", func() bool {
		site.mu.Lock()
		defer site.mu.Unlock()
		return site.browser.Chrome == wire.ChromeUp
	})
	return s
}

func (s *stack) eventually(what string, ok func() bool) {
	s.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatal("waited in vain for " + what)
		}
	}
}

// arrives returns once a call that is held has reached hand.
func (s *stack) arrives() {
	s.t.Helper()
	select {
	case <-s.hand.arrived:
	case <-time.After(5 * time.Second):
		s.t.Fatal("no call reached hand")
	}
}

func proof(t *testing.T, email string, part access.Part) string {
	t.Helper()
	p, err := pretend.Proof(email, part)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (s *stack) header() http.Header {
	return http.Header{access.Header: {proof(s.t, owner, access.Site)}, "Origin": {s.url}}
}

// page is the person's page, or somebody else's, over its real socket.
type page struct {
	s     *stack
	ws    *websocket.Conn
	got   chan map[string]any
	pings chan struct{}
}

func (s *stack) socket(path string, o *websocket.DialOptions) *websocket.Conn {
	s.t.Helper()
	o.HTTPClient = direct
	ws, res, err := websocket.Dial(context.Background(), s.url+path, o)
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = ws.CloseNow() })
	return ws
}

func (s *stack) open(id, ask string) *page {
	s.t.Helper()
	p := s.dial()
	p.send(wire.PageMessage{T: wire.Hello, Page: id, Ask: ask, W: 390, H: 700})
	return p
}

func (s *stack) openSized(id string, w, h int) *page {
	s.t.Helper()
	p := s.dial()
	p.send(wire.PageMessage{T: wire.Hello, Page: id, W: w, H: h})
	return p
}

// dial opens the page's socket, with no hello yet.
func (s *stack) dial() *page {
	s.t.Helper()
	p := &page{s: s, got: make(chan map[string]any, 100), pings: make(chan struct{}, 10)}
	p.ws = s.socket("/ws", &websocket.DialOptions{HTTPHeader: s.header(), OnPingReceived: func(context.Context, []byte) bool {
		p.pings <- struct{}{}
		return true
	}})
	go func() {
		defer close(p.got)
		for {
			_, b, err := p.ws.Read(context.Background())
			if err != nil {
				return
			}
			var m map[string]any
			if json.Unmarshal(b, &m) != nil {
				return
			}
			p.got <- m
		}
	}()
	return p
}

func (p *page) sendRaw(m string) {
	p.s.t.Helper()
	if err := p.ws.Write(context.Background(), websocket.MessageText, []byte(m)); err != nil {
		p.s.t.Fatal(err)
	}
}

func (p *page) send(m wire.PageMessage) {
	p.s.t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		p.s.t.Fatal(err)
	}
	if err := p.ws.Write(context.Background(), websocket.MessageText, b); err != nil {
		p.s.t.Fatal(err)
	}
}

// handled returns once the gate has read all that was sent.
func (p *page) handled() {
	p.s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.ws.Ping(ctx); err != nil {
		p.s.t.Fatal(err)
	}
}

// until reads to the first message that ok passes.
func (p *page) until(what string, ok func(map[string]any) bool) map[string]any {
	p.s.t.Helper()
	limit := time.After(5 * time.Second)
	for {
		select {
		case m, open := <-p.got:
			if !open {
				p.s.t.Fatal("the socket ended while waiting for " + what)
			}
			if ok(m) {
				return m
			}
		case <-limit:
			p.s.t.Fatal("waited in vain for " + what)
		}
	}
}

func (p *page) closed() {
	p.s.t.Helper()
	limit := time.After(5 * time.Second)
	for {
		select {
		case _, open := <-p.got:
			if !open {
				return
			}
		case <-limit:
			p.s.t.Fatal("the socket lives on")
		}
	}
}

func mine(m map[string]any) bool    { return m["mine"] == true }
func notMine(m map[string]any) bool { return m["mine"] == false }
func first(map[string]any) bool     { return true }

// controlling opens a page and takes control on it.
func (s *stack) controlling(id string) *page {
	s.t.Helper()
	p := s.open(id, "")
	p.until("the first state", first)
	p.send(wire.PageMessage{T: wire.Take})
	p.until("control", mine)
	return p
}

func (s *stack) inputAfterSize() []string {
	return slices.DeleteFunc(s.hand.seen(&s.hand.input), func(l string) bool { return strings.HasPrefix(l, "size") })
}
