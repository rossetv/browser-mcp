package handclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"browser-mcp/internal/wire"
)

// server answers each call with what answer gives for it, and notes the calls.
func server(t *testing.T, answer http.HandlerFunc) (*Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		line := strings.TrimSpace(r.Method + " " + r.URL.Path + " " + string(body))
		// hand refuses any request that has an Origin.
		if _, ok := r.Header["Origin"]; ok {
			line += " with an Origin"
		}
		mu.Lock()
		calls = append(calls, line)
		mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(s.Close)
	c := New(s.URL)
	c.retry = time.Millisecond
	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

func done(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

func TestOrdersAreHandsOwnCalls(t *testing.T) {
	c, calls := server(t, done)
	ctx := context.Background()
	for _, err := range []error{
		c.Claude(ctx, false), c.Claude(ctx, true), c.Restart(ctx), c.Wake(ctx), c.Sleep(ctx), c.ClosePage(ctx), c.Back(ctx), c.Open(ctx, wire.OpenRequest{URL: "https://example.com/", Target: "T1", Site: "example.com"}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		`POST /claude {"in":false}`, `POST /claude {"in":true}`, "POST /restart", "POST /wake", "POST /sleep", "POST /close", "POST /back",
		`POST /open {"url":"https://example.com/","target":"T1","site":"example.com"}`,
	}
	if got := calls(); !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

// The wheel takes a cut that did not answer 204 for one that did not happen.
func TestARefusedCutIsAnError(t *testing.T) {
	c, _ := server(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	if err := c.Claude(context.Background(), false); err == nil {
		t.Error("no error")
	}
}

func TestOpenAsksAgainOnlyWhileTheExtensionIsNotThere(t *testing.T) {
	for said, want := range map[string]int{"no extension": 3, "no answer": 1} {
		n := 0
		c, calls := server(t, func(w http.ResponseWriter, _ *http.Request) {
			if n++; n < 3 {
				http.Error(w, said, http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		err := c.Open(context.Background(), wire.OpenRequest{URL: "https://example.com/"})
		if len(calls()) != want || (err == nil) != (want == 3) {
			t.Errorf("%s: %d calls, %v", said, len(calls()), err)
		}
	}
}

func events(states ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.CloseNow() }()
		for _, chrome := range states {
			_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"chrome":"`+chrome+`"}`))
		}
		_ = ws.Close(websocket.StatusNormalClosure, "")
	}
}

func TestUpReturnsOnlyOnceChromeIsUp(t *testing.T) {
	c, _ := server(t, events("starting", "up"))
	if err := c.Up(context.Background()); err != nil {
		t.Error(err)
	}
	c, _ = server(t, events("starting"))
	if err := c.Up(context.Background()); err == nil {
		t.Error("up without Chrome")
	}
}

func TestEventsGivesEachStateAndSaysWhenItIsLost(t *testing.T) {
	c, _ := server(t, events("starting", "up"))
	var got []wire.Chrome
	err := c.Events(context.Background(), func(s wire.State) { got = append(got, s.Chrome) })
	if err == nil || !slices.Equal(got, []wire.Chrome{wire.ChromeStarting, wire.ChromeUp}) {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestUpDoesNotWaitForAChromeThatIsStillDownloaded(t *testing.T) {
	c, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for _, s := range []string{`{"chrome":"starting"}`, `{"chrome":"getting"}`} {
			_ = ws.Write(r.Context(), websocket.MessageText, []byte(s))
		}
		<-ws.CloseRead(r.Context()).Done()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := c.Up(ctx); err == nil || ctx.Err() != nil {
		t.Errorf("Up = %v, after its limit: %v", err, ctx.Err())
	}
}

func TestHandLeadsTheGateNowhereElseAndFillsNoMemory(t *testing.T) {
	c, calls := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/elsewhere" {
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		}
	})
	_, err := c.State(t.Context())
	_, screen := c.Screen(t.Context())
	if err == nil || screen == nil || c.Claude(t.Context(), true) == nil {
		t.Error("an answer that leads elsewhere was taken")
	}
	if got := calls(); slices.ContainsFunc(got, func(call string) bool { return strings.Contains(call, "/elsewhere") }) {
		t.Errorf("calls %q", got)
	}

	long := `{"chrome":"` + strings.Repeat("a", wire.MaxState) + `"}`
	c, _ = server(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, long) })
	if _, err := c.State(t.Context()); err == nil {
		t.Error("a state of any length is read")
	}
}
