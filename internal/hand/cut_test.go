package hand

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// forever is a wait no test sits out: what ends it must be something else.
const forever = time.Hour

// relayed lets Claude in and gives both ends of the relay.
func relayed(s served, chrome *fakeChrome) (gate, browser *websocket.Conn) {
	s.claude(true)
	gate, _, err := s.dial("/cdp")
	if err != nil {
		s.t.Fatal(err)
	}
	return gate, <-chrome.conns
}

func send(t *testing.T, c *websocket.Conn, message string) {
	if err := c.Write(testContext(t), websocket.MessageText, []byte(message)); err != nil {
		t.Fatal(err)
	}
}

func receive(t *testing.T, c *websocket.Conn, want string) {
	if _, b, err := c.Read(testContext(t)); err != nil || string(b) != want {
		t.Fatalf("read %q, %v; want %s", b, err, want)
	}
}

// cut asks for the cut, and is closed once it has answered.
func (s served) cut() <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.claude(false)
	}()
	return done
}

func (s served) stillCutting(done <-chan struct{}) {
	select {
	case <-done:
		s.t.Fatal("the cut was answered with a command still in flight")
	case <-s.restart:
		s.t.Fatal("Chrome was restarted with time left to answer")
	case <-time.After(100 * time.Millisecond):
	}
}

// answered waits for the cut's answer, which must come without a restart.
func (s served) answered(done <-chan struct{}) {
	select {
	case <-done:
	case <-s.restart:
		s.t.Fatal("Chrome was restarted")
	case <-time.After(patience):
		s.t.Fatal("no answer to the cut")
	}
}

// restarted stands in for the supervisor: the cut must ask for a restart, and
// answer only once it is done.
func (s served) restarted(done <-chan struct{}) {
	select {
	case ended := <-s.restart:
		select {
		case <-done:
			s.t.Fatal("answered before the old Chrome had gone")
		case <-time.After(50 * time.Millisecond):
		}
		close(ended)
	case <-done:
		s.t.Fatal("answered without a restart")
	case <-time.After(patience):
		s.t.Fatal("no restart")
	}
	s.answered(done)
}

func TestTheCutWaitsForChromesAnswers(t *testing.T) {
	chrome := newFakeChrome(t)
	s := chrome.serve(Options{cutWait: forever})
	gate, browser := relayed(s, chrome)
	// The same id twice: ids are counted, whatever the session.
	for _, command := range []string{`{"id":7,"sessionId":"a"}`, `{"id":7,"sessionId":"b"}`} {
		send(t, gate, command)
		receive(t, browser, command)
	}
	done, again := s.cut(), s.cut()
	send(t, browser, `{"method":"Page.loadEventFired"}`)
	send(t, browser, `{"id":7,"result":{},"sessionId":"a"}`)
	s.stillCutting(done)
	s.stillCutting(again)
	send(t, browser, `{"id":7,"error":{},"sessionId":"b"}`)
	s.answered(done)
	s.answered(again)
}

// A reset is sent only once: an end that misses it takes the connection for a live one.
func TestTheCutClosesBothEndsWithoutAReset(t *testing.T) {
	chrome := newFakeChrome(t)
	s := chrome.serve(Options{})
	gate, browser := relayed(s, chrome)
	s.answered(s.cut())
	for name, c := range map[string]*websocket.Conn{"the client": gate, "Chrome": browser} {
		if _, _, err := c.Read(testContext(t)); !errors.Is(err, io.EOF) {
			t.Errorf("%s read %v, want an orderly end", name, err)
		}
	}
}

func TestAMissingAnswerRestartsChromeBeforeTheCutIsAnswered(t *testing.T) {
	chrome := newFakeChrome(t)
	s := chrome.serve(Options{cutWait: 50 * time.Millisecond})
	gate, browser := relayed(s, chrome)
	send(t, gate, `{"id":1}`)
	receive(t, browser, `{"id":1}`)
	s.restarted(s.cut())
	// The old Chrome has gone, and its commands with it.
	s.answered(s.cut())
}

func TestTheCutHasChromeRunWhatItHeld(t *testing.T) {
	for name, leave := range map[string]func(served, *websocket.Conn){
		"for a client that is there": func(served, *websocket.Conn) {},
		"for a client that has gone": func(s served, gate *websocket.Conn) {
			_ = gate.CloseNow()
			for end := time.Now().Add(patience); time.Now().Before(end); time.Sleep(time.Millisecond) {
				s.mu.Lock()
				left := len(s.relays)
				s.mu.Unlock()
				if left == 0 {
					return
				}
			}
			s.t.Fatal("the relay outlived its client")
		},
	} {
		t.Run(name, func(t *testing.T) {
			chrome := newFakeChrome(t)
			chrome.targets = map[string]string{"opener": "page", "pop-up": "page", "frame": "iframe",
				"gone": "page", "worker": "service_worker"}
			s := chrome.serve(Options{cutWait: forever})
			gate, _ := relayed(s, chrome)
			leave(s, gate)
			s.answered(s.cut())

			chrome.mu.Lock()
			defer chrome.mu.Unlock()
			slices.Sort(chrome.ran)
			if want := []string{"frame", "opener", "pop-up"}; !slices.Equal(chrome.ran, want) {
				t.Errorf("Chrome was told to run %q, want %q", chrome.ran, want)
			}
			if len(chrome.attached) > 0 {
				t.Errorf("hand is still attached to %v", chrome.attached)
			}
		})
	}
}

func TestAChromeThatCannotBeToldToRunIsRestarted(t *testing.T) {
	chrome := newFakeChrome(t)
	chrome.silent = true
	s := chrome.serve(Options{cutWait: 50 * time.Millisecond})
	// It has had no relay yet, and may not even be up.
	s.answered(s.cut())
	relayed(s, chrome)
	s.restarted(s.cut())
	// The new Chrome holds nothing.
	s.answered(s.cut())
}

func TestNothingOfClaudesPassesOnceTheCutBegan(t *testing.T) {
	chrome := newFakeChrome(t)
	s := chrome.serve(Options{cutWait: forever})
	gate, browser := relayed(s, chrome)
	ctx := testContext(t)
	send(t, gate, `{"id":1}`)
	receive(t, browser, `{"id":1}`)
	// A second command, begun before the cut and ended after it.
	half, err := gate.Writer(ctx, websocket.MessageText)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(half, `{"id":2,"text":"%070000d`, 0); err != nil {
		t.Fatal(err)
	}
	done := s.cut()
	s.stillCutting(done)
	_, _ = half.Write([]byte(`"}`))
	_ = half.Close()
	send(t, browser, `{"id":1,"result":{}}`)
	s.answered(done)
	if _, b, err := browser.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("Chrome was sent %.20q after the cut, %v", b, err)
	}
}

func TestACommandWithoutALeadingIDIsNotPassedOn(t *testing.T) {
	chrome := newFakeChrome(t)
	s := chrome.serve(Options{})
	gate, browser := relayed(s, chrome)
	send(t, gate, `{"method":"Input.insertText","id":1}`)
	ctx := testContext(t)
	if _, b, err := browser.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("Chrome was sent %q, %v", b, err)
	}
}

// leave drops Claude's end, and waits until hand takes a new one.
func (s served) leave(gate *websocket.Conn) *websocket.Conn {
	_ = gate.CloseNow()
	for end := time.Now().Add(patience); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if c, _, err := s.dial("/cdp"); err == nil {
			return c
		}
	}
	s.t.Fatal("no new relay")
	return nil
}

func TestAClientThatLeftIsStillWaitedFor(t *testing.T) {
	chrome := newFakeChrome(t)
	s := chrome.serve(Options{cutWait: forever})
	gate, browser := relayed(s, chrome)
	send(t, gate, `{"id":1}`)
	receive(t, browser, `{"id":1}`)
	s.leave(gate)
	<-chrome.conns
	done := s.cut()
	s.stillCutting(done)
	send(t, browser, `{"id":1,"result":{}}`)
	s.answered(done)
}

func TestALostAnswerRestartsChrome(t *testing.T) {
	for name, lose := range map[string]func(served, *websocket.Conn, *websocket.Conn){
		"the client left":     func(s served, gate, _ *websocket.Conn) { _ = gate.CloseNow() },
		"Chrome's side broke": func(_ served, _, browser *websocket.Conn) { _ = browser.CloseNow() },
	} {
		t.Run(name, func(t *testing.T) {
			chrome := newFakeChrome(t)
			s := chrome.serve(Options{cutWait: 50 * time.Millisecond})
			gate, browser := relayed(s, chrome)
			send(t, gate, `{"id":1}`)
			receive(t, browser, `{"id":1}`)
			lose(s, gate, browser)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			// Give hand the time to see the loss before the cut.
			<-ctx.Done()
			s.restarted(s.cut())
		})
	}
}

// pass sends a message one way and reads it at the other end. hand has done
// with each of Chrome's before it reads the next.
func pass(t *testing.T, from, to *websocket.Conn, message string) {
	send(t, from, message)
	receive(t, to, message)
}

// on writes a command of ours for a session.
func on(session string, id int, method string) string {
	return fmt.Sprintf(`{"id":%d,"sessionId":%q,"method":%q,"params":{}}`, id, session, method)
}

// gone is Chrome's news that a session is no more.
const gone = `{"method":"Target.detachedFromTarget","params":{"sessionId":"frame","targetId":"t"},"sessionId":"page"}`

func TestAFrameThatWentLeavesNothingToWaitFor(t *testing.T) {
	chrome := newFakeChrome(t)
	s := chrome.serve(Options{cutWait: forever})
	gate, browser := relayed(s, chrome)
	// What a frame is set up and read with, and Chrome never answers once the
	// frame has gone.
	for id, method := range []string{"Target.setAutoAttach", "Page.enable", "Fetch.enable",
		"Runtime.runIfWaitingForDebugger", "DOM.getDocument", "Accessibility.getFullAXTree",
		"Accessibility.getPartialAXTree", "DOM.getNodeForLocation", "Page.createIsolatedWorld"} {
		pass(t, gate, browser, on("frame", id, method))
	}
	pass(t, browser, gate, gone)
	s.answered(s.cut())
}

func TestACommandThatCanActIsWaitedForThoughItsFrameWent(t *testing.T) {
	// A busy frame runs these after Chrome has reported it gone.
	for name, command := range map[string]string{
		"a script":                         on("frame", 1, "Runtime.callFunctionOn"),
		"a key":                            on("frame", 1, "Input.dispatchKeyEvent"),
		"a method that is not at the head": `{"id":1,"params":{"method":"Page.enable"},"method":"Input.insertText","sessionId":"frame"}`,
	} {
		t.Run(name, func(t *testing.T) {
			chrome := newFakeChrome(t)
			s := chrome.serve(Options{cutWait: 50 * time.Millisecond})
			gate, browser := relayed(s, chrome)
			pass(t, gate, browser, command)
			pass(t, browser, gate, gone)
			pass(t, browser, gate, `{"method":"Page.loadEventFired"}`)
			s.restarted(s.cut())
		})
	}
}

func TestAnAnswerToAReadDoesNotPassForOneToAnActWithItsID(t *testing.T) {
	chrome := newFakeChrome(t)
	s := chrome.serve(Options{cutWait: forever})
	gate, browser := relayed(s, chrome)
	pass(t, gate, browser, on("a", 7, "Input.insertText"))
	pass(t, gate, browser, on("b", 7, "DOM.getDocument"))
	done := s.cut()
	send(t, browser, `{"id":7,"result":{},"sessionId":"b"}`)
	s.stillCutting(done)
	send(t, browser, `{"id":7,"result":{},"sessionId":"a"}`)
	s.answered(done)
}

func TestARelayThatIsShutCountsNothingMore(t *testing.T) {
	h := newHand(Options{})
	r := &relay{closed: true, pending: map[string]int{}}
	if h.passOn(r, []byte(`{"id":1}`), "1") {
		t.Fatal("a command was passed on after the client was shut off")
	}
}
