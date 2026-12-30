package site

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"browser-mcp/internal/view"
	"browser-mcp/internal/wire"
)

const (
	resend       = 10 * time.Second
	look         = 100 * time.Millisecond // how often Claude's page is looked at
	writeLimit   = 10 * time.Second
	outdatedFrom = 7 * 24 * time.Hour
	maxMessage   = 256 << 10 // a long paste, as hand takes it
	maxPageID    = 64
	resized      = "size"          // a page's message: its picture's box has a new shape
	restoreLimit = 2 * time.Second // a hand-back waits no longer for the screen
)

// message is a page's message. Adds goes with give: the sites the page was last
// told a hand-back would add.
type message struct {
	wire.PageMessage
	Adds []string `json:"adds"`
}

// client is one connection of a page's messages.
type client struct {
	ws    *websocket.Conn
	ctx   context.Context
	page  string
	box   [2]int // the picture's box its hello gave
	until time.Time

	mu   sync.Mutex // held over a write, and what decides it
	last []byte
	sent time.Time
}

func (s *Site) messages(w http.ResponseWriter, r *http.Request) {
	ws, ctx, cancel, until, ok := s.socket(w, r)
	if !ok {
		return
	}
	defer cancel()
	ws.SetReadLimit(maxMessage)

	var hello message
	if !read(ctx, ws, &hello) || hello.T != wire.Hello || hello.Page == "" || len(hello.Page) > maxPageID {
		return
	}
	c := &client{ws: ws, ctx: ctx, page: hello.Page, box: [2]int{hello.W, hello.H}, until: until}
	c.answer(hello)

	// The messages are carried out apart from the reading, which must go on for
	// the pings to be answered while control changes hands.
	queue := make(chan message, 256)
	done := make(chan struct{})
	ready := make(chan struct{})
	go func() {
		defer close(done)
		s.hello(c, hello, ready)
		for {
			select {
			case m := <-queue:
				s.carryOut(c, m)
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		// A link takes control, which takes a while: the page is told meanwhile.
		if hello.Ask == "" {
			select {
			case <-ready:
			case <-ctx.Done():
				return
			}
		}
		s.tell(c)
	}()

	for {
		var m message
		if !read(ctx, ws, &m) {
			break
		}
		c.answer(m)
		// What a page sent without control stays without it, whatever comes next.
		if needsControl(m.T) && !s.allowed(c) {
			continue
		}
		select {
		case queue <- m:
		case <-ctx.Done():
		}
	}
	cancel()
	<-done
	s.Wheel.Gone(c.page)
	s.release(c)
}

func read(ctx context.Context, ws *websocket.Conn, m *message) bool {
	_, b, err := ws.Read(ctx)
	return err == nil && json.Unmarshal(b, m) == nil
}

func needsControl(t string) bool {
	switch t {
	case wire.Give, wire.Close, wire.Back, wire.Tap, wire.Scroll, wire.Down, wire.Move, wire.Up, wire.Text, wire.Key, wire.Lift:
		return true
	}
	return false
}

// live says the connection is there and the proof still holds.
func (s *Site) live(c *client) bool { return c.ctx.Err() == nil && s.now().Before(c.until) }

func (s *Site) allowed(c *client) bool { return s.live(c) && s.Wheel.Mine(c.page) }

// hello takes control if the page came by a live link, and sets the screen.
func (s *Site) hello(c *client, m message, ready chan<- struct{}) {
	// Gone follows whatever happens here.
	if err := s.Wheel.Hello(c.ctx, c.page, m.Ask); err != nil {
		s.Log.Warn("a link did not give control")
	}
	s.reshape(c)
	close(ready) // the page shows that Chrome starts
	if err := s.Wheel.Wake(c.ctx); err != nil {
		s.Log.Warn("Chrome could not be started for the page")
	}
}

// reshape fits the screen to the page's box, unless the browser is locked or
// another page has control.
func (s *Site) reshape(c *client) {
	v := s.Wheel.View(c.page, nil)
	if v.Holder == wire.HolderLocked || (v.Holder == wire.HolderPerson && !v.Mine) {
		return
	}
	s.ctl.Lock()
	defer s.ctl.Unlock()
	s.fit(c)
}

// fit sets the screen to the page's box, if it gave one; ctl is held.
func (s *Site) fit(c *client) {
	if c.box[0] > 0 && c.box[1] > 0 {
		s.box = c.box
		s.size(c.ctx)
	}
}

// low says that a screen, or the one a box asks for, is wider than it is high:
// at 500 px wide, too low to leave to Claude.
func low(w, h int) bool { return h < w }

// size sets the screen from the box; ctl is held.
func (s *Site) size(ctx context.Context) {
	// A page that only watches does not make Claude's screen low.
	if s.Wheel.Holder() == wire.HolderClaude && low(s.box[0], s.box[1]) {
		s.unsized = false
		return
	}
	s.mu.Lock()
	asleep := s.browser.Chrome == wire.ChromeAsleep
	s.mu.Unlock()
	if asleep {
		s.unsized = true
		return
	}
	ctx, cancel := context.WithTimeout(ctx, writeLimit)
	defer cancel()
	err := s.dial(ctx)
	var screen wire.Screen
	if err == nil {
		screen, err = s.input.Size(ctx, s.box[0], s.box[1])
	}
	// Chrome may still be starting: the next state with a page asks again.
	s.unsized = err != nil
	if err != nil {
		if !errors.Is(err, view.ErrNotReady) {
			s.Log.Warn("the screen could not be set")
			s.drop()
		}
		return
	}
	s.mu.Lock()
	s.screen = screen
	s.mu.Unlock()
}

// restore gives Claude back the screen the browser starts with, if the person
// left a low one. The wheel calls it in a change of control, so it takes no ctl,
// which a hand-back holds meanwhile, and uses a connection of its own.
func (s *Site) restore(ctx context.Context) {
	s.mu.Lock()
	was := s.screen
	s.mu.Unlock()
	if !low(was.W, was.H) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, restoreLimit)
	defer cancel()
	var screen wire.Screen
	input, err := view.Dial(ctx, s.Hand.Base())
	if err == nil {
		defer func() { _ = input.Close() }()
		screen, err = input.Restore(ctx)
	}
	if err != nil {
		s.Log.Warn("the screen could not be set back")
		return
	}
	s.mu.Lock()
	s.screen = screen
	s.mu.Unlock()
}

func (s *Site) dial(ctx context.Context) error {
	if s.input != nil {
		return nil
	}
	input, err := view.Dial(ctx, s.Hand.Base())
	if err != nil {
		return err
	}
	s.input = input
	return nil
}

// drop closes the input, which lets go of a button that is held; ctl is held.
func (s *Site) drop() {
	if s.input != nil {
		_ = s.input.Close()
		s.input, s.typist = nil, nil
	}
}

// release drops the input if it last carried c's touches.
func (s *Site) release(c *client) {
	s.ctl.Lock()
	defer s.ctl.Unlock()
	if s.typist == c {
		s.drop()
	}
}

func (s *Site) carryOut(c *client, m message) {
	if !s.live(c) {
		return
	}
	switch m.T {
	case wire.Take:
		s.take(c, m.URL)
	case wire.Lock:
		s.attempt(c, func() error { return s.Wheel.Lock(c.ctx) })
	case wire.Unlock:
		if err := s.Wheel.Unlock(c.ctx); err != nil {
			s.Log.Warn("the browser was not unlocked")
		}
	case wire.Give:
		s.give(c, m.Adds)
	case resized:
		c.box = [2]int{m.W, m.H}
		s.reshape(c)
		s.send(c, false)
	case wire.Close, wire.Back, wire.Tap, wire.Scroll, wire.Down, wire.Move, wire.Up, wire.Text, wire.Key, wire.Lift:
		s.touch(c, m.PageMessage)
	}
}

func (s *Site) take(c *client, address string) {
	s.ctl.Lock()
	// Another page's held button must not outlive its control.
	if s.typist != c {
		s.drop()
	}
	take := func() error { return s.Wheel.Take(c.ctx, c.page, address) }
	// Between pages it is instant, and no touch may come between. The page in
	// control may open an address, which is not.
	between := s.Wheel.Holder() == wire.HolderPerson && (address == "" || !s.Wheel.Mine(c.page))
	if !between {
		s.ctl.Unlock()
	}
	s.attempt(c, take)
	if !between {
		s.ctl.Lock()
	}
	defer s.ctl.Unlock()
	if s.Wheel.Mine(c.page) {
		s.fit(c)
		s.send(c, false)
	}
}

// attempt runs a take or a lock. The page is first told that nothing has failed
// now, so that it can tell a new failure from the last.
func (s *Site) attempt(c *client, do func() error) {
	s.mu.Lock()
	s.trying++
	s.mu.Unlock()
	s.send(c, true)
	err := do()
	s.mu.Lock()
	s.trying--
	s.mu.Unlock()
	if err != nil {
		s.Log.Warn("a change of control did not work")
	}
	s.send(c, false)
}

func (s *Site) touch(c *client, m wire.PageMessage) {
	s.ctl.Lock()
	defer s.ctl.Unlock()
	if !s.allowed(c) {
		return
	}
	s.Wheel.Touch()
	ctx, cancel := context.WithTimeout(c.ctx, writeLimit)
	defer cancel()
	switch m.T {
	case wire.Close:
		if err := s.Hand.ClosePage(ctx); err != nil {
			s.Log.Warn("the page was not closed")
		}
		return
	case wire.Back:
		// Only a touch leaves the pointer on the page, so with no screen dialled it is nowhere to move from.
		if s.input != nil && s.input.Do(ctx, m) != nil {
			s.drop()
		}
		if err := s.Hand.Back(ctx); err != nil {
			s.Log.Warn("there was no going back")
		}
		return
	}
	if s.typist != c {
		s.drop()
	}
	err := s.dial(ctx)
	if err == nil {
		s.typist = c
		err = s.input.Do(ctx, m)
	}
	// A move that fails, as one that strays off the picture does, must not let
	// the button go. A dead connection shows at the next message that is not one.
	if err != nil && m.T != wire.Move && !errors.Is(err, view.ErrNotReady) {
		s.Log.Warn("a touch did not work")
		s.drop()
	}
}

func (s *Site) give(c *client, shown []string) {
	s.ctl.Lock()
	defer s.ctl.Unlock()
	if !s.allowed(c) {
		return
	}
	var left *wire.Address
	ctx, cancel := context.WithTimeout(c.ctx, writeLimit)
	defer cancel()
	if state, err := s.Hand.State(ctx); err == nil && state.Page != nil {
		left = inFront(state.Page)
	}
	s.drop()
	if err := s.Wheel.GiveShown(c.ctx, c.page, shown); err != nil {
		s.Log.Warn("control was not handed back")
		// The page has switched its button off until it hears.
		s.send(c, true)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if s.live(c) {
		c.write(wire.Given{T: wire.GivenType, Address: left})
	}
}

// tell sends the page the state at each change, and again when there has been
// none for a while.
func (s *Site) tell(c *client) {
	tick, stop := s.every(look)
	defer stop()
	for {
		changed, moved := s.Wheel.Changed(), s.watch()
		s.send(c, false)
		select {
		case <-changed:
		case <-moved:
		case <-tick:
		case <-c.ctx.Done():
			return
		}
	}
}

// send writes the state if it differs from the last one written, if that is
// old, or if always is set.
func (s *Site) send(c *client, always bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !s.live(c) {
		return
	}
	b, err := json.Marshal(s.stateFor(c.page))
	if err != nil {
		return
	}
	if !always && bytes.Equal(b, c.last) && s.now().Sub(c.sent) < resend {
		return
	}
	c.last, c.sent = b, s.now()
	c.writeBytes(b)
}

// answer says that m arrived, whatever comes of it.
func (c *client) answer(m message) {
	if m.N > 0 {
		c.write(wire.Ack{T: wire.AckType, N: m.N})
	}
}

func (c *client) write(v any) {
	if b, err := json.Marshal(v); err == nil {
		c.writeBytes(b)
	}
}

func (c *client) writeBytes(b []byte) {
	ctx, cancel := context.WithTimeout(c.ctx, writeLimit)
	defer cancel()
	_ = c.ws.Write(ctx, websocket.MessageText, b)
}

// inFront is the address of the page in front, called secure only while Chrome
// shows that page, and not an error page of its own.
func inFront(p *wire.Page) *wire.Address {
	a := view.Address(p.URL)
	if a != nil {
		a.Secure = a.Secure && p.Loaded
	}
	return a
}

func (s *Site) stateFor(page string) wire.PageState {
	s.mu.Lock()
	browser, screen, trying := s.browser, s.screen, s.trying
	s.mu.Unlock()
	v := s.Wheel.View(page, browser.Page)
	m := wire.PageState{
		T: wire.StateType, Holder: v.Holder, Mine: v.Mine, Failed: v.Failed && trying == 0,
		Chrome: browser.Chrome, Adds: v.Adds, Bars: browser.Bars, Screen: screen,
		Outdated: !browser.Checked.IsZero() && s.now().Sub(browser.Checked) > outdatedFrom,
	}
	if v.Mine {
		m.Focused = browser.Focused
	}
	var front string
	if browser.Page != nil {
		front = browser.Page.URL
		m.Popup = browser.Page.Popup && !s.Drive.Opened(browser.Page.Target)
	}
	switch v.Holder {
	case wire.HolderPerson:
		if front != "" {
			m.Address = inFront(browser.Page)
			m.Back = v.Mine && browser.Page.Back
		}
	case wire.HolderClaude:
		claudes, clean := s.Drive.Front()
		// Of the clean window Chrome says nothing, and of its own it knows best.
		if !clean {
			claudes.Loaded = false
			if front != "" {
				claudes = *browser.Page
			}
		}
		if claudes.URL != "" {
			m.Address, m.Clean = inFront(&claudes), clean
		}
	}
	return m
}
