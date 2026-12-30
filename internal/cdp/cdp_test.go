package cdp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser-mcp/internal/cdp"

	"github.com/coder/websocket"
)

type sent struct {
	ID        int             `json:"id"`
	SessionID string          `json:"sessionId"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
}

// fake is a DevTools endpoint. It answers every call with an empty result, but
// never answers Test.hang.
type fake struct {
	url    string
	origin chan string
	got    chan sent
	on     func(sent) // runs before a call is answered

	mu sync.Mutex
	ws *websocket.Conn
}

func newFake(t *testing.T) *fake {
	f := &fake{origin: make(chan string, 1), got: make(chan sent, 100)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.origin <- r.Header.Get("Origin")
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		f.mu.Lock()
		f.ws = ws
		f.mu.Unlock()
		for {
			_, b, err := ws.Read(context.Background())
			if err != nil {
				return
			}
			var m sent
			if json.Unmarshal(b, &m) != nil {
				return
			}
			f.got <- m
			if f.on != nil {
				f.on(m)
			}
			if m.Method == "Target.closeTarget" {
				f.send(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": "S1"}})
			}
			if m.Method != "Test.hang" {
				f.send(map[string]any{"id": m.ID, "sessionId": m.SessionID, "result": map[string]any{}})
			}
		}
	}))
	t.Cleanup(srv.Close)
	f.url = "ws" + strings.TrimPrefix(srv.URL, "http")
	return f
}

func (f *fake) send(v any) {
	b, _ := json.Marshal(v)
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = f.ws.Write(context.Background(), websocket.MessageText, b)
}

func (f *fake) attach(session, target, kind string, waiting bool) {
	f.send(map[string]any{"method": "Target.attachedToTarget", "params": map[string]any{
		"sessionId": session, "waitingForDebugger": waiting,
		"targetInfo": map[string]any{"targetId": target, "type": kind},
	}})
}

// next returns the next call of this method, and every call seen on the way.
func (f *fake) next(t *testing.T, method string) (sent, []string) {
	t.Helper()
	var seen []string
	for {
		select {
		case m := <-f.got:
			seen = append(seen, m.SessionID+" "+m.Method)
			if m.Method == method {
				return m, seen
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s; saw %v", method, seen)
		}
	}
}

func dial(t *testing.T, url string, opts cdp.Options) (*cdp.Conn, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	c, err := cdp.Dial(ctx, url, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, ctx
}

func TestDialSendsNoOrigin(t *testing.T) {
	f := newFake(t)
	dial(t, f.url, cdp.Options{})
	if o := <-f.origin; o != "" {
		t.Errorf("Origin = %q", o)
	}
}

func TestDialFollowsNoRedirect(t *testing.T) {
	var followed atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/elsewhere", func(http.ResponseWriter, *http.Request) { followed.Store(true) })
	mux.Handle("/", http.RedirectHandler("/elsewhere", http.StatusTemporaryRedirect))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	if _, err := cdp.Dial(t.Context(), srv.URL, cdp.Options{}); err == nil || followed.Load() {
		t.Errorf("err %v, followed %v", err, followed.Load())
	}
}

func TestDialDoesNotWaitForAFrame(t *testing.T) {
	f := newFake(t)
	f.on = func(m sent) {
		if m.SessionID == "" && m.Method == "Target.setAutoAttach" {
			f.attach("S1", "T1", "iframe", false)
		}
	}
	release := make(chan struct{})
	defer close(release)
	dial(t, f.url, cdp.Options{Setup: func(context.Context, *cdp.Session) error {
		<-release
		return nil
	}})
}

func TestAnAnswerTooLargeEndsItsCallAlone(t *testing.T) {
	f := newFake(t)
	f.on = func(m sent) {
		if m.Method == "Test.large" {
			f.mu.Lock()
			defer f.mu.Unlock()
			b := fmt.Appendf(nil, `{"id":%d,"result":{"nodes":"%s"}}`, m.ID, strings.Repeat("x", 40<<20))
			_ = f.ws.Write(context.Background(), websocket.MessageText, b)
		}
	}
	c, ctx := dial(t, f.url, cdp.Options{})
	if err := c.Browser().Call(ctx, "Test.large", nil, nil); !errors.Is(err, cdp.ErrTooLarge) {
		t.Errorf("the large one: %v", err)
	}
	if err := c.Browser().Call(ctx, "Test.ok", nil, nil); err != nil {
		t.Errorf("the next one: %v", err)
	}
}

func TestEndOfConnectionEndsCallsInFlight(t *testing.T) {
	for name, end := range map[string]func(*cdp.Conn, *fake){
		"closed here":       func(c *cdp.Conn, _ *fake) { c.Close() },
		"cut by other side": func(_ *cdp.Conn, f *fake) { _ = f.ws.CloseNow() },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			c, ctx := dial(t, f.url, cdp.Options{})
			result := make(chan error)
			go func() { result <- c.Browser().Call(ctx, "Test.hang", nil, nil) }()
			f.next(t, "Test.hang")
			end(c, f)
			if err := <-result; !errors.Is(err, cdp.ErrClosed) {
				t.Errorf("call in flight: %v", err)
			}
			if err := c.Browser().Call(ctx, "Test.ok", nil, nil); !errors.Is(err, cdp.ErrClosed) {
				t.Errorf("later call: %v", err)
			}
			<-c.Done()
		})
	}
}

func TestDetachedTargetEndsItsCalls(t *testing.T) {
	f := newFake(t)
	c, ctx := dial(t, f.url, cdp.Options{})
	f.attach("S1", "T1", "page", true)
	s, err := c.Session(ctx, "T1")
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error)
	go func() { result <- s.Call(ctx, "Test.hang", nil, nil) }()
	f.next(t, "Test.hang")
	f.send(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": "S1"}})
	if err := <-result; !errors.Is(err, cdp.ErrDetached) {
		t.Errorf("call in flight: %v", err)
	}
}

func TestMethodsThatGiveAutomationAwayAreNeverSent(t *testing.T) {
	f := newFake(t)
	c, ctx := dial(t, f.url, cdp.Options{})
	for _, m := range []string{"Runtime.enable", "Runtime.evaluate", "Console.enable", "Network.enable", "Network.getAllCookies"} {
		if err := c.Browser().Call(ctx, m, nil, nil); !errors.Is(err, cdp.ErrRefused) {
			t.Errorf("%s: %v", m, err)
		}
	}
	if err := c.Browser().Call(ctx, "Test.last", nil, nil); err != nil {
		t.Fatal(err)
	}
	_, seen := f.next(t, "Test.last")
	if want := []string{" Target.setAutoAttach", " Test.last"}; !slices.Equal(seen, want) {
		t.Errorf("sent %v, want %v", seen, want)
	}
}

func TestFailedSetupLeavesNoTargetWaiting(t *testing.T) {
	broken := errors.New("broken")
	setup := func(context.Context, *cdp.Session) error { return broken }

	t.Run("a new page is closed and never run", func(t *testing.T) {
		f := newFake(t)
		c, ctx := dial(t, f.url, cdp.Options{Setup: setup})
		f.attach("S1", "T1", "page", true)
		_, seen := f.next(t, "Target.closeTarget")
		if slices.Contains(seen, "S1 Runtime.runIfWaitingForDebugger") {
			t.Errorf("the page was run: %v", seen)
		}
		if _, err := c.Session(ctx, "T1"); !errors.Is(err, broken) {
			t.Errorf("Session: %v", err)
		}
	})
	t.Run("a frame is run and let go", func(t *testing.T) {
		f := newFake(t)
		dial(t, f.url, cdp.Options{Setup: setup})
		f.attach("S1", "T1", "iframe", true)
		_, seen := f.next(t, "Target.detachFromTarget")
		if !slices.Contains(seen, "S1 Runtime.runIfWaitingForDebugger") {
			t.Errorf("the frame was not run: %v", seen)
		}
	})
}

func TestFrameThatComesBackIsSetUpAfresh(t *testing.T) {
	for name, gone := range map[string]bool{"after a failed setup": false, "having left during its setup": true} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			began, fail := make(chan struct{}), make(chan struct{})
			var tries atomic.Int32
			c, ctx := dial(t, f.url, cdp.Options{Setup: func(context.Context, *cdp.Session) error {
				if tries.Add(1) > 1 {
					return nil
				}
				close(began)
				<-fail
				return errors.New("broken")
			}})
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			f.attach("S1", "T1", "iframe", true)
			<-began
			if gone {
				// The frame is back before the setup that it left has failed.
				f.send(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": "S1"}})
				f.attach("S2", "T1", "iframe", true)
				f.next(t, "Runtime.runIfWaitingForDebugger")
				close(fail)
				f.next(t, "Target.detachFromTarget")
			} else {
				close(fail)
				f.next(t, "Target.detachFromTarget")
				f.send(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": "S1"}})
				f.attach("S2", "T1", "iframe", true)
				f.next(t, "Runtime.runIfWaitingForDebugger")
			}
			if _, err := c.Session(ctx, "T1"); err != nil {
				t.Errorf("Session: %v", err)
			}
		})
	}
}

func TestNothingRunsWhileANewPageIsBeingSetUp(t *testing.T) {
	f := newFake(t)
	finish, frameSetUp := make(chan struct{}), make(chan struct{})
	c, ctx := dial(t, f.url, cdp.Options{Setup: func(ctx context.Context, s *cdp.Session) error {
		if s.Target.Type == "iframe" {
			close(frameSetUp)
			return nil
		}
		<-finish
		return s.Call(ctx, "Test.pageSetUp", nil, nil)
	}})
	f.attach("S1", "T1", "page", true)
	f.attach("S2", "T2", "iframe", true)
	<-frameSetUp
	for range 20 {
		if err := c.Browser().Call(ctx, "Test.ok", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	close(finish)
	_, seen := f.next(t, "Test.pageSetUp")
	if slices.Contains(seen, "S2 Runtime.runIfWaitingForDebugger") {
		t.Errorf("the frame ran first: %v", seen)
	}
	if _, err := c.Session(ctx, "T2"); err != nil {
		t.Fatal(err)
	}
}

func TestSlowEventHandlerDoesNotHoldUpCallsOrLoseEvents(t *testing.T) {
	f := newFake(t)
	release := make(chan struct{})
	got := make(chan string, 10)
	c, ctx := dial(t, f.url, cdp.Options{Events: func(e cdp.Event) {
		<-release
		got <- e.Method
	}})
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	f.send(map[string]any{"method": "Test.one"})
	f.send(map[string]any{"method": "Test.two"})
	if err := c.Browser().Call(ctx, "Test.ok", nil, nil); err != nil {
		t.Fatal(err)
	}
	c.Close()
	close(release)
	for _, want := range []string{"Test.one", "Test.two"} {
		select {
		case m := <-got:
			if m != want {
				t.Errorf("event %q, want %q", m, want)
			}
		case <-ctx.Done():
			t.Fatalf("no event %q", want)
		}
	}
}

func TestHandlerTooFarBehindLosesTheConnection(t *testing.T) {
	f := newFake(t)
	release := make(chan struct{})
	defer close(release)
	c, ctx := dial(t, f.url, cdp.Options{Events: func(cdp.Event) { <-release }})
	go func() {
		for range 10_002 {
			f.send(map[string]any{"method": "Test.flood"})
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	select {
	case <-c.Done():
	case <-ctx.Done():
		t.Fatal("still connected")
	}
}

func TestACrashedTargetAnswersAtOnceUntilItLoadsAgain(t *testing.T) {
	f := newFake(t)
	c, ctx := dial(t, f.url, cdp.Options{})
	f.attach("S1", "T1", "page", false)
	s, err := c.Session(ctx, "T1")
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan error, 1)
	go func() { waiting <- s.Call(ctx, "Test.hang", nil, nil) }()
	f.next(t, "Test.hang")
	f.send(map[string]any{"method": "Inspector.targetCrashed", "sessionId": "S1", "params": map[string]any{}})
	if err := <-waiting; !errors.Is(err, cdp.ErrCrashed) {
		t.Errorf("the call under way: %v", err)
	}
	// It would be done once the page is back, which nobody asked for then.
	if err := s.Call(ctx, "Test.act", nil, nil); !errors.Is(err, cdp.ErrCrashed) {
		t.Errorf("a new call: %v", err)
	}
	if err := s.Navigate(ctx, "https://harbourstays.example/"); err != nil {
		t.Fatal(err)
	}
	if _, seen := f.next(t, "Page.navigate"); slices.Contains(seen, "S1 Test.act") {
		t.Error("a call was sent to a crashed page")
	}
	if err := s.Call(ctx, "Test.act", nil, nil); err != nil {
		t.Errorf("once it is back: %v", err)
	}
}

func TestAPageThatIsNotLoadedIsKnownAndHoldsUpNothing(t *testing.T) {
	f := newFake(t)
	f.on = func(m sent) {
		if m.Method == "Inspector.enable" && m.SessionID == "S1" {
			f.send(map[string]any{"method": "Inspector.targetCrashed", "sessionId": "S1", "params": map[string]any{}})
		}
	}
	c, ctx := dial(t, f.url, cdp.Options{})
	for _, x := range []struct {
		session, target string
		empty           bool
	}{{"S1", "T1", true}, {"S2", "T2", false}} {
		f.attach(x.session, x.target, "page", false)
		s, err := c.Session(ctx, x.target)
		if err != nil {
			t.Fatal(err)
		}
		if s.Empty != x.empty {
			t.Errorf("%s: Empty = %v", x.target, s.Empty)
		}
		if s.Crashed() {
			t.Errorf("%s: it counts as crashed", x.target)
		}
	}
}

func TestAFailedTargetIsForgottenOnceItIsGone(t *testing.T) {
	broken := errors.New("broken")
	f := newFake(t)
	c, ctx := dial(t, f.url, cdp.Options{Setup: func(context.Context, *cdp.Session) error { return broken }})
	f.attach("S1", "T1", "page", true)
	if _, err := c.Session(ctx, "T1"); !errors.Is(err, broken) {
		t.Fatalf("Session: %v", err)
	}
	c.Keep([]cdp.TargetInfo{{TargetID: "T1"}})
	if _, err := c.Session(ctx, "T1"); !errors.Is(err, broken) {
		t.Errorf("one that is still there: %v", err)
	}
	c.Keep(nil)
	short, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Session(short, "T1"); !errors.Is(err, context.Canceled) {
		t.Errorf("one that is gone: %v", err)
	}
}
