package view

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"browser-mcp/internal/wire"
)

// hand stands in for hand and the screen behind it, at first with bars of 87 px.
type hand struct {
	in       *Input
	received chan []byte

	mu       sync.Mutex
	inserted []string
	refuse   bool
	state    wire.State
}

func newHand(t *testing.T) *hand {
	t.Helper()
	h := &hand{received: make(chan []byte, 1), state: wire.State{Bars: 87}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(h.state)
	})
	mux.HandleFunc("POST /insert", func(w http.ResponseWriter, r *http.Request) {
		var body wire.InsertRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.inserted = append(h.inserted, body.S)
		if h.refuse {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /rfb", func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
		defer func() { _ = conn.Close() }()
		// Xvnc's side of the handshake, each part after the client's answer to the last.
		serverInit := binary.BigEndian.AppendUint16(nil, 1000)
		serverInit = binary.BigEndian.AppendUint16(serverInit, 1974)
		serverInit = append(append(serverInit, make([]byte, 16)...), 0, 0, 0, 1, 'x')
		for _, step := range []struct {
			say    []byte
			answer int
		}{
			{[]byte(version), len(version)},
			{[]byte{1, securityNone}, 1},
			{[]byte{0, 0, 0, 0}, 1},
			{serverInit, 0},
		} {
			_, _ = conn.Write(step.say)
			if _, err := io.ReadFull(conn, make([]byte, step.answer)); err != nil {
				return
			}
		}
		got, _ := io.ReadAll(conn)
		h.received <- got
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	in, err := Dial(t.Context(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	h.in = in
	t.Cleanup(func() { _ = in.Close() })
	return h
}

func (h *hand) report(state wire.State) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state = state
}

func (h *hand) do(t *testing.T, messages ...wire.PageMessage) {
	t.Helper()
	for _, m := range messages {
		if err := h.in.Do(t.Context(), m); err != nil {
			t.Fatalf("Do(%s) = %v", m.T, err)
		}
	}
}

// sent closes the input and gives all the screen got after the handshake.
func (h *hand) sent(t *testing.T) []byte {
	t.Helper()
	_ = h.in.Close()
	return <-h.received
}

func pointer(mask byte, x, y uint16) []byte {
	b := binary.BigEndian.AppendUint16([]byte{5, mask}, x)
	return binary.BigEndian.AppendUint16(b, y)
}

func press(sym uint32) []byte { return slices.Concat(down(sym), up(sym)) }
func down(sym uint32) []byte  { return binary.BigEndian.AppendUint32([]byte{4, 1, 0, 0}, sym) }
func up(sym uint32) []byte    { return binary.BigEndian.AppendUint32([]byte{4, 0, 0, 0}, sym) }
func shift(sym uint32) []byte { return slices.Concat(down(0xffe1), press(sym), up(0xffe1)) }

func check(t *testing.T, got []byte, want ...[]byte) {
	t.Helper()
	if w := slices.Concat(want...); !bytes.Equal(got, w) {
		t.Fatalf("screen got %v; want %v", got, w)
	}
}

func TestTapClicksBelowChromesBarsAtTwiceTheScale(t *testing.T) {
	h := newHand(t)
	h.do(t, wire.PageMessage{T: wire.Tap, X: 100, Y: 200})
	check(t, h.sent(t), pointer(0, 200, 574), pointer(1, 200, 574), pointer(0, 200, 574))
}

// between is how long after its first byte pattern the screen got the second.
func (s *screen) between(t *testing.T, first, second []byte) time.Duration {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	i, j := bytes.Index(s.got, first), bytes.LastIndex(s.got, second)
	if i < 0 || j < i {
		t.Fatalf("screen got %v; want %v and then %v", s.got, first, second)
	}
	return s.at[j].Sub(s.at[i])
}

// screen keeps what it is sent, and when each byte came.
type screen struct {
	mu  sync.Mutex
	got []byte
	at  []time.Time
}

func (s *screen) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, b...)
	for range b {
		s.at = append(s.at, time.Now())
	}
	return len(b), nil
}

func (s *screen) sent() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}
func (*screen) Read([]byte) (int, error) { return 0, io.EOF }
func (*screen) Close() error             { return nil }

// typed is an input that types on a screen, on a clock that only waiting moves.
func typed(t *testing.T, test func(*Input, *screen, func(...wire.PageMessage))) {
	synctest.Test(t, func(t *testing.T) {
		s := &screen{}
		in := &Input{conn: s}
		defer func() { _ = in.Close() }()
		test(in, s, func(messages ...wire.PageMessage) {
			for _, m := range messages {
				if err := in.Do(t.Context(), m); err != nil {
					t.Fatalf("Do(%s) = %v", m.T, err)
				}
			}
		})
	})
}

func letter(s string, press int) wire.PageMessage {
	return wire.PageMessage{T: wire.Text, S: s, Press: press}
}
func lift(press, ms int) wire.PageMessage {
	return wire.PageMessage{T: wire.Lift, Press: press, MS: ms}
}

func TestAKeyIsDownAsLongAsThePersonsAndHoldsUpNoOther(t *testing.T) {
	typed(t, func(_ *Input, s *screen, do func(...wire.PageMessage)) {
		// The message of its end comes at once, as on a phone's keyboard or after a slow line.
		do(letter("a", 1), lift(1, 80))
		time.Sleep(30 * time.Millisecond)
		do(letter("b", 2))
		time.Sleep(120 * time.Millisecond)
		do(lift(2, 100), wire.PageMessage{T: wire.Key, K: wire.KeyEnter, Press: 3}, lift(3, 60))
		time.Sleep(time.Second)
		check(t, s.sent(), down('a'), down('b'), up('a'), up('b'), press(0xff0d))
		for sym, want := range map[uint32]time.Duration{'a': 80, 'b': 120, 0xff0d: 60} {
			if got := s.between(t, down(sym), up(sym)); got != want*time.Millisecond {
				t.Errorf("key %x was down for %v, want %v ms", sym, got, int(want))
			}
		}
	})
}

func TestAKeyWhoseEndIsMissingOrBadComesUp(t *testing.T) {
	for name, end := range map[string]struct {
		lift []wire.PageMessage
		want time.Duration
	}{
		"none":     {nil, 500 * time.Millisecond},
		"another":  {[]wire.PageMessage{lift(7, 10)}, 500 * time.Millisecond},
		"too long": {[]wire.PageMessage{lift(1, 1<<62)}, 500 * time.Millisecond},
		"negative": {[]wire.PageMessage{lift(1, -1<<62)}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			typed(t, func(_ *Input, s *screen, do func(...wire.PageMessage)) {
				do(letter("a", 1))
				do(end.lift...)
				time.Sleep(time.Minute)
				check(t, s.sent(), press('a'))
				if got := s.between(t, down('a'), up('a')); got != end.want {
					t.Errorf("down for %v, want %v", got, end.want)
				}
			})
		})
	}
}

func TestShiftIsDownWithTheKeysThatNeedItAlone(t *testing.T) {
	typed(t, func(_ *Input, s *screen, do func(...wire.PageMessage)) {
		do(letter("A", 1), letter("B", 2), letter("c", 3), lift(1, 0), lift(2, 0), lift(3, 0), letter("D", 4), lift(4, 0))
		synctest.Wait()
		check(t, s.sent(), down(0xffe1), down('A'), down('B'), up(0xffe1), down('c'), up('A'), up('B'), up('c'), shift('D'))
	})
}

func TestAKeyPressedAnewOrForAnotherOfItsSignsComesUpFirst(t *testing.T) {
	typed(t, func(_ *Input, s *screen, do func(...wire.PageMessage)) {
		do(letter("1", 1), letter("1", 2), letter("!", 3), letter("é", 4), letter("g", 5))
		check(t, s.sent(), press('1'), press('1'), shift('!'), press('é'), down('g'))
	})
}

func TestClosingLetsGoOfTheKeysThatAreDown(t *testing.T) {
	typed(t, func(in *Input, s *screen, do func(...wire.PageMessage)) {
		do(letter("A", 1), wire.PageMessage{T: wire.Key, K: wire.KeyTab, Press: 2})
		_ = in.Close()
		check(t, s.sent(), down(0xffe1), down('A'), up(0xffe1), down(0xff09), up('A'), up(0xff09))
	})
}

func TestATapLastsAsLongAsTheFingerWasDown(t *testing.T) {
	h := newHand(t)
	began := time.Now()
	h.do(t, wire.PageMessage{T: wire.Tap, X: 100, Y: 200, MS: 60})
	if took := time.Since(began); took < 60*time.Millisecond {
		t.Errorf("the tap was over after %v", took)
	}
	h.do(t, wire.PageMessage{T: wire.Tap, X: 100, Y: 200, MS: -1 << 62})
	at := pointer(0, 200, 574)
	check(t, h.sent(t), at, pointer(1, 200, 574), at, at, pointer(1, 200, 574), at)
}

func TestATapThatIsCutShortLetsTheButtonGo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for name, end := range map[string]struct{ ms, gone, want time.Duration }{
			"by the page's end":  {400, 100, 100},
			"by the longest one": {1 << 62, 9000, 500},
		} {
			s := &screen{}
			in := &Input{conn: s, w: 1000, h: 1974}
			ctx, cancel := context.WithTimeout(t.Context(), end.gone*time.Millisecond)
			if err := errors.Join(in.pointer(20, 20, buttonLeft), in.release(ctx, 20, 20, int(end.ms))); err != nil {
				t.Fatal(err)
			}
			cancel()
			if got := s.between(t, pointer(1, 20, 20), pointer(0, 20, 20)); got != end.want*time.Millisecond {
				t.Errorf("%s: down for %v", name, got)
			}
		}
	})
}

func TestALongPressEndsNoSoonerThanTheFingersAndWhereItEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &screen{}
		in := &Input{conn: s, w: 1000, h: 1974}
		if err := errors.Join(in.pointer(20, 20, buttonLeft), in.release(t.Context(), 60, 20, 505)); err != nil {
			t.Fatal(err)
		}
		check(t, s.sent(), pointer(1, 20, 20), pointer(1, 60, 20), pointer(0, 60, 20))
		if got := s.between(t, pointer(1, 20, 20), pointer(0, 60, 20)); got != 500*time.Millisecond {
			t.Errorf("down for %v", got)
		}
	})
}

func TestNothingOutsideThePageIsTouched(t *testing.T) {
	h := newHand(t)
	for _, m := range []wire.PageMessage{
		{T: wire.Tap, X: 10, Y: -1}, // Chrome's bars
		{T: wire.Tap, X: -1, Y: 10},
		{T: wire.Tap, X: 501, Y: 10},
		{T: wire.Down, X: 10, Y: 901},
		{T: wire.Scroll, X: 10, Y: -5, DY: 500},
	} {
		if err := h.in.Do(t.Context(), m); err == nil {
			t.Errorf("%s at %v,%v was taken", m.T, m.X, m.Y)
		}
	}
	check(t, h.sent(t))
}

func TestScrollCarriesWhatIsNotYetAClick(t *testing.T) {
	at := pointer(0, 0, 174)
	wheelDown := slices.Concat(at, pointer(16, 0, 174), at)
	scroll := func(dx, dy float64) wire.PageMessage { return wire.PageMessage{T: wire.Scroll, DX: dx, DY: dy} }

	t.Run("small steps add up, each way on its own", func(t *testing.T) {
		h := newHand(t)
		h.do(t, scroll(70, 50), scroll(0, 50), scroll(50, 30))
		check(t, h.sent(t), at, pointer(64, 0, 174), at, pointer(16, 0, 174), at)
	})
	t.Run("a turn drops what was owed", func(t *testing.T) {
		h := newHand(t)
		h.do(t, scroll(0, 100), scroll(0, -100), scroll(0, -10))
		check(t, h.sent(t))
	})
	t.Run("a tap drops what was owed", func(t *testing.T) {
		h := newHand(t)
		h.do(t, scroll(0, 100), wire.PageMessage{T: wire.Tap}, scroll(0, 100))
		check(t, h.sent(t), at, pointer(1, 0, 174), at)
	})
	t.Run("several clicks at once", func(t *testing.T) {
		h := newHand(t)
		h.do(t, scroll(0, 250))
		check(t, h.sent(t), wheelDown, pointer(16, 0, 174), at)
	})
}

func TestDragHoldsTheButton(t *testing.T) {
	h := newHand(t)
	h.do(t,
		wire.PageMessage{T: wire.Move, X: 1, Y: 1}, // no button down yet
		wire.PageMessage{T: wire.Down, X: 10, Y: 10},
		wire.PageMessage{T: wire.Move, X: 20, Y: 10},
		wire.PageMessage{T: wire.Up, X: 30, Y: -50}, // off the page: still let go
	)
	check(t, h.sent(t), pointer(0, 20, 194), pointer(1, 20, 194), pointer(1, 40, 194), pointer(0, 40, 194))
}

func TestCloseLetsGoOfAHeldButton(t *testing.T) {
	h := newHand(t)
	h.do(t, wire.PageMessage{T: wire.Down, X: 10, Y: 10})
	check(t, h.sent(t), pointer(0, 20, 194), pointer(1, 20, 194), pointer(0, 20, 194))
}

func TestNothingIsTouchedOrSizedWhileTheBarsAreUnknown(t *testing.T) {
	h := newHand(t)
	h.report(wire.State{})
	for _, m := range []wire.PageMessage{
		{T: wire.Tap, X: 10, Y: 10},
		{T: wire.Down, X: 10, Y: 10},
		{T: wire.Scroll, X: 10, Y: 10, DY: 500},
	} {
		if err := h.in.Do(t.Context(), m); !errors.Is(err, ErrNotReady) {
			t.Errorf("Do(%s) = %v", m.T, err)
		}
	}
	if _, err := h.in.Size(t.Context(), 390, 624); !errors.Is(err, ErrNotReady) {
		t.Errorf("Size = %v", err)
	}
	check(t, h.sent(t))
}

func TestAFullScreenPageTakesTapsAtItsTop(t *testing.T) {
	h := newHand(t)
	h.report(wire.State{Page: &wire.Page{}})
	h.do(t, wire.PageMessage{T: wire.Tap, X: 10, Y: 10})
	check(t, h.sent(t), pointer(0, 20, 20), pointer(1, 20, 20), pointer(0, 20, 20))
}

func TestAHeldButtonIsLetGoOnceTheBarsAreLost(t *testing.T) {
	h := newHand(t)
	h.do(t, wire.PageMessage{T: wire.Down, X: 10, Y: 10})
	h.report(wire.State{})
	h.do(t, wire.PageMessage{T: wire.Up, X: 30, Y: 30})
	check(t, h.sent(t), pointer(0, 20, 194), pointer(1, 20, 194), pointer(0, 20, 194))
}

func TestPlainTextIsTypedWithShiftWhereTheKeyNeedsIt(t *testing.T) {
	h := newHand(t)
	h.do(t, wire.PageMessage{T: wire.Text, S: "aZ@1-?b\x00"}, wire.PageMessage{T: wire.Key, K: wire.KeyBackspace})
	check(t, h.sent(t), press('a'), shift('Z'), shift('@'), press('1'), press('-'), shift('?'),
		press('b'), press(0xff08))
}

func TestTextWithALineBreakOrATabGoesWholeIntoTheFieldAndPressesNothing(t *testing.T) {
	h := newHand(t)
	texts := []string{"one\ntwo", "one\r\ntwo", "one\rtwo", "sam@example.com\t123456"}
	for _, s := range texts {
		h.do(t, wire.PageMessage{T: wire.Text, S: s})
	}
	check(t, h.sent(t))
	if !slices.Equal(h.inserted, texts) {
		t.Fatalf("inserted %q", h.inserted)
	}
}

func TestLettersThatTheKeyboardHasAreTyped(t *testing.T) {
	h := newHand(t)
	h.do(t, wire.PageMessage{T: wire.Text, S: "aéÑB"})
	check(t, h.sent(t), press('a'), press('é'), press('Ñ'), shift('B'))
	if len(h.inserted) > 0 {
		t.Fatalf("inserted %q", h.inserted)
	}
}

func TestTextThatTheKeyboardHasNoKeyForGoesWholeIntoTheField(t *testing.T) {
	h := newHand(t)
	h.do(t, wire.PageMessage{T: wire.Text, S: "aZ@é қ\nend"})
	check(t, h.sent(t))
	if len(h.inserted) != 1 || h.inserted[0] != "aZ@é қ\nend" {
		t.Fatalf("inserted %q", h.inserted)
	}
}

func TestTextPutInWaitsForTheKeysBeforeIt(t *testing.T) {
	h := newHand(t)
	began := time.Now()
	h.do(t, wire.PageMessage{T: wire.Text, S: "a"}, wire.PageMessage{T: wire.Text, S: "ł"})
	if took := time.Since(began); took < settle || len(h.inserted) != 1 {
		t.Errorf("%q was put in after %v", h.inserted, took)
	}
}

func TestAFailureDoesNotRepeatWhatWasTyped(t *testing.T) {
	h := newHand(t)
	h.refuse = true
	err := h.in.Do(t.Context(), wire.PageMessage{T: wire.Text, S: "sқcret"})
	if err == nil || strings.Contains(err.Error(), "cret") {
		t.Fatalf("Do = %v", err)
	}
	_ = h.in.Close()
	err = h.in.Do(t.Context(), wire.PageMessage{T: wire.Text, S: "secret"})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("Do after Close = %v", err)
	}
}

func TestSizeOffersExtendedDesktopSizeBeforeAsking(t *testing.T) {
	h := newHand(t)
	got, err := h.in.Size(t.Context(), 390, 624)
	if err != nil || got != (wire.Screen{W: 500, H: 800}) {
		t.Fatalf("Size = %+v, %v", got, err)
	}
	// The page is now 800 high, so a tap below that is outside it.
	if err := h.in.Do(t.Context(), wire.PageMessage{T: wire.Tap, Y: 850}); err == nil {
		t.Error("a tap below the new page was taken")
	}
	// 1000 by (800+87)*2 = 1774.
	check(t, h.sent(t), []byte{
		2, 0, 0, 1, 0xff, 0xff, 0xfe, 0xcc,
		251, 0, 3, 232, 6, 238, 1, 0,
		0, 0, 0, 0, 0, 0, 0, 0, 3, 232, 6, 238, 0, 0, 0, 0,
	})
}

// A phone turned sideways leaves about 200 px for the picture, which must hold the whole page.
func TestAPageAsLowAsATurnedPhonesBoxIsNotCut(t *testing.T) {
	h := newHand(t)
	got, err := h.in.Size(t.Context(), 560, 170)
	if err != nil || got != (wire.Screen{W: 500, H: 152}) {
		t.Fatalf("Size = %+v, %v", got, err)
	}
}

func TestRestoreAsksForTheScreenTheBrowserStartsWith(t *testing.T) {
	h := newHand(t)
	got, err := h.in.Restore(t.Context())
	// 1000 by 1800, which is 900 px less Chrome's bars for the page.
	if err != nil || got != (wire.Screen{W: 500, H: 813}) {
		t.Fatalf("Restore = %+v, %v", got, err)
	}
	check(t, h.sent(t), []byte{
		2, 0, 0, 1, 0xff, 0xff, 0xfe, 0xcc,
		251, 0, 3, 232, 7, 8, 1, 0,
		0, 0, 0, 0, 0, 0, 0, 0, 3, 232, 7, 8, 0, 0, 0, 0,
	})
}

func TestTheScreensHandLeadsNowhereElseAndFillsNoMemory(t *testing.T) {
	var followed atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/state", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"chrome":"`+strings.Repeat("a", wire.MaxState)+`","bars":87}`)
	})
	mux.HandleFunc("/elsewhere", func(http.ResponseWriter, *http.Request) { followed.Store(true) })
	mux.Handle("/", http.RedirectHandler("/elsewhere", http.StatusTemporaryRedirect))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	in := &Input{hand: srv.URL}
	if _, err := in.bars(t.Context()); err == nil {
		t.Error("a state of any length is read")
	}
	_, err := Dial(t.Context(), srv.URL)
	if err == nil || in.insert(t.Context(), "a") == nil || followed.Load() {
		t.Error("an answer that leads elsewhere was followed")
	}
}
