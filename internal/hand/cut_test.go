package hand

import (
	"context"
	"fmt"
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
	s := serve(t, Options{CDPAddr: chrome.addr, cutWait: forever})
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

func TestAMissingAnswerRestartsChromeBeforeTheCutIsAnswered(t *testing.T) {
	chrome := newFakeChrome(t)
	s := serve(t, Options{CDPAddr: chrome.addr, cutWait: 50 * time.Millisecond})
	gate, browser := relayed(s, chrome)
	send(t, gate, `{"id":1}`)
	receive(t, browser, `{"id":1}`)
	s.restarted(s.cut())
	// The old Chrome has gone, and its commands with it.
	s.answered(s.cut())
}

func TestNothingOfClaudesPassesOnceTheCutBegan(t *testing.T) {
	chrome := newFakeChrome(t)
	s := serve(t, Options{CDPAddr: chrome.addr, cutWait: forever})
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
	s := serve(t, Options{CDPAddr: chrome.addr})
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
	s := serve(t, Options{CDPAddr: chrome.addr, cutWait: forever})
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
			s := serve(t, Options{CDPAddr: chrome.addr, cutWait: 50 * time.Millisecond})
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
