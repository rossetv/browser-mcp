package site

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"browser-mcp/internal/access"
	"browser-mcp/internal/wire"
)

func get(t *testing.T, url, host string, header http.Header) (int, http.Header, string) {
	t.Helper()
	// A socket let through by mistake would otherwise be read for ever.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = header.Clone()
	if host != "" {
		req.Host = host
	}
	res, err := direct.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusSwitchingProtocols {
		return res.StatusCode, res.Header, ""
	}
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(b)
}

// upgrade is what a browser sends to open a WebSocket.
func upgrade(h http.Header) http.Header {
	h = h.Clone()
	h.Set("Connection", "Upgrade")
	h.Set("Upgrade", "websocket")
	h.Set("Sec-WebSocket-Version", "13")
	h.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString(make([]byte, 16)))
	return h
}

func TestOnlyTheOwnerGetsAnything(t *testing.T) {
	s := newStack(t)
	paths := []string{"/", "/static/app.js", "/ws", "/rfb", "/nothing"}
	for name, c := range map[string]struct{ proof, host string }{
		"no proof":            {},
		"a stranger's proof":  {proof: proof(t, "eve@example.com", access.Site)},
		"the proof for /mcp":  {proof: proof(t, owner, access.MCP)},
		"under another name":  {proof: proof(t, owner, access.Site), host: "other.example.com"},
		"a made-up assertion": {proof: "a.b.c"},
	} {
		for _, path := range paths {
			h := http.Header{"Origin": {s.url}}
			if c.proof != "" {
				h.Set(access.Header, c.proof)
			}
			status, _, body := get(t, s.url+path, c.host, upgrade(h))
			if status != http.StatusForbidden || body != "refused\n" {
				t.Errorf("%s, %s: got %d %q", name, path, status, body)
			}
		}
	}
	if slices.Contains(s.hand.seen(&s.hand.calls), "/rfb") {
		t.Error("the screen was reached for a stranger")
	}
}

func TestSocketsNeedTheSitesOwnOrigin(t *testing.T) {
	s := newStack(t)
	for _, origin := range []string{"", "https://evil.example", s.url + ".evil.example", "null"} {
		for _, path := range []string{"/ws", "/rfb"} {
			h := s.header()
			h.Del("Origin")
			if origin != "" {
				h.Set("Origin", origin)
			}
			if status, _, _ := get(t, s.url+path, "", upgrade(h)); status != http.StatusForbidden {
				t.Errorf("%s from %q: got %d", path, origin, status)
			}
		}
	}
}

func TestThePageIsServedToTheOwnerWithItsWalls(t *testing.T) {
	s := newStack(t)
	status, header, body := get(t, s.url+"/", "", s.header())
	if status != http.StatusOK || !strings.Contains(body, "/static/app.js") {
		t.Fatalf("got %d", status)
	}
	inline := regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindAllStringSubmatch(body, -1)
	if len(inline) != 1 {
		t.Fatalf("%d scripts in the page itself", len(inline))
	}
	sum := sha256.Sum256([]byte(inline[0][1]))
	policy := header.Get("Content-Security-Policy")
	for _, want := range []string{
		"default-src 'self';", "script-src 'self' 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "';",
		"frame-ancestors 'none'", "form-action 'none'",
	} {
		if !strings.Contains(policy, want) {
			t.Errorf("the policy %q lacks %q", policy, want)
		}
	}
	if header.Get("Cache-Control") != "no-store" || header.Get("Referrer-Policy") != "no-referrer" {
		t.Error("the page may be kept or named as a referrer")
	}
	if status, _, _ := get(t, s.url+"/static/app.js", "", s.header()); status != http.StatusOK {
		t.Errorf("the script: %d", status)
	}
}

func TestALinkGivesControlToTheOpenPageAndNotToARequestForIt(t *testing.T) {
	s := newStack(t)
	task, err := s.wheel.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.wheel.Passed("https://harbourstays.example/")
	ask, err := s.wheel.Ask(context.Background(), task, "harbourstays.example")
	if err != nil {
		t.Fatal(err)
	}
	if status, _, _ := get(t, s.url+"/?ask="+ask, "", s.header()); status != http.StatusOK {
		t.Fatalf("got %d", status)
	}
	if h := s.wheel.Holder(); h != wire.HolderClaude {
		t.Fatalf("a request moved control to %s", h)
	}
	s.open("phone", ask).until("control", mine)
}

func TestOnlyThePageInControlCanTouch(t *testing.T) {
	s := newStack(t)
	a := s.controlling("a")
	b := s.open("b", "")
	b.until("the first state", notMine)
	for _, m := range []wire.PageMessage{{T: wire.Tap, X: 10, Y: 10}, {T: wire.Text, S: "intruder"}, {T: wire.Close}, {T: wire.Back}, {T: wire.Give}} {
		b.send(m)
	}
	b.handled()
	b.send(wire.PageMessage{T: wire.Take})
	b.until("control", mine)
	a.until("the news", notMine)
	a.send(wire.PageMessage{T: wire.Text, S: "late"})
	a.send(wire.PageMessage{T: wire.Close})
	a.send(wire.PageMessage{T: wire.Back})
	a.send(wire.PageMessage{T: wire.Give})
	a.handled()
	b.send(wire.PageMessage{T: wire.Key, K: wire.KeyTab})
	s.eventually("the key", func() bool { return len(s.inputAfterSize()) > 0 })
	if got := s.inputAfterSize(); !slices.Equal(got, []string{"key ff09"}) {
		t.Errorf("the screen got %v", got)
	}
	if s.wheel.Holder() != wire.HolderPerson || slices.Contains(s.hand.seen(&s.hand.calls), "/close") || slices.Contains(s.hand.seen(&s.hand.calls), "/back") {
		t.Errorf("a page without control gave back, closed or went back: %v", s.hand.seen(&s.hand.calls))
	}
}

func TestThePageInControlIsToldOfAPageBeforeAndGoesBack(t *testing.T) {
	s := newStack(t)
	s.hand.set(func(st *wire.State) { st.Page = &wire.Page{URL: "https://harbourstays.example/b", Back: true} })
	b := s.open("b", "")
	a := s.open("a", "")
	a.until("the first state", first)
	a.send(wire.PageMessage{T: wire.Take})
	a.until("a page to go back to", func(m map[string]any) bool { return m["mine"] == true && m["back"] == true })
	// Whoever only watches is told nothing of it.
	b.until("the news", func(m map[string]any) bool {
		if m["back"] == true {
			t.Error("a page without control was offered Back")
		}
		return m["holder"] == "person"
	})
	a.send(wire.PageMessage{T: wire.Tap, X: 10, Y: 10})
	a.send(wire.PageMessage{T: wire.Back})
	s.eventually("the order", func() bool { return slices.Contains(s.hand.seen(&s.hand.calls), "/back") })
	// Left on the page, the pointer would have Chrome show the address of the link under it.
	s.eventually("the pointer out of the picture", func() bool { return slices.Contains(s.inputAfterSize(), "pointer 0 0,0") })
}

func TestWhatIsSentBeforeControlArrivesIsDropped(t *testing.T) {
	s := newStack(t)
	p := s.open("phone", "")
	p.until("the first state", first)
	release := s.hand.hold("/claude")
	p.send(wire.PageMessage{T: wire.Take})
	<-s.hand.arrived
	p.send(wire.PageMessage{T: wire.Text, S: "early"})
	p.handled()
	release()
	p.until("control", mine)
	p.send(wire.PageMessage{T: wire.Key, K: wire.KeyTab})
	s.eventually("the key", func() bool { return len(s.inputAfterSize()) > 0 })
	if got := s.inputAfterSize(); !slices.Equal(got, []string{"key ff09"}) {
		t.Errorf("the screen got %v", got)
	}
}

func TestWhatFollowsAHandBackDoesNotLand(t *testing.T) {
	s := newStack(t)
	p := s.controlling("phone")
	release := s.hand.hold("/state")
	p.send(wire.PageMessage{T: wire.Give})
	<-s.hand.arrived
	p.send(wire.PageMessage{T: wire.Text, S: "after"})
	p.handled()
	release()
	got := p.until("given", func(m map[string]any) bool { return m["t"] == wire.GivenType })
	if a, _ := got["address"].(map[string]any); a["site"] != "harbourstays.example" {
		t.Errorf("given %v", got)
	}
	p.send(wire.PageMessage{T: wire.Take})
	p.until("control", mine)
	p.send(wire.PageMessage{T: wire.Key, K: wire.KeyTab})
	s.eventually("the key", func() bool { return len(s.inputAfterSize()) > 0 })
	if got := s.inputAfterSize(); !slices.Equal(got, []string{"key ff09"}) {
		t.Errorf("the screen got %v", got)
	}
}

func TestADragThatStraysOffThePictureKeepsTheButtonDown(t *testing.T) {
	s := newStack(t)
	p := s.controlling("phone")
	p.send(wire.PageMessage{T: wire.Down, X: 10, Y: 10})
	p.send(wire.PageMessage{T: wire.Move, X: 10, Y: -40})
	p.send(wire.PageMessage{T: wire.Move, X: 30, Y: 10})
	p.send(wire.PageMessage{T: wire.Up, X: 30, Y: 10})
	want := []string{"pointer 0 20,194", "pointer 1 20,194", "pointer 1 60,194", "pointer 0 60,194"}
	s.eventually("the drag", func() bool { return len(s.inputAfterSize()) >= len(want) })
	if got := s.inputAfterSize(); !slices.Equal(got, want) {
		t.Errorf("the screen got %v", got)
	}
}

func TestALostPageLetsTheButtonGoAndKeepsControl(t *testing.T) {
	s := newStack(t)
	p := s.controlling("phone")
	p.send(wire.PageMessage{T: wire.Down, X: 10, Y: 10})
	s.eventually("the press", func() bool { return len(s.inputAfterSize()) == 2 })
	_ = p.ws.CloseNow()
	s.eventually("the release", func() bool { return len(s.inputAfterSize()) == 3 && s.inputAfterSize()[2] == "pointer 0 20,194" })
	if h := s.wheel.Holder(); h != wire.HolderPerson {
		t.Errorf("a lost page moved control to %s", h)
	}
}

func TestSocketsEndWhenTheProofRunsOut(t *testing.T) {
	s := newStack(t)
	p := s.controlling("phone")
	picture := s.socket("/rfb", &websocket.DialOptions{HTTPHeader: s.header()})
	if _, _, err := picture.Read(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.clock.advance(25 * time.Hour)
	p.closed()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := picture.Read(ctx); err == nil || ctx.Err() != nil {
		t.Error("the picture lives on")
	}
}

// The socket's end may lag behind the proof's, so each message is judged too.
func TestNothingCountsOnceTheProofHasRunOut(t *testing.T) {
	s := newStack(t)
	p := s.controlling("phone")
	s.clock.jump(25 * time.Hour)
	p.send(wire.PageMessage{T: wire.Text, S: "late"})
	p.send(wire.PageMessage{T: wire.Give})
	p.handled()
	s.clock.jump(-25 * time.Hour)
	p.send(wire.PageMessage{T: wire.Key, K: wire.KeyTab})
	s.eventually("the key", func() bool { return len(s.inputAfterSize()) > 0 })
	if got := s.inputAfterSize(); !slices.Equal(got, []string{"key ff09"}) {
		t.Errorf("the screen got %v", got)
	}
}

func TestLockingClosesThePictureAndKeepsItClosed(t *testing.T) {
	s := newStack(t)
	p := s.open("phone", "")
	p.until("the first state", first)
	picture := s.socket("/rfb", &websocket.DialOptions{HTTPHeader: s.header()})
	if _, _, err := picture.Read(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.send(wire.PageMessage{T: wire.Lock})
	p.until("locked", func(m map[string]any) bool { return m["holder"] == "locked" })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := picture.Read(ctx); err == nil || ctx.Err() != nil {
		t.Error("the picture stayed open")
	}
	if status, _, _ := get(t, s.url+"/rfb", "", upgrade(s.header())); status != http.StatusForbidden {
		t.Errorf("a locked browser's picture: %d", status)
	}
	// An unlock still queued when the proof runs out does nothing.
	old := &client{ctx: context.Background(), page: "phone", until: s.clock.Now()}
	s.site.carryOut(old, message{PageMessage: wire.PageMessage{T: wire.Unlock}})
	if s.wheel.Holder() != wire.HolderLocked {
		t.Fatal("unlocked without a proof")
	}
	p.send(wire.PageMessage{T: wire.Unlock})
	p.until("unlocked", func(m map[string]any) bool { return m["holder"] == "claude" })
}

// The page tells a new failure from the last one by the false in between.
func TestAFailedTakeIsToldAndSoIsTheNextAttempt(t *testing.T) {
	s := newStack(t)
	p := s.open("phone", "")
	p.until("the first state", first)
	s.hand.fail("/claude", true)
	failed := func(m map[string]any) bool { return m["failed"] == true }
	p.send(wire.PageMessage{T: wire.Take})
	p.until("the failure", failed)
	s.hand.fail("/claude", false)
	release := s.hand.hold("/claude")
	p.send(wire.PageMessage{T: wire.Take})
	<-s.hand.arrived
	p.until("the attempt", func(m map[string]any) bool { return m["failed"] == false })
	release()
	p.until("control", mine)
}

func TestWhatThePageIsTold(t *testing.T) {
	s := newStack(t)
	s.hand.set(func(w *wire.State) {
		w.Focused = &wire.Focused{Kind: wire.KindPassword}
		w.Checked = s.clock.Now().Add(-8 * 24 * time.Hour)
	})
	s.setWhere("https://www.example.com:8443/a", true)
	p := s.open("phone", "")
	m := p.until("the address", func(m map[string]any) bool { return m["clean"] == true && m["outdated"] == true })
	a, _ := m["address"].(map[string]any)
	if a["before"] != "www." || a["site"] != "example.com" || a["after"] != ":8443" {
		t.Errorf("Claude's address: %v", a)
	}
	if m["focused"] != nil {
		t.Error("a page without control was told of the field")
	}

	// drive not connected: the page in front stands for it.
	s.setWhere("", false)
	s.clock.advance(time.Second)
	p.until("the page in front", func(m map[string]any) bool {
		a, _ := m["address"].(map[string]any)
		return a["site"] == "harbourstays.example" && m["clean"] == false
	})
	s.hand.set(func(w *wire.State) { w.Page = &wire.Page{URL: "chrome://newtab/"} })
	p.until("an empty tab", func(m map[string]any) bool {
		a, _ := m["address"].(map[string]any)
		return a["site"] == "chrome:"
	})
	s.hand.set(func(w *wire.State) { w.Page = nil })
	p.until("no page known", func(m map[string]any) bool { return m["address"] == nil })

	p.send(wire.PageMessage{T: wire.Take})
	m = p.until("control", mine)
	if f, _ := m["focused"].(map[string]any); f["kind"] != "password" {
		t.Errorf("the field: %v", m["focused"])
	}
}

func TestAnAddressIsCalledSecureOnlyWhileItsPageIsShown(t *testing.T) {
	s := newStack(t)
	const front = "https://harbourstays.example/"
	secure := func(want bool) func(map[string]any) bool {
		return func(m map[string]any) bool {
			a, _ := m["address"].(map[string]any)
			return a != nil && a["secure"] == want
		}
	}
	shows := func(loaded bool) {
		s.hand.set(func(w *wire.State) { w.Page = &wire.Page{URL: front, Loaded: loaded} })
	}
	p := s.open("phone", "")
	s.setWhere(front, false)
	shows(true)
	p.until("Claude's page", secure(true))
	shows(false)
	p.until("an error page while Claude has control", secure(false))
	// The page in front says nothing of the clean window.
	s.setWhere("https://bayrooms.example/", true)
	s.clock.advance(time.Second)
	p.until("the clean window", secure(true))

	p.send(wire.PageMessage{T: wire.Take})
	p.until("an error page while they have control", func(m map[string]any) bool { return mine(m) && secure(false)(m) })
	shows(true)
	p.until("their page", secure(true))
}

func TestAQuietPageStillHearsFromTheGate(t *testing.T) {
	s := newStack(t)
	p := s.open("phone", "")
	p.until("the screen", func(m map[string]any) bool { return m["screen"].(map[string]any)["w"] == 500.0 })
	s.clock.advance(11 * time.Second)
	p.until("the state again", first)
	for {
		s.clock.advance(20 * time.Second)
		select {
		case <-p.pings:
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestWhatArrivesIsAnsweredAtOnceAndByItsNumberAlone(t *testing.T) {
	s := newStack(t)
	p := s.dial()
	ack := func(n float64) {
		t.Helper()
		m := p.until("the answer", func(m map[string]any) bool { return m["t"] == wire.AckType })
		if len(m) != 2 || m["n"] != n {
			t.Errorf("the answer to %v is %v", n, m)
		}
	}
	p.send(wire.PageMessage{T: wire.Hello, Page: "phone", W: 390, H: 700, N: 1})
	ack(1)
	p.until("the first state", first)
	// While control changes hands, which takes a while.
	release := s.hand.hold("/claude")
	p.send(wire.PageMessage{T: wire.Take, N: 2})
	<-s.hand.arrived
	ack(2)
	p.send(wire.PageMessage{T: wire.Text, S: "early", N: 3})
	ack(3)
	release()
}

func TestTheScreenTakesTheShapeOfThePageInControl(t *testing.T) {
	s := newStack(t)
	sizes := func() []string {
		return slices.DeleteFunc(s.hand.seen(&s.hand.input), func(l string) bool { return !strings.HasPrefix(l, "size") })
	}
	s.controlling("a")
	b := s.openSized("b", 600, 900)
	b.until("the first state", first)
	// (700/390*500 = 897 px of page, 87 of Chrome's bars) x 2
	if got := sizes(); !slices.Equal(slices.Compact(got), []string{"size 1000x1968"}) {
		t.Errorf("sizes while another page has control: %v", got)
	}
	b.send(wire.PageMessage{T: wire.Take})
	b.until("control", mine)
	s.eventually("the size of the page that took control", func() bool { return slices.Contains(sizes(), "size 1000x1674") })
}

func TestATurnedPhoneReshapesTheScreenOnlyUnderThePageInControl(t *testing.T) {
	s := newStack(t)
	turned := func(size string) bool { return slices.Contains(s.hand.seen(&s.hand.input), size) }
	a := s.controlling("a")
	b := s.openSized("b", 600, 900)
	b.until("the first state", first)
	// b has no control: its box is kept, and the screen left alone.
	b.send(wire.PageMessage{T: "size", W: 900, H: 600, N: 2})
	a.send(wire.PageMessage{T: "size", W: 560, H: 336})
	// (336/560*500 = 300 px of page, 87 of Chrome's bars) x 2
	s.eventually("the screen to turn", func() bool { return turned("size 1000x774") })
	a.until("the new screen", func(m map[string]any) bool { return m["screen"].(map[string]any)["h"] == 300.0 })
	if turned("size 1000x840") {
		t.Error("a page without control reshaped the screen")
	}
}

func TestChromeIsRestartedForANewerOneOnlyWhenNobodyUsesIt(t *testing.T) {
	s := newStack(t)
	restarted := func() bool { return slices.Contains(s.hand.seen(&s.hand.calls), "/restart") }
	p := s.controlling("phone")
	p.send(wire.PageMessage{T: wire.Tap, X: 1, Y: 1})
	s.eventually("the tap", func() bool { return len(s.inputAfterSize()) > 0 })
	s.hand.set(func(w *wire.State) { w.Newest = "2" })
	s.eventually("the news", func() bool {
		s.site.mu.Lock()
		defer s.site.mu.Unlock()
		return s.site.browser.Newest == "2"
	})
	s.site.update(context.Background())
	if restarted() {
		t.Fatal("restarted under the person's hands")
	}
	s.clock.jump(2 * time.Hour)
	// Run's own minute.
	s.eventually("the restart", func() bool {
		s.clock.advance(time.Minute)
		return restarted()
	})
}

func TestAHandBackAddsOnlyWhatThePageShowed(t *testing.T) {
	s := newStack(t)
	p := s.controlling("phone")
	// The site moved between the last state and the press.
	s.hand.set(func(st *wire.State) { st.Page = &wire.Page{URL: "https://bayrooms.example/", Loaded: true} })
	p.sendRaw(`{"t":"give","adds":["harbourstays.example"]}`)
	p.until("given", func(m map[string]any) bool { return m["t"] == wire.GivenType })
	if s.wheel.Added("bayrooms.example") {
		t.Error("a site the page never showed was added")
	}
}

func TestAHandBackOrUnlockThatFailsIsTold(t *testing.T) {
	s := newStack(t)
	p := s.controlling("phone")
	failed := func(m map[string]any) bool { return m["failed"] == true }
	s.hand.fail("/claude", true)
	p.send(wire.PageMessage{T: wire.Give})
	p.until("the failure", failed)
	s.hand.fail("/claude", false)
	p.send(wire.PageMessage{T: wire.Give})
	p.until("given", func(m map[string]any) bool { return m["t"] == wire.GivenType })
	p.send(wire.PageMessage{T: wire.Lock})
	p.until("locked", func(m map[string]any) bool { return m["holder"] == "locked" })
	s.hand.fail("/claude", true)
	p.send(wire.PageMessage{T: wire.Unlock})
	p.until("the failure", func(m map[string]any) bool { return failed(m) && m["holder"] == "locked" })
}

func (s *stack) sizes() []string {
	return slices.DeleteFunc(s.hand.seen(&s.hand.input), func(l string) bool { return !strings.HasPrefix(l, "size") })
}

// handedBack gives control on p back and waits for the gate to say that it did.
func handedBack(p *page) {
	p.s.t.Helper()
	p.send(wire.PageMessage{T: wire.Give})
	p.until("given", func(m map[string]any) bool { return m["t"] == wire.GivenType })
}

func TestAHandBackFromALowScreenSetsTheScreenBack(t *testing.T) {
	s := newStack(t)
	a := s.controlling("a")
	a.send(wire.PageMessage{T: "size", W: 560, H: 280})
	s.eventually("the low screen", func() bool { return slices.Contains(s.sizes(), "size 1000x674") })
	watcher := s.open("b", "")
	handedBack(a)
	s.eventually("the screen the browser starts with", func() bool { return slices.Contains(s.sizes(), "size 1000x1800") })
	watcher.until("the new shape", func(m map[string]any) bool {
		return m["holder"] == string(wire.HolderClaude) && m["screen"].(map[string]any)["h"] == 813.0
	})
}

func TestAHandBackFromAnUprightScreenLeavesItAsItIs(t *testing.T) {
	s := newStack(t)
	handedBack(s.controlling("a"))
	if slices.Contains(s.sizes(), "size 1000x1800") {
		t.Errorf("the screen got %v", s.sizes())
	}
}

func TestAHandBackGoesThroughWhenTheScreenCannotBeSetBack(t *testing.T) {
	s := newStack(t)
	a := s.controlling("a")
	a.send(wire.PageMessage{T: "size", W: 560, H: 280})
	s.eventually("the low screen", func() bool { return slices.Contains(s.sizes(), "size 1000x674") })
	s.hand.fail("/rfb", true)
	handedBack(a)
}

func TestAPageThatOnlyWatchesDoesNotMakeClaudesScreenLow(t *testing.T) {
	s := newStack(t)
	p := s.openSized("a", 390, 700)
	p.until("the first state", first)
	s.eventually("the page's own shape", func() bool { return len(s.sizes()) > 0 })
	p.send(wire.PageMessage{T: "size", W: 560, H: 280, N: 2})
	// Taken in order, so once this one has shaped the screen the one before it has had its turn.
	p.send(wire.PageMessage{T: "size", W: 500, H: 600, N: 3})
	s.eventually("the upright shape", func() bool { return slices.Contains(s.sizes(), "size 1000x1374") })
	if slices.Contains(s.sizes(), "size 1000x674") {
		t.Errorf("the screen got %v", s.sizes())
	}
}

func TestClaudesPageThatDidNotLoadIsShownByTheAddressAskedFor(t *testing.T) {
	s := newStack(t)
	s.hand.set(func(w *wire.State) { w.Page = &wire.Page{URL: "https://harbourstays.example/"} })
	s.setWhere("chrome-error://chromewebdata/", false)
	p := s.open("phone", "")
	p.until("the address asked for", func(m map[string]any) bool {
		a, _ := m["address"].(map[string]any)
		return a["site"] == "harbourstays.example" && a["secure"] == false
	})
}

func TestATabThatClaudeOpenedAnAddressInIsNoSecondPage(t *testing.T) {
	s := newStack(t)
	p := s.controlling("phone")
	shows := func(target string) {
		s.hand.set(func(w *wire.State) { w.Page = &wire.Page{URL: front, Popup: true, Target: target, Loaded: true} })
	}
	popup := func(is bool) func(map[string]any) bool {
		return func(m map[string]any) bool { return m["popup"] == is }
	}
	shows("opened by a page")
	p.until("a second page", popup(true))
	s.mu.Lock()
	s.opened = "gone on in"
	s.mu.Unlock()
	shows("gone on in")
	p.until("no second page", popup(false))
}

func TestTheBarFollowsClaudeAtOnce(t *testing.T) {
	s := newStack(t)
	s.setWhere("https://harbourstays.example/", true)
	p := s.open("phone", "")
	at := func(site string) func(map[string]any) bool {
		return func(m map[string]any) bool {
			a, _ := m["address"].(map[string]any)
			return a["site"] == site
		}
	}
	p.until("the first page", at("harbourstays.example"))
	s.setWhere("https://bayrooms.example/", true)
	s.clock.advance(100 * time.Millisecond)
	p.until("the next one", at("bayrooms.example"))
}

func TestWhileClaudeHasControlTheAddressIsThatOfThePageShown(t *testing.T) {
	s := newStack(t)
	// A page has opened a tab by itself, and Claude's own is behind it.
	s.setWhere("https://bayrooms.example/", false)
	shows := func(page *wire.Page) { s.hand.set(func(w *wire.State) { w.Page = page }) }
	at := func(site string, secure bool) func(map[string]any) bool {
		return func(m map[string]any) bool {
			a, _ := m["address"].(map[string]any)
			return a != nil && a["site"] == site && a["secure"] == secure
		}
	}
	shows(&wire.Page{URL: "https://harbourstays.example/", Loaded: true})
	p := s.open("phone", "")
	p.until("the page in front", at("harbourstays.example", true))
	shows(&wire.Page{URL: "about:blank", Loaded: true})
	p.until("an empty tab", at("about:blank", false))
	shows(nil)
	p.until("Claude's page, with no page known to be in front", at("bayrooms.example", false))
}

func TestAPageWakesChromeAndIsToldMeanwhile(t *testing.T) {
	s := newStack(t)
	there := *s.hand.state.Page
	s.hand.set(func(w *wire.State) { *w = wire.State{Chrome: wire.ChromeAsleep} })
	release := s.hand.hold("/wake")
	defer release()

	p := s.open("phone", "")

	p.until("that Chrome is not there yet", func(m map[string]any) bool { return m["chrome"] == string(wire.ChromeAsleep) })
	<-s.hand.arrived
	release()
	s.hand.set(func(w *wire.State) { w.Chrome, w.Page = wire.ChromeUp, &there })
	p.until("Chrome", func(m map[string]any) bool { return m["chrome"] == string(wire.ChromeUp) })
	s.eventually("the screen in the page's shape", func() bool { return len(s.hand.seen(&s.hand.input)) > 0 })
}
