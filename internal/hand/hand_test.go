package hand

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"browser-mcp/internal/wire"
)

// patience bounds every wait, so that a broken build fails rather than hangs.
const patience = 20 * time.Second

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	t.Cleanup(cancel)
	return ctx
}

// shortDir keeps unix socket paths under the system's limit.
func shortDir(t *testing.T) string {
	dir, err := os.MkdirTemp("", "h")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fakeChrome is the debugging port: it hands each relay's connection to the
// test, and answers hand's own, which come only while Claude is out.
type fakeChrome struct {
	t     *testing.T
	addr  string
	conns chan *websocket.Conn
	hand  *hand

	mu       sync.Mutex
	silent   bool              // hand's own get no answer
	close    func()            // what Browser.close does; nil where none is to come
	targets  map[string]string // the type of each, by id; one named "gone" cannot be attached
	attached map[string]bool   // the targets hand is attached to
	ran      []string          // the targets hand told to run
}

// own plays Chrome to a connection of hand's own. It never answers a command to
// a page, as when the page shows a dialog.
func (f *fakeChrome) own(c *websocket.Conn) {
	for {
		var m struct {
			ID                int
			SessionID, Method string
			Params            struct{ TargetID, SessionID string }
		}
		if wsjson.Read(context.Background(), c, &m) != nil {
			return
		}
		f.mu.Lock()
		if f.silent {
			f.mu.Unlock()
			continue
		}
		result := map[string]any{}
		answer := map[string]any{"id": m.ID, "result": result}
		switch m.Method {
		case "Target.getTargets":
			var infos []map[string]string
			for id, kind := range f.targets {
				infos = append(infos, map[string]string{"targetId": id, "type": kind})
			}
			result["targetInfos"] = infos
		case "Target.attachToTarget":
			if m.Params.TargetID == "gone" {
				answer = map[string]any{"id": m.ID, "error": map[string]any{"message": "No target with given id found"}}
				break
			}
			f.attached[m.Params.TargetID] = true
			result["sessionId"] = m.Params.TargetID
		case "Runtime.runIfWaitingForDebugger":
			if f.attached[m.SessionID] {
				f.ran = append(f.ran, m.SessionID)
			}
			answer = nil
		case "Target.detachFromTarget":
			delete(f.attached, m.Params.SessionID)
		case "Browser.close":
			if f.close != nil {
				f.close()
				break
			}
			fallthrough
		default:
			f.t.Errorf("hand sent %s", m.Method)
		}
		f.mu.Unlock()
		if answer != nil && wsjson.Write(context.Background(), c, answer) != nil {
			return
		}
	}
}

func newFakeChrome(t *testing.T) *fakeChrome {
	f := &fakeChrome{t: t, conns: make(chan *websocket.Conn, 1000), attached: map[string]bool{}}
	done := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /json/version", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"webSocketDebuggerUrl": "ws://" + f.addr + "/devtools"})
	})
	mux.HandleFunc("GET /devtools", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		c.SetReadLimit(-1)
		in := false
		if f.hand != nil {
			f.hand.mu.Lock()
			in = f.hand.in
			f.hand.mu.Unlock()
		}
		if !in {
			f.own(c)
			return
		}
		f.conns <- c
		<-done
	})
	s := httptest.NewServer(mux)
	f.addr = s.Listener.Addr().String()
	t.Cleanup(func() { close(done); s.Close() })
	return f
}

type served struct {
	*hand
	t    *testing.T
	addr string
}

func (f *fakeChrome) serve(o Options) served {
	t := f.t
	o.CDPAddr = f.addr
	dir := shortDir(t)
	o.NativeSocket = filepath.Join(dir, "n")
	o.RFBSocket = filepath.Join(dir, "r")
	o.ChromeDir = dir
	h := newHand(o)
	f.hand = h
	native, err := h.listenNative()
	if err != nil {
		t.Fatal(err)
	}
	go h.acceptExtension(native)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := h.server(context.Background())
	go func() { _ = s.Serve(listener) }()
	t.Cleanup(func() {
		h.chromeGone()
		_ = s.Close()
		_ = native.Close()
	})
	return served{h, t, listener.Addr().String()}
}

// call makes a request as the gate does, and gives the answer's status.
func call(t *testing.T, addr, method, path, body string, change ...func(*http.Request)) int {
	req, err := http.NewRequestWithContext(testContext(t), method, "http://"+addr+path, strings.NewReader(body))
	if err != nil {
		t.Error(err)
		return 0
	}
	req.Host = wire.HandHost
	for _, c := range change {
		c(req)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return 0
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func (s served) claude(in bool) {
	body, _ := json.Marshal(wire.ClaudeRequest{In: in})
	if got := call(s.t, s.addr, "POST", "/claude", string(body)); got != http.StatusNoContent {
		s.t.Errorf("POST /claude = %d", got)
	}
}

func (s served) dial(path string) (*websocket.Conn, int, error) {
	c, res, err := websocket.Dial(testContext(s.t), "ws://"+s.addr+path, &websocket.DialOptions{Host: wire.HandHost}) //nolint:bodyclose // the library closes it
	status := 0
	if res != nil {
		status = res.StatusCode
	}
	if err == nil {
		c.SetReadLimit(-1)
		s.t.Cleanup(func() { _ = c.CloseNow() })
	}
	return c, status, err
}

func TestAFreshStartIsOut(t *testing.T) {
	s := newFakeChrome(t).serve(Options{})
	if _, status, err := s.dial("/cdp"); err == nil || status != http.StatusConflict {
		t.Fatalf("dial = %d, %v; want 409", status, err)
	}
}

func TestCutStopsBytesInFlightBothWays(t *testing.T) {
	chrome := newFakeChrome(t)
	s := chrome.serve(Options{})
	s.claude(true)
	gate, _, err := s.dial("/cdp")
	if err != nil {
		t.Fatal(err)
	}
	browser := <-chrome.conns
	ctx := testContext(t)

	// More than the buffers on the way hold, so both messages are still going.
	big := make([]byte, 32<<20)
	var writers sync.WaitGroup
	writers.Go(func() { _ = browser.Write(ctx, websocket.MessageText, big) })
	command := append([]byte(`{"id":1,`), big...)
	writers.Go(func() { _ = gate.Write(ctx, websocket.MessageText, command) })
	defer writers.Wait()
	begin := func(c *websocket.Conn) io.Reader {
		_, r, err := c.Reader(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(r, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		return r
	}
	toGate, toChrome := begin(gate), begin(browser)

	s.claude(false)

	for name, r := range map[string]io.Reader{"gate": toGate, "chrome": toChrome} {
		n, err := io.Copy(io.Discard, r)
		if err == nil || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Errorf("%s got %d more bytes and %v; want the connection gone", name, n, err)
		}
	}
	if _, status, _ := s.dial("/cdp"); status != http.StatusConflict {
		t.Errorf("dial after the cut = %d, want 409", status)
	}
}

func TestCutAndNewRelayRacing(t *testing.T) {
	chrome := newFakeChrome(t)
	s := chrome.serve(Options{cutWait: 10 * time.Millisecond})
	// Chrome answers the first relay in two, so cuts end both ways, and this
	// stands in for the supervisor when one asks for a restart.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for n := 0; ; {
			select {
			case <-stop:
				return
			case ended := <-s.restart:
				close(ended)
			case c := <-chrome.conns:
				if n++; n%2 == 0 {
					go func() {
						for {
							_, b, err := c.Read(context.Background())
							if err != nil || c.Write(context.Background(), websocket.MessageText, b) != nil {
								return
							}
						}
					}()
				}
			}
		}
	}()
	for range 100 {
		s.claude(true)
		dialled := make(chan *websocket.Conn, 1)
		go func() {
			c, _, err := s.dial("/cdp")
			if err == nil {
				_ = c.Write(context.Background(), websocket.MessageText, []byte(`{"id":1}`))
			}
			dialled <- c
		}()
		s.claude(false)
		if c := <-dialled; c != nil {
			ctx, cancel := context.WithTimeout(context.Background(), patience)
			var err error
			// The answer may have come through before the cut.
			for err == nil {
				_, _, err = c.Read(ctx)
			}
			alive := ctx.Err() != nil
			cancel()
			if alive {
				t.Fatalf("a relay outlived the cut: %v", err)
			}
		}
		if _, status, _ := s.dial("/cdp"); status != http.StatusConflict {
			t.Fatalf("dial while out = %d, want 409", status)
		}
	}
}

func TestRelayPassesBothWaysForOneClient(t *testing.T) {
	chrome := newFakeChrome(t)
	s := chrome.serve(Options{})
	s.claude(true)
	gate, _, err := s.dial("/cdp")
	if err != nil {
		t.Fatal(err)
	}
	browser := <-chrome.conns
	ctx := testContext(t)
	for _, way := range []struct{ from, to *websocket.Conn }{{gate, browser}, {browser, gate}} {
		if err := way.from.Write(ctx, websocket.MessageText, []byte(`{"id":1}`)); err != nil {
			t.Fatal(err)
		}
		if _, b, err := way.to.Read(ctx); err != nil || string(b) != `{"id":1}` {
			t.Fatalf("read %q, %v", b, err)
		}
	}
	if _, status, _ := s.dial("/cdp"); status != http.StatusConflict {
		t.Fatalf("a second client = %d, want 409", status)
	}
}

func TestOriginAndWrongHostAreRefusedOnEveryCall(t *testing.T) {
	s := newFakeChrome(t).serve(Options{})
	for _, c := range []string{"GET /state", "GET /events", "GET /rfb", "GET /cdp",
		"POST /claude", "POST /open", "POST /insert", "POST /close", "POST /restart"} {
		method, path, _ := strings.Cut(c, " ")
		for name, change := range map[string]func(*http.Request){
			"an Origin":    func(r *http.Request) { r.Header.Set("Origin", "http://"+wire.HandHost) },
			"a null one":   func(r *http.Request) { r.Header.Set("Origin", "null") },
			"another Host": func(r *http.Request) { r.Host = "example.com:7000" },
		} {
			if got := call(t, s.addr, method, path, `{"in":true}`, change); got != http.StatusForbidden {
				t.Errorf("%s with %s = %d, want 403", c, name, got)
			}
		}
	}
	if _, status, _ := s.dial("/cdp"); status != http.StatusConflict {
		t.Errorf("a refused call let Claude in: %d", status)
	}
}

type fakeExtension struct {
	t *testing.T
	c net.Conn
}

func connectExtension(t *testing.T, socket string) fakeExtension {
	c, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(patience))
	return fakeExtension{t, c}
}

func (e fakeExtension) send(message string) {
	frame := append(binary.NativeEndian.AppendUint32(nil, uint32(len(message))), message...)
	if _, err := e.c.Write(frame); err != nil {
		e.t.Error(err)
	}
}

func (e fakeExtension) receive() string {
	var n uint32
	if err := binary.Read(e.c, binary.NativeEndian, &n); err != nil {
		e.t.Error(err)
		return ""
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(e.c, b); err != nil {
		e.t.Error(err)
	}
	return string(b)
}

// watch gives the states of /events until one satisfies ok.
func watch(t *testing.T, c *websocket.Conn, ok func(wire.State) bool) wire.State {
	for {
		_, b, err := c.Read(testContext(t))
		if err != nil {
			t.Fatal(err)
		}
		var state wire.State
		if err := json.Unmarshal(b, &state); err != nil {
			t.Fatal(err)
		}
		if ok(state) {
			return state
		}
	}
}

func TestALostExtensionLeavesNoPage(t *testing.T) {
	s := newFakeChrome(t).serve(Options{})
	events, _, err := s.dial("/events")
	if err != nil {
		t.Fatal(err)
	}
	extension := connectExtension(t, s.NativeSocket)
	extension.send(`{"t":"state","page":{"url":"https://example.com/","popup":true,"target":"T1"},"bars":87,"focused":{"kind":"password","code":false,"x":1,"y":2,"w":3,"h":4}}`)
	got := watch(t, events, func(st wire.State) bool { return st.Page != nil })
	if !got.Page.Popup || got.Page.Target != "T1" || got.Bars != 87 || got.Focused == nil || got.Focused.Kind != wire.KindPassword {
		t.Fatalf("state = %+v", got)
	}
	_ = extension.c.Close()
	got = watch(t, events, func(st wire.State) bool { return st.Page == nil })
	if got.Focused != nil {
		t.Fatalf("a field without a page: %+v", got.Focused)
	}
}

func TestOrdersAnswerByWhatTheExtensionDoes(t *testing.T) {
	log := &syncBuffer{}
	s := newFakeChrome(t).serve(Options{Log: slog.New(slog.NewTextHandler(log, nil))})
	if got := call(t, s.addr, "POST", "/close", ""); got != http.StatusServiceUnavailable {
		t.Fatalf("without an extension = %d, want 503", got)
	}
	old := connectExtension(t, s.NativeSocket)
	extension := connectExtension(t, s.NativeSocket)
	// The older connection is closed once the newer one is the one in use.
	if _, err := old.c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("the older connection: %v", err)
	}
	for _, c := range []struct {
		path, body, order, ok string
		status                int
	}{
		{"/open", `{"url":"https://secret.example/a","target":"T1","site":"secret.example"}`,
			`{"t":"open","id":1,"url":"https://secret.example/a","target":"T1","site":"secret.example"}`, "true", 204},
		{"/close", ``, `{"t":"close","id":2}`, "false", 409},
		{"/insert", `{"s":"hunter2é"}`, `{"t":"insert","id":3,"s":"hunter2é"}`, "true", 204},
		{"/back", ``, `{"t":"back","id":4}`, "true", 204},
	} {
		go func() {
			if got := extension.receive(); got != c.order {
				t.Errorf("order = %s, want %s", got, c.order)
			}
			var o wire.ToExtension
			_ = json.Unmarshal([]byte(c.order), &o)
			reply, _ := json.Marshal(map[string]any{"t": "done", "id": o.ID, "ok": c.ok == "true"})
			extension.send(string(reply))
		}()
		if got := call(t, s.addr, "POST", c.path, c.body); got != c.status {
			t.Errorf("%s = %d, want %d", c.path, got, c.status)
		}
	}
	for _, secret := range []string{"secret.example", "hunter2"} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("the log holds %q: %s", secret, log)
		}
	}
}

func TestAnUnansweredOrderIsUnavailable(t *testing.T) {
	s := newFakeChrome(t).serve(Options{orderWait: 50 * time.Millisecond})
	connectExtension(t, s.NativeSocket)
	// Until hand has taken the connection the answer is 503 too.
	if got := call(t, s.addr, "POST", "/close", ""); got != http.StatusServiceUnavailable {
		t.Fatalf("= %d, want 503", got)
	}
}

func TestTheScreenIsRelayedAsBytes(t *testing.T) {
	s := newFakeChrome(t).serve(Options{})
	screen, err := net.Listen("unix", s.RFBSocket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = screen.Close() })
	go func() {
		c, err := screen.Accept()
		if err == nil {
			_, _ = io.Copy(c, c)
			_ = c.Close()
		}
	}()
	gate, _, err := s.dial("/rfb")
	if err != nil {
		t.Fatal(err)
	}
	ctx := testContext(t)
	if err := gate.Write(ctx, websocket.MessageBinary, []byte{0, 1, 255}); err != nil {
		t.Fatal(err)
	}
	if kind, b, err := gate.Read(ctx); err != nil || kind != websocket.MessageBinary || !bytes.Equal(b, []byte{0, 1, 255}) {
		t.Fatalf("read %v %v, %v", kind, b, err)
	}
}

func TestNativePassesMessagesUnchanged(t *testing.T) {
	socket := filepath.Join(shortDir(t), "n")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	fromExtension, toExtension := []byte("\x02\x00\x00\x00{}"), []byte("\x04\x00\x00\x00null")
	got := make(chan []byte, 1)
	go func() {
		c, err := listener.Accept()
		if err != nil {
			return
		}
		b := make([]byte, len(fromExtension))
		_, _ = io.ReadFull(c, b)
		_, _ = c.Write(toExtension)
		_ = c.Close()
		got <- b
	}()
	stdin, extension := io.Pipe()
	t.Cleanup(func() { _ = extension.Close() })
	go func() { _, _ = extension.Write(fromExtension) }()
	var stdout bytes.Buffer
	if err := native(socket, stdin, &stdout); err != nil {
		t.Fatal(err)
	}
	if b := <-got; !bytes.Equal(b, fromExtension) || !bytes.Equal(stdout.Bytes(), toExtension) {
		t.Fatalf("hand got %q, the extension %q", b, stdout.Bytes())
	}
}

func TestTheFilesOfChromeAreNotReadOverAndOverWhileItSleeps(t *testing.T) {
	s := newFakeChrome(t).serve(Options{poll: time.Millisecond})
	events, _, err := s.dial("/events")
	if err != nil {
		t.Fatal(err)
	}
	any := func(wire.State) bool { return true }
	if got := watch(t, events, any); got.Chrome != wire.ChromeAsleep || got.Newest != "" {
		t.Fatalf("at first: %+v", got)
	}
	newest := func(v string) {
		next := filepath.Join(s.ChromeDir, "next")
		for _, err := range []error{
			os.Mkdir(filepath.Join(s.ChromeDir, v), 0o755), os.Symlink(v, next), os.Rename(next, filepath.Join(s.ChromeDir, "current")),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	newest(v1)
	time.Sleep(20 * time.Millisecond) // many looks, if there were any
	s.want(true)
	if got := watch(t, events, any); got.Chrome != wire.ChromeStarting || got.Newest != v1 {
		t.Errorf("after the first: %+v, want the wake to be the next news", got)
	}
	newest(v2)
	watch(t, events, func(got wire.State) bool { return got.Newest == v2 })
}
