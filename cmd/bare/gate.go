package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"browser-mcp/internal/cdp"
	"browser-mcp/internal/site/static"
	"browser-mcp/internal/view"
	"browser-mcp/internal/wire"
)

const (
	cookieName    = "__Host-bare"
	resend        = 10 * time.Second
	writeTimeout  = 10 * time.Second
	claudeTimeout = 40 * time.Second
)

// gate serves the person's page to one phone and drives Chrome for it. It
// writes fixed sentences to its log and nothing that was on a page or typed.
type gate struct {
	hand   string // such as http://browser:7000
	host   string // the address the phone uses, as ip:port
	secret string
	cookie string
	say    func(string)

	// control is held over a change of control and over every use of input.
	control sync.Mutex
	input   *view.Input
	resize  bool // the screen waits for Chrome to be ready to be sized

	mu      sync.Mutex
	used    bool // the link
	state   wire.State
	holder  wire.Holder
	current *client // the page in control
	pages   map[*client]struct{}
	screen  wire.Screen
	box     [2]int
	changed chan struct{} // closed and replaced when state changes
}

type client struct {
	ws   *websocket.Conn
	send sync.Mutex
}

func newGate(hand, host, secret string, say func(string)) *gate {
	return &gate{
		hand: hand, host: host, secret: secret, cookie: rand.Text(), say: say,
		holder:  wire.HolderClaude,
		pages:   map[*client]struct{}{},
		changed: make(chan struct{}),
	}
}

func (g *gate) handler() http.Handler {
	mux := http.NewServeMux()
	files := http.FileServerFS(static.Files)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		page, err := fs.ReadFile(static.Files, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	mux.Handle("GET /static/", http.StripPrefix("/static/", files))
	mux.HandleFunc("GET /ws", g.messages)
	mux.HandleFunc("GET /rfb", g.picture)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		if key, ok := strings.CutPrefix(r.URL.Path, "/k/"); ok && r.Method == http.MethodGet {
			g.enter(w, r, key)
			return
		}
		if !g.known(r) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; connect-src 'self' wss://"+g.host+
			"; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (g *gate) known(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	return err == nil && same(c.Value, g.cookie)
}

// enter turns the link's secret, once, into the cookie of the phone that opened it.
func (g *gate) enter(w http.ResponseWriter, r *http.Request, key string) {
	ok := g.secret != "" && same(key, g.secret)
	if ok && !g.known(r) {
		g.mu.Lock()
		ok, g.used = !g.used, true
		g.mu.Unlock()
		if ok {
			// Lax, so that it is sent on the redirect of a link opened from the camera.
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: g.cookie, Path: "/",
				Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			g.say("bare: a phone opened the link")
		}
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (g *gate) accept(w http.ResponseWriter, r *http.Request) (*websocket.Conn, bool) {
	// The library's own check lets a request with no Origin through.
	if r.Header.Get("Origin") != "https://"+g.host {
		w.WriteHeader(http.StatusNotFound)
		return nil, false
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true}) // checked above
	return ws, err == nil
}

func (g *gate) picture(w http.ResponseWriter, r *http.Request) {
	ws, ok := g.accept(w, r)
	if !ok {
		return
	}
	defer func() { _ = ws.CloseNow() }()
	screen, res, err := websocket.Dial(r.Context(), g.hand+"/rfb", nil)
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		return
	}
	defer func() { _ = screen.CloseNow() }()
	screen.SetReadLimit(-1)
	_ = view.Picture(websocket.NetConn(r.Context(), ws, websocket.MessageBinary),
		websocket.NetConn(r.Context(), screen, websocket.MessageBinary))
}

func (g *gate) messages(w http.ResponseWriter, r *http.Request) {
	ws, ok := g.accept(w, r)
	if !ok {
		return
	}
	defer func() { _ = ws.CloseNow() }()
	ws.SetReadLimit(256 << 10) // a long paste, as hand takes it
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	c := &client{ws: ws}

	var hello wire.PageMessage
	if !readMessage(ctx, ws, &hello) || hello.T != wire.Hello {
		return
	}
	defer g.gone(c)
	g.take(ctx, c, hello.W, hello.H)

	go func() {
		tick := time.NewTicker(resend)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				g.push(c)
			}
		}
	}()
	for {
		var m wire.PageMessage
		if !readMessage(ctx, ws, &m) {
			return
		}
		switch m.T {
		case wire.Give:
			g.give(c)
		case wire.Close:
			g.closePage(ctx, c)
		case wire.Tap, wire.Scroll, wire.Down, wire.Move, wire.Up, wire.Text, wire.Key:
			g.touch(ctx, c, m)
		}
	}
}

func readMessage(ctx context.Context, ws *websocket.Conn, m *wire.PageMessage) bool {
	_, b, err := ws.Read(ctx)
	return err == nil && json.Unmarshal(b, m) == nil
}

// take gives c control: the newest page of the one phone has it. Claude's relay
// is cut before the page is told so.
func (g *gate) take(ctx context.Context, c *client, w, h int) {
	g.control.Lock()
	defer g.control.Unlock()
	g.closeInput()
	err := g.claude(ctx, false)
	g.mu.Lock()
	g.pages[c] = struct{}{}
	g.box = [2]int{w, h}
	if err == nil {
		g.holder, g.current = wire.HolderPerson, c
	}
	g.mu.Unlock()
	if err != nil {
		g.say("bare: the person could not take control")
	} else if err := g.size(ctx); err != nil {
		g.say("bare: the screen could not be set: " + err.Error())
	}
	g.pushAll()
}

// size sets the screen from the box of the page in control; control is held.
func (g *gate) size(ctx context.Context) error {
	if err := g.dial(ctx); err != nil {
		return err
	}
	g.mu.Lock()
	box := g.box
	g.mu.Unlock()
	screen, err := g.input.Size(ctx, box[0], box[1])
	// Chrome may still be starting: the next state with a page asks again.
	g.resize = errors.Is(err, view.ErrNotReady)
	if g.resize {
		return nil
	}
	if err != nil {
		g.closeInput()
		return err
	}
	g.mu.Lock()
	g.screen = screen
	g.mu.Unlock()
	return nil
}

func (g *gate) dial(ctx context.Context) error {
	if g.input != nil {
		return nil
	}
	input, err := view.Dial(ctx, g.hand)
	if err != nil {
		return err
	}
	g.input = input
	return nil
}

// closeInput lets go of a button that is held; control is held.
func (g *gate) closeInput() {
	if g.input != nil {
		_ = g.input.Close()
		g.input = nil
	}
}

func (g *gate) mine(c *client) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.holder == wire.HolderPerson && g.current == c
}

func (g *gate) touch(ctx context.Context, c *client, m wire.PageMessage) {
	g.control.Lock()
	defer g.control.Unlock()
	if !g.mine(c) {
		return
	}
	err := g.dial(ctx)
	if err == nil {
		err = g.input.Do(ctx, m)
	}
	// A tap while Chrome is not ready is dropped; anything else needs a fresh connection.
	if err != nil && !errors.Is(err, view.ErrNotReady) {
		g.say("bare: a touch did not work: " + err.Error())
		g.closeInput()
	}
}

func (g *gate) closePage(ctx context.Context, c *client) {
	g.control.Lock()
	defer g.control.Unlock()
	if g.mine(c) {
		if err := g.order(ctx, "/close", nil); err != nil {
			g.say("bare: the page was not closed: " + err.Error())
		}
	}
}

func (g *gate) gone(c *client) {
	g.control.Lock()
	defer g.control.Unlock()
	g.mu.Lock()
	delete(g.pages, c)
	wasCurrent := g.current == c
	if wasCurrent {
		g.current = nil
	}
	g.mu.Unlock()
	if wasCurrent {
		g.closeInput()
	}
}

// give hands back, then does what Claude would do first: attaches to Chrome,
// which is signed in now, and loads the page again.
func (g *gate) give(c *client) {
	g.control.Lock()
	defer g.control.Unlock()
	if !g.mine(c) {
		return
	}
	g.closeInput()
	g.mu.Lock()
	g.holder, g.current = wire.HolderClaude, nil
	var url string
	if p := g.state.Page; p != nil {
		url = p.URL
	}
	address := addressOf(g.state.Page)
	g.mu.Unlock()
	c.write(wire.Given{T: wire.GivenType, Address: address})
	g.say("bare: gave back")
	g.pushAll()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := g.attach(ctx, func(conn *cdp.Conn) error {
		page, err := pageAt(ctx, conn, url)
		if err != nil {
			return err
		}
		return page.Reload(ctx)
	})
	if err != nil {
		g.say("bare: could not attach after the hand-back: " + err.Error())
		return
	}
	g.say("bare: attached and reloaded")
}

// attach lets Claude's relay in for as long as do runs.
func (g *gate) attach(ctx context.Context, do func(*cdp.Conn) error) error {
	if err := g.claude(ctx, true); err != nil {
		return err
	}
	defer func() {
		if err := g.claude(ctx, false); err != nil {
			g.say("bare: the relay was not cut: " + err.Error())
		}
	}()
	conn, err := cdp.Dial(ctx, "ws"+strings.TrimPrefix(g.hand, "http")+"/cdp", cdp.Options{})
	if err != nil {
		return err
	}
	defer conn.Close()
	return do(conn)
}

// pageAt is the session of the page at url, or else of any web or new page.
func pageAt(ctx context.Context, conn *cdp.Conn, url string) (*cdp.Session, error) {
	targets, err := conn.Browser().GetTargets(ctx)
	if err != nil {
		return nil, err
	}
	var found string
	for _, t := range targets {
		web := strings.HasPrefix(t.URL, "http") || strings.HasPrefix(t.URL, "chrome://new") || t.URL == "about:blank"
		if t.Type != "page" || !web {
			continue
		}
		if found == "" || t.URL == url {
			found = t.TargetID
		}
	}
	if found == "" {
		return nil, errors.New("no page")
	}
	return conn.Session(ctx, found)
}

// open waits for Chrome, then opens the first page while the relay is in.
func (g *gate) open(ctx context.Context, url string) error {
	if err := g.until(ctx, func(s wire.State) bool { return s.Chrome == wire.ChromeUp && s.Page != nil }); err != nil {
		return err
	}
	g.mu.Lock()
	front := g.state.Page.URL
	g.mu.Unlock()
	// Whatever was let in before this start is cut first.
	if err := g.claude(ctx, false); err != nil {
		return err
	}
	return g.attach(ctx, func(conn *cdp.Conn) error {
		page, err := pageAt(ctx, conn, front)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		return page.Navigate(ctx, url)
	})
}

// until waits for hand's state to satisfy ok.
func (g *gate) until(ctx context.Context, ok func(wire.State) bool) error {
	for {
		g.mu.Lock()
		done, changed := ok(g.state), g.changed
		g.mu.Unlock()
		if done {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// watch follows hand's state for as long as ctx lives.
func (g *gate) watch(ctx context.Context) {
	for ctx.Err() == nil {
		g.follow(ctx)
		// hand is gone, and so is what it last said.
		g.update(ctx, wire.State{Chrome: wire.ChromeDown})
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (g *gate) follow(ctx context.Context) {
	ws, res, err := websocket.Dial(ctx, g.hand+"/events", nil)
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		return
	}
	defer func() { _ = ws.CloseNow() }()
	ws.SetReadLimit(-1)
	for {
		_, b, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var s wire.State
		if json.Unmarshal(b, &s) != nil {
			return
		}
		g.update(ctx, s)
	}
}

func (g *gate) update(ctx context.Context, s wire.State) {
	g.mu.Lock()
	g.state = s
	close(g.changed)
	g.changed = make(chan struct{})
	g.mu.Unlock()

	g.control.Lock()
	if g.resize && s.Page != nil {
		if err := g.size(ctx); err != nil {
			g.say("bare: the screen could not be set: " + err.Error())
		}
	}
	g.control.Unlock()
	g.pushAll()
}

func (g *gate) pageState(c *client) wire.PageState {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := wire.PageState{
		T: wire.StateType, Holder: g.holder, Mine: g.holder == wire.HolderPerson && g.current == c,
		Chrome: g.state.Chrome, Address: addressOf(g.state.Page), Adds: []string{},
		Bars: g.state.Bars, Screen: g.screen, Focused: g.state.Focused,
	}
	if p := g.state.Page; p != nil {
		s.Popup = p.Popup
		if strings.HasPrefix(p.URL, "http") && s.Address != nil {
			s.Adds = []string{s.Address.Site}
		}
	}
	return s
}

func addressOf(p *wire.Page) *wire.Address {
	if p == nil {
		return nil
	}
	return view.Address(p.URL)
}

func (g *gate) push(c *client) {
	c.send.Lock()
	defer c.send.Unlock()
	c.writeLocked(g.pageState(c))
}

func (g *gate) pushAll() {
	g.mu.Lock()
	pages := make([]*client, 0, len(g.pages))
	for c := range g.pages {
		pages = append(pages, c)
	}
	g.mu.Unlock()
	for _, c := range pages {
		g.push(c)
	}
}

func (c *client) write(v any) {
	c.send.Lock()
	defer c.send.Unlock()
	c.writeLocked(v)
}

func (c *client) writeLocked(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	_ = c.ws.Write(ctx, websocket.MessageText, b)
}

// claude lets the relay in or cuts it. A cut waits for Chrome to answer what it
// was sent, and restarts it if it does not, so it has its own long limit.
func (g *gate) claude(ctx context.Context, in bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claudeTimeout)
	defer cancel()
	if err := g.order(ctx, "/claude", wire.ClaudeRequest{In: in}); err != nil || in {
		return err
	}
	// The cut may have restarted Chrome, which takes orders again only once up.
	if err := waitUp(ctx, g.hand); err != nil {
		g.say("bare: Chrome is not up yet")
	}
	return nil
}

// order sends one of hand's calls that answers 204.
func (g *gate) order(ctx context.Context, path string, body any) error {
	if err := post(ctx, g.hand+path, body); err != nil {
		return fmt.Errorf("hand %s: %w", path, err)
	}
	return nil
}
