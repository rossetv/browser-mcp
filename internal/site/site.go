// Package site serves the person's page: the page itself, its messages and the
// live picture, to the owner alone.
package site

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"browser-mcp/internal/access"
	"browser-mcp/internal/handclient"
	"browser-mcp/internal/site/static"
	"browser-mcp/internal/view"
	"browser-mcp/internal/wheel"
	"browser-mcp/internal/wire"
)

// Options is what the page is served from. Every field but Log is needed.
type Options struct {
	// URL is the site's own address, such as https://browser.example.com.
	URL    string
	Access *access.Checker
	Wheel  *wheel.Wheel
	Hand   *handclient.Client
	Drive  Drive
	Log    *slog.Logger
}

// Drive is what Claude's side knows of the tabs. Neither call may block.
type Drive interface {
	// Front is the page on the screen while Claude has control, and whether that is
	// in the clean window. Its address is "" when not known.
	Front() (page wire.Page, clean bool)
	// Opened says Claude opened an address in the tab with DevTools' name target.
	Opened(target string) bool
}

// Site serves the page. Run must be running beside it.
type Site struct {
	Options
	origin, host string
	handler      http.Handler

	now   func() time.Time
	timer func(time.Duration) (<-chan time.Time, func())
	every func(time.Duration) (<-chan time.Time, func())

	// ctl is held over every use of input and every change made with it.
	ctl     sync.Mutex
	input   *view.Input
	typist  *client // whose touches input last carried
	box     [2]int  // the picture's box the screen was last asked to fit
	unsized bool    // the screen waits for Chrome to be ready

	mu      sync.Mutex
	browser wire.State
	moved   chan struct{} // closed and replaced when browser changes
	screen  wire.Screen
	trying  int // takes and locks under way

	hostLogged time.Time // when a wrong host was last logged
}

// New gives a site for o.
func New(o Options) (*Site, error) {
	u, err := url.Parse(o.URL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("site: the address is not a web address")
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	host := strings.ToLower(u.Host)
	// A browser leaves the scheme's own port out of Origin and Host.
	if port := map[string]string{"https": ":443", "http": ":80"}[u.Scheme]; strings.HasSuffix(host, port) {
		host = strings.TrimSuffix(host, port)
	}
	s := &Site{
		Options: o, host: host, origin: u.Scheme + "://" + host,
		now: time.Now,
		timer: func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		},
		every: func(d time.Duration) (<-chan time.Time, func()) { t := time.NewTicker(d); return t.C, t.Stop },
		moved: make(chan struct{}), browser: wire.State{Chrome: wire.ChromeDown},
	}
	s.handler = s.routes()
	if o.Wheel != nil {
		o.Wheel.Returning = s.restore
	}
	return s, nil
}

func (s *Site) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }

type untilKey struct{}

// routes puts every call, known or not, behind the owner's proof.
func (s *Site) routes() http.Handler {
	mux := http.NewServeMux()
	files := http.FileServerFS(static.Files)
	page, _ := fs.ReadFile(static.Files, "index.html") // embedded, so it is there
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	mux.Handle("GET /static/", http.StripPrefix("/static/", files))
	mux.HandleFunc("GET /ws", s.messages)
	mux.HandleFunc("GET /rfb", s.picture)

	socket := "wss://"
	if strings.HasPrefix(s.origin, "http://") {
		socket = "ws://"
	}
	_, script, _ := strings.Cut(string(page), "<script>")
	script, _, _ = strings.Cut(script, "</script>")
	sum := sha256.Sum256([]byte(script))
	// The picture is drawn from data: and blob: images.
	policy := "default-src 'self'; script-src 'self' 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; img-src 'self' data: blob:; connect-src 'self' " + socket + s.host +
		"; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		if !s.ownHost(r.Host) {
			s.wrongHost(r.Host)
			refuse(w)
			return
		}
		until, err := s.Access.Owner(r.Header, access.Site)
		if err != nil {
			refuse(w)
			return
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), untilKey{}, until)))
	})
}

func refuse(w http.ResponseWriter) { http.Error(w, "refused", http.StatusForbidden) }

func (s *Site) ownHost(host string) bool {
	if strings.EqualFold(host, s.host) {
		return true
	}
	name, port, err := net.SplitHostPort(host)
	return err == nil && strings.EqualFold(name, s.host) &&
		(port == "443" && strings.HasPrefix(s.origin, "https:") || port == "80" && strings.HasPrefix(s.origin, "http:"))
}

// wrongHost says why such a request is refused: most often the site's address is set wrong.
func (s *Site) wrongHost(got string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if now.Sub(s.hostLogged) < time.Minute {
		return
	}
	s.hostLogged = now
	// A stranger chooses it: cut here, and quoted by the logger where it could pass for more of the line.
	s.Log.Warn("refused a request", "reason", "wrong host", "want", s.host, "got", got[:min(len(got), 100)])
}

const pingEvery = 20 * time.Second

// socket accepts a WebSocket of the site's own page. It gives a context that
// ends, taking the socket with it, when the owner's proof runs out, and the time
// that is. cancel must be called when the socket is done with.
func (s *Site) socket(w http.ResponseWriter, r *http.Request) (ws *websocket.Conn, ctx context.Context, cancel context.CancelFunc, until time.Time, ok bool) {
	// The library's own check lets a request with no Origin through.
	if r.Header.Get("Origin") != s.origin {
		refuse(w)
		return
	}
	until, _ = r.Context().Value(untilKey{}).(time.Time)
	left := until.Sub(s.now())
	if left <= 0 {
		refuse(w)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true}) // checked above
	if err != nil {
		return
	}
	ctx, cancel = context.WithCancel(r.Context())
	over, stop := s.timer(left)
	context.AfterFunc(ctx, func() { _ = ws.CloseNow() })
	go func() {
		defer stop()
		select {
		case <-over:
			cancel()
		case <-ctx.Done():
		}
	}()
	go s.ping(ctx, cancel, ws)
	return ws, ctx, cancel, until, true
}

// ping keeps the way to the phone open, and finds one that has gone.
func (s *Site) ping(ctx context.Context, cancel context.CancelFunc, ws *websocket.Conn) {
	tick, stop := s.every(pingEvery)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
		}
		limit, done := context.WithTimeout(ctx, pingEvery)
		err := ws.Ping(limit)
		done()
		if err != nil {
			cancel()
			return
		}
	}
}
