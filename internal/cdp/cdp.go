// Package cdp is a small client for Chrome's DevTools protocol.
//
// Sites notice automation by what the Runtime, Console and Network domains do to
// a page, so Call refuses them. Every page, pop-up and frame of another site gets
// a Session of its own, and a new one does not run until it is set up.
package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"browser-mcp/internal/wire"
)

var (
	// ErrClosed ends every call once the connection is gone, whoever ended it.
	ErrClosed = errors.New("cdp: connection closed")
	// ErrDetached ends the calls on a session whose target is gone.
	ErrDetached = errors.New("cdp: target detached")
	// ErrCrashed ends the calls that a crashed target would never answer.
	ErrCrashed = errors.New("cdp: target crashed")
	// ErrRefused is the answer to a method this client never sends.
	ErrRefused = errors.New("cdp: method refused")
	// ErrTooLarge is the answer in place of one that would not fit in memory.
	ErrTooLarge = errors.New("cdp: answer too large")
)

// Error is an error that Chrome answered with.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("cdp: %s (%d)", e.Message, e.Code) }

// Event is something Chrome reports.
type Event struct {
	Session *Session
	Method  string
	Params  json.RawMessage
}

// Options is what the caller does with targets and events.
type Options struct {
	// Setup prepares a session before its target runs. Where it fails, a new
	// page is closed; any other target runs on, without a session.
	Setup func(ctx context.Context, s *Session) error
	// Events is called with each event, one at a time and in Chrome's order. It
	// may make calls. A caller more than maxQueued events behind loses the
	// connection, so that none is dropped unnoticed.
	Events func(Event)
}

// TargetInfo describes a target.
type TargetInfo struct {
	TargetID         string `json:"targetId"`
	Type             string `json:"type"`
	Title            string `json:"title"`
	URL              string `json:"url"`
	OpenerID         string `json:"openerId"`
	BrowserContextID string `json:"browserContextId"`
}

// Session is where calls go: the browser itself, or one attached target.
type Session struct {
	// Target is as it was at the time of attaching. It is empty for the browser.
	Target TargetInfo
	// Waiting says the target does not run until it is set up. One that was
	// already running may answer only what Chrome itself can, as with a dialog
	// open, so Setup must not count on more.
	Waiting bool
	// Empty says the page had no process when it was attached to: Chrome has brought
	// it back and not loaded it, or it had crashed. It answers only what Chrome
	// itself can, until it loads.
	Empty bool

	c      *Conn
	id     string
	parent *Session
	gone   chan struct{} // closed when the target is detached
	ready  chan struct{} // closed when setup is over
	// crashed is closed while the target has no process, and replaced once a load
	// gave it another. c.mu guards the field.
	crashed chan struct{}
	// asked is while Chrome is asked for Empty. c.mu guards it.
	asked bool
}

// Gone is closed when the target is detached, as when a page has closed.
func (s *Session) Gone() <-chan struct{} { return s.gone }

// Crashed says the target crashed, and has not loaded a page since.
func (s *Session) Crashed() bool {
	select {
	case <-s.crash():
		return true
	default:
		return false
	}
}

func (s *Session) crash() chan struct{} {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	return s.crashed
}

// setCrashed notes that a target crashed, or that it runs again.
func (s *Session) setCrashed(is bool) {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	was := false
	select {
	case <-s.crashed:
		was = true
	default:
	}
	switch {
	case is && !was:
		close(s.crashed)
	case was && !is:
		s.crashed = make(chan struct{})
	}
}

// Conn is a connection to Chrome.
type Conn struct {
	ws      *websocket.Conn
	opts    Options
	ctx     context.Context // ends with the connection
	cancel  context.CancelFunc
	browser *Session
	events  chan Event

	mu       sync.Mutex
	err      error
	nextID   int
	pending  map[int]chan message
	sessions map[string]*Session
	held     int // new pages that are still being set up
	failed   map[string]error
	changed  chan struct{} // closed and replaced when sessions or held change
}

type message struct {
	ID        int             `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *Error          `json:"error,omitempty"`
	tooLarge  bool
}

const (
	maxQueued    = 10_000
	maxMessage   = 32 << 20
	setupTimeout = 30 * time.Second
	// answerWait is how long a running target is waited for.
	answerWait = 2 * time.Second
)

// Dial connects to a DevTools WebSocket and attaches to every page there is and
// every one to come. It returns once those there are have been set up, but does
// not wait for frames, as a stranger's may never answer. It sends no Origin header.
func Dial(ctx context.Context, url string, opts Options) (*Conn, error) {
	ws, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: wire.ToHand}) //nolint:bodyclose // the library closes it
	if err != nil {
		return nil, fmt.Errorf("cdp: %w", err)
	}
	ws.SetReadLimit(-1) // receive has its own
	c := &Conn{
		ws:       ws,
		opts:     opts,
		events:   make(chan Event, maxQueued),
		pending:  map[int]chan message{},
		sessions: map[string]*Session{},
		failed:   map[string]error{},
		changed:  make(chan struct{}),
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	c.browser = &Session{c: c, crashed: make(chan struct{})}
	go c.read()
	go c.dispatch()

	err = c.browser.autoAttach(ctx)
	if err == nil {
		err = c.settle(ctx)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// Browser is the session of the browser itself.
func (c *Conn) Browser() *Session { return c.browser }

// Done is closed when the connection is gone.
func (c *Conn) Done() <-chan struct{} { return c.ctx.Done() }

// Close ends the connection and every call in flight.
func (c *Conn) Close() { c.fail(errors.New("closed here")) }

// Session waits until the target is attached and set up.
func (c *Conn) Session(ctx context.Context, targetID string) (*Session, error) {
	for {
		c.mu.Lock()
		var found *Session
		for _, s := range c.sessions {
			if s.Target.TargetID == targetID {
				found = s
			}
		}
		failed, changed := c.failed[targetID], c.changed
		c.mu.Unlock()
		// A page whose setup failed is closed, so it may have no session left.
		if failed != nil {
			return nil, fmt.Errorf("cdp: setting up the target: %w", failed)
		}
		if found != nil {
			select {
			case <-found.ready:
				return found, nil
			default:
			}
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.ctx.Done():
			return nil, c.closedErr()
		}
	}
}

// Keep forgets the targets that failed and are not among these, which are all
// there are. No call to Session may be under way for one that is not.
func (c *Conn) Keep(targets []TargetInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.failed, func(id string, _ error) bool {
		return !slices.ContainsFunc(targets, func(t TargetInfo) bool { return t.TargetID == id })
	})
}

// settle waits until no page is still being set up.
func (c *Conn) settle(ctx context.Context) error {
	for {
		c.mu.Lock()
		busy := false
		for _, s := range c.sessions {
			if s.Target.Type != "page" {
				continue
			}
			select {
			case <-s.ready:
			default:
				busy = true
			}
		}
		changed := c.changed
		c.mu.Unlock()
		if !busy {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		case <-c.ctx.Done():
			return c.closedErr()
		}
	}
}

// Call runs one method and puts the answer in result, which may be nil.
func (s *Session) Call(ctx context.Context, method string, params, result any) error {
	if refused(method) {
		return fmt.Errorf("%w: %s", ErrRefused, method)
	}
	c := s.c
	// A nil channel never ends a wait.
	var crashed chan struct{}
	if !answeredByChrome(method) {
		crashed = s.crash()
	}
	m := message{SessionID: s.id, Method: method}
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("cdp: %s: %w", method, err)
		}
		m.Params = b
	}
	answer := make(chan message, 1)
	c.mu.Lock()
	c.nextID++
	m.ID = c.nextID
	c.pending[m.ID] = answer
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, m.ID)
		c.mu.Unlock()
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.gone:
		return ErrDetached
	case <-crashed:
		return ErrCrashed
	default:
	}
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("cdp: %s: %w", method, err)
	}
	// Not ctx: the library drops the whole connection when a write is cancelled.
	if err := c.ws.Write(c.ctx, websocket.MessageText, b); err != nil {
		c.fail(err)
		return c.closedErr()
	}

	select {
	case r := <-answer:
		switch raw, ok := result.(*json.RawMessage); {
		case r.tooLarge:
			return ErrTooLarge
		case r.Error != nil && r.Error.Message == "Target crashed":
			// It had when it was attached to, and is not told of again.
			s.setCrashed(true)
			return ErrCrashed
		case r.Error != nil:
			return r.Error
		case result == nil:
			return nil
		case ok:
			*raw = r.Result
			return nil
		}
		if err := json.Unmarshal(r.Result, result); err != nil {
			return fmt.Errorf("cdp: %s: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-s.gone:
		return ErrDetached
	case <-crashed:
		return ErrCrashed
	case <-c.ctx.Done():
		return c.closedErr()
	}
}

func refused(method string) bool {
	switch domain, _, _ := strings.Cut(method, "."); domain {
	case "Console", "Network":
		return true
	case "Runtime":
		return method != "Runtime.callFunctionOn" && method != "Runtime.runIfWaitingForDebugger"
	}
	return false
}

// answeredByChrome says a method needs nothing of the page's own process.
func answeredByChrome(method string) bool {
	switch domain, _, _ := strings.Cut(method, "."); domain {
	case "Target", "Fetch":
		return true
	}
	switch method {
	case "Page.navigate", "Page.close", "Page.getNavigationHistory", "Page.handleJavaScriptDialog":
		return true
	}
	return false
}

func (c *Conn) fail(cause error) {
	c.mu.Lock()
	first := c.err == nil
	if first {
		c.err = fmt.Errorf("%w: %w", ErrClosed, cause)
	}
	c.mu.Unlock()
	if first {
		c.cancel()
		_ = c.ws.CloseNow()
	}
}

func (c *Conn) closedErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Chrome writes an answer's id first.
var answerRe = regexp.MustCompile(`^\{"id":(\d+),`)

// receive reads one message. Of an answer over maxMessage it keeps only the id,
// so that the call fails and the connection does not.
func (c *Conn) receive() (m message, err error) {
	_, r, err := c.ws.Reader(c.ctx)
	if err != nil {
		return m, err
	}
	b, err := io.ReadAll(io.LimitReader(r, maxMessage+1))
	if err != nil {
		return m, err
	}
	if len(b) <= maxMessage {
		return m, json.Unmarshal(b, &m)
	}
	id := answerRe.FindSubmatch(b)
	if id == nil {
		return m, errors.New("an event is too large")
	}
	m.tooLarge = true
	if m.ID, err = strconv.Atoi(string(id[1])); err != nil {
		return m, err
	}
	_, err = io.Copy(io.Discard, r)
	return m, err
}

func (c *Conn) read() {
	defer close(c.events)
	for {
		m, err := c.receive()
		if err != nil {
			c.fail(err)
			return
		}
		if m.ID != 0 {
			c.mu.Lock()
			if answer := c.pending[m.ID]; answer != nil {
				delete(c.pending, m.ID)
				answer <- m
			}
			c.mu.Unlock()
			continue
		}
		s := c.browser
		if m.SessionID != "" {
			c.mu.Lock()
			s = c.sessions[m.SessionID]
			c.mu.Unlock()
			if s == nil {
				continue
			}
		}
		switch m.Method {
		case "Target.attachedToTarget":
			c.attached(s, m.Params)
		case "Target.detachedFromTarget":
			c.detached(m.Params)
		case "Inspector.targetCrashed":
			if !s.answers() {
				s.setCrashed(true)
			}
		case "Page.frameNavigated":
			s.setCrashed(false)
		}
		if c.opts.Events == nil {
			continue
		}
		select {
		case c.events <- Event{Session: s, Method: m.Method, Params: m.Params}:
		default:
			c.fail(fmt.Errorf("more than %d events waiting", maxQueued))
			return
		}
	}
}

func (c *Conn) dispatch() {
	for e := range c.events {
		c.opts.Events(e)
	}
}

func (c *Conn) attached(parent *Session, params json.RawMessage) {
	var p struct {
		SessionID          string     `json:"sessionId"`
		TargetInfo         TargetInfo `json:"targetInfo"`
		WaitingForDebugger bool       `json:"waitingForDebugger"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		c.fail(err)
		return
	}
	s := &Session{
		Target:  p.TargetInfo,
		Waiting: p.WaitingForDebugger,
		c:       c,
		id:      p.SessionID,
		parent:  parent,
		gone:    make(chan struct{}),
		crashed: make(chan struct{}),
		ready:   make(chan struct{}),
	}
	c.mu.Lock()
	c.sessions[s.id] = s
	// A frame comes back under the id it had.
	delete(c.failed, s.Target.TargetID)
	// Counted here, so that no event read later can get ahead of it.
	newPage := p.WaitingForDebugger && s.Target.Type == "page"
	if newPage {
		c.held++
	}
	c.notify()
	c.mu.Unlock()
	go c.setUp(s, newPage)
}

func (c *Conn) detached(params json.RawMessage) {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		c.fail(err)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.sessions[p.SessionID]; s != nil {
		delete(c.sessions, p.SessionID)
		close(s.gone)
	}
}

// notify wakes whoever waits for sessions. c.mu is held.
func (c *Conn) notify() {
	close(c.changed)
	c.changed = make(chan struct{})
}

// release ends the hold of one new page.
func (c *Conn) release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held--
	c.notify()
}

// awaitRelease waits until no new page is being set up. Chrome holds a pop-up
// only until anything in its process is told to run, a frame of its opener's
// site too, and what is then loading passes no Fetch.
func (c *Conn) awaitRelease(s *Session) {
	for {
		c.mu.Lock()
		held, changed := c.held, c.changed
		c.mu.Unlock()
		if held == 0 {
			return
		}
		select {
		case <-changed:
		case <-s.gone:
			return
		case <-c.ctx.Done():
			return
		}
	}
}

// unfreeze tells every session that is set up to run on. A page whose pop-up was
// closed while held runs no script until something in its process is told to.
func (c *Conn) unfreeze(ctx context.Context) {
	var ready []*Session
	c.mu.Lock()
	for _, s := range c.sessions {
		select {
		case <-s.ready:
			ready = append(ready, s)
		default:
		}
	}
	c.mu.Unlock()
	for _, s := range ready {
		c.awaitRelease(s)
		_ = s.Call(ctx, "Runtime.runIfWaitingForDebugger", nil, nil)
	}
}

func (c *Conn) setUp(s *Session, newPage bool) {
	ctx, cancel := context.WithTimeout(c.ctx, setupTimeout)
	defer cancel()
	// A running target with a dialog open answers nothing from its renderer. What
	// is sent waits there in order, so it is not waited for long.
	wait := setupTimeout
	if !s.Waiting {
		wait = answerWait
	}
	if !s.Waiting && s.Target.Type == "page" {
		s.askEmpty(ctx)
	}
	// Frames and pop-ups of this target must be held too, so this comes first.
	short, stop := context.WithTimeout(ctx, wait)
	err := s.autoAttach(short)
	stop()
	if !s.Waiting && errors.Is(err, context.DeadlineExceeded) {
		err = nil
	}
	if err == nil && c.opts.Setup != nil {
		err = c.opts.Setup(ctx, s)
	}

	if newPage && err == nil {
		c.release()
	}

	if err != nil {
		c.mu.Lock()
		// A frame that left during its setup has not failed, and may be back
		// already. A page never comes back, and whoever waits for it must hear.
		if s.Target.Type == "page" || c.sessions[s.id] == s {
			c.failed[s.Target.TargetID] = err
		}
		c.notify()
		c.mu.Unlock()
	}

	// Setup may have used up its time, and the target still has to be let go.
	run := func(ctx context.Context) error {
		return s.Call(ctx, "Runtime.runIfWaitingForDebugger", nil, nil)
	}
	switch {
	case err == nil && s.Empty: // it holds nothing, and would not answer
	case err == nil:
		c.awaitRelease(s)
		ctx, cancel = context.WithTimeout(c.ctx, wait)
		defer cancel()
		_ = run(ctx)
	case newPage:
		// Running it unprepared could load what setup was there to stop, so it
		// is gone before anything else is told to run.
		ctx, cancel = context.WithTimeout(c.ctx, setupTimeout)
		defer cancel()
		if c.browser.CloseTarget(ctx, s.Target.TargetID) == nil {
			select {
			case <-s.gone:
			case <-ctx.Done():
			}
		}
		c.release()
		c.unfreeze(ctx)
	default:
		c.awaitRelease(s)
		ctx, cancel = context.WithTimeout(c.ctx, setupTimeout)
		defer cancel()
		_ = run(ctx)
		_ = s.parent.Call(ctx, "Target.detachFromTarget", map[string]any{"sessionId": s.id}, nil)
	}

	c.mu.Lock()
	close(s.ready)
	c.notify()
	c.mu.Unlock()
}

// askEmpty finds out whether the target has a process: of one without, Chrome says
// that it crashed before it answers this.
func (s *Session) askEmpty(ctx context.Context) {
	s.c.mu.Lock()
	s.asked = true
	s.c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	_ = s.Call(ctx, "Inspector.enable", nil, nil)
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	s.asked = false
}

// answers takes a word of a crash for the answer to askEmpty, if that is waited for.
func (s *Session) answers() bool {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	if s.asked {
		s.Empty = true
	}
	return s.asked
}

func (s *Session) autoAttach(ctx context.Context) error {
	return s.Call(ctx, "Target.setAutoAttach", map[string]any{
		"autoAttach":             true,
		"waitForDebuggerOnStart": true,
		"flatten":                true,
		// Workers are left alone.
		"filter": []map[string]any{{"type": "page"}, {"type": "iframe"}},
	}, nil)
}
