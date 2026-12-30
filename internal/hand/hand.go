// Package hand runs the virtual screen and Chrome, tells the gate what is on
// screen, and cuts Claude off from Chrome when the gate says so.
package hand

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"browser-mcp/internal/nodump"
	"browser-mcp/internal/wire"
)

// Options names what hand runs and where. An empty field takes its default.
type Options struct {
	Addr      string // where the HTTP server listens
	Xvnc      string
	Openbox   string
	Setxkbmap string
	// ChromeBin is Chrome's program inside a version folder.
	ChromeBin    string
	Display      string
	RFBSocket    string // Xvnc's
	NativeSocket string // the extension's host connects here
	CDPAddr      string // Chrome's debugging port
	Profile      string
	// ChromeDir holds the version folders, the link "current" and the file "checked".
	ChromeDir string
	Log       *slog.Logger

	orderWait, stopWait, poll, retry, cutWait time.Duration
	// tabsWait is how long a new Chrome has to show its page before it counts as up all the same.
	tabsWait  time.Duration
	listening func(net.Addr) // tests learn the port from it
	// lookup finds a neighbour's addresses; tests name their own.
	lookup func(ctx context.Context, network, host string) ([]net.IP, error)
}

func (o Options) withDefaults() Options {
	for _, d := range []struct {
		field *string
		value string
	}{
		{&o.Addr, ":7000"},
		{&o.Xvnc, "Xvnc"},
		{&o.Openbox, "openbox"},
		{&o.Setxkbmap, "setxkbmap"},
		{&o.ChromeBin, "opt/google/chrome/chrome"},
		{&o.Display, ":1"},
		{&o.RFBSocket, "/run/x/rfb.sock"},
		{&o.NativeSocket, wire.NativeSocket},
		{&o.CDPAddr, "127.0.0.1:9222"},
		{&o.Profile, "/profile/p"},
		{&o.ChromeDir, "/chrome"},
	} {
		if *d.field == "" {
			*d.field = d.value
		}
	}
	for _, d := range []struct {
		field *time.Duration
		value time.Duration
	}{
		{&o.orderWait, 5 * time.Second},
		{&o.stopWait, 15 * time.Second},
		{&o.poll, 5 * time.Second},
		{&o.retry, time.Second},
		{&o.cutWait, 3 * time.Second},
		{&o.tabsWait, 5 * time.Second},
	} {
		if *d.field == 0 {
			*d.field = d.value
		}
	}
	if o.lookup == nil {
		o.lookup = net.DefaultResolver.LookupIP
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return o
}

type hand struct {
	Options

	mu    sync.Mutex
	in    bool   // whether Claude may reach Chrome; false at every start
	relay *relay // Claude's connection, at most one
	// relays also holds those whose client has gone with an answer to come.
	relays map[*relay]struct{}
	// mayHold is whether Chrome had a relay since it started or was last told to
	// run its pages.
	mayHold bool
	// unwell is set once a restart has not brought back a Chrome that lost its pages.
	unwell  bool
	turn    sync.Mutex // one change of in at a time
	chrome  wire.Chrome
	version string
	page    *wire.Page
	bars    int
	focused *wire.Focused
	ext     *extension
	orderID int
	watch   map[chan struct{}]struct{}

	restart chan chan struct{}

	screenReady atomic.Bool // whether the screen is there and has its keyboard

	awake  bool          // whether Chrome is to run; false at every start
	wished chan struct{} // told of each change of awake
}

func newHand(o Options) *hand {
	return &hand{
		Options: o.withDefaults(),
		chrome:  wire.ChromeAsleep,
		watch:   map[chan struct{}]struct{}{},
		relays:  map[*relay]struct{}{},
		restart: make(chan chan struct{}),
		wished:  make(chan struct{}, 1),
	}
}

// Run serves hand's calls, and keeps the screen and Chrome running while they are
// wanted, until ctx is done or the process is told to end.
func Run(ctx context.Context, o Options) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, os.Interrupt)
	defer stop()
	h := newHand(o)
	// A core dump of Chrome, the person's pages in it, could land on the machine's own disk.
	if err := nodump.Set(); err != nil {
		h.Log.Warn("a crash of Chrome may be copied to the disk", "error", err)
	}

	for _, dir := range []string{filepath.Dir(h.RFBSocket), filepath.Dir(h.NativeSocket), h.Profile} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	native, err := h.listenNative()
	if err != nil {
		return fmt.Errorf("listening for the extension: %w", err)
	}
	defer func() { _ = native.Close() }()
	listener, err := net.Listen("tcp", h.Addr)
	if err != nil {
		return err
	}
	if h.listening != nil {
		h.listening(listener.Addr())
	}

	base, endRequests := context.WithCancel(context.Background())
	defer endRequests()
	server := h.server(base)
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	go h.acceptExtension(native)

	slept := make(chan struct{})
	go func() {
		defer close(slept)
		h.keep(ctx)
	}()

	select {
	case <-ctx.Done():
	case err = <-served:
		stop()
	}
	h.shut() // without a wait: Chrome is ending
	<-slept
	_ = server.Close()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type connKey struct{}

func (h *hand) server(base context.Context) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /state", h.getState)
	mux.HandleFunc("GET /events", h.getEvents)
	mux.HandleFunc("GET /rfb", h.getRFB)
	mux.HandleFunc("GET /cdp", h.getCDP)
	mux.HandleFunc("POST /claude", h.postClaude)
	mux.HandleFunc("POST /open", h.postOpen)
	mux.HandleFunc("POST /insert", h.postInsert)
	mux.HandleFunc("POST /close", h.postClose)
	mux.HandleFunc("POST /back", h.postBack)
	mux.HandleFunc("POST /restart", h.postRestart)
	mux.HandleFunc("POST /wake", h.postWake)
	mux.HandleFunc("POST /sleep", h.postSleep)
	return &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := h.admit(r.Context(), r.RemoteAddr); err != nil {
				h.Log.Warn("refused", "reason", err)
				http.Error(w, "refused", http.StatusForbidden)
				return
			}
			// What a web page writes or connects to has an Origin, and a host name of its own another
			// Host. Its plain GET may have neither, but goes to the proxy, which refuses it.
			if _, ok := r.Header["Origin"]; ok || r.Host != wire.HandHost {
				http.Error(w, "refused", http.StatusForbidden)
				return
			}
			mux.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return base },
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, connKey{}, c)
		},
	}
}

func (h *hand) state() wire.State {
	h.mu.Lock()
	s := wire.State{Chrome: h.chrome, Version: h.version, Page: h.page, Bars: h.bars, Focused: h.focused}
	if h.unwell && h.ext == nil && s.Chrome == wire.ChromeUp {
		s.Chrome = wire.ChromeDown
	}
	h.mu.Unlock()
	if dir, err := filepath.EvalSymlinks(filepath.Join(h.ChromeDir, "current")); err == nil {
		s.Newest = filepath.Base(dir)
	}
	if b, err := os.ReadFile(filepath.Join(h.ChromeDir, "checked")); err == nil {
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b))); err == nil {
			s.Checked = t
		}
	}
	return s
}

// changedLocked wakes every watcher of the state; h.mu is held.
func (h *hand) changedLocked() {
	for c := range h.watch {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// watchState gives a channel that is told of each change of the state.
func (h *hand) watchState() (changed <-chan struct{}, unwatch func()) {
	c := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.watch[c] = struct{}{}
	return c, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.watch, c)
	}
}

func (h *hand) setChrome(c wire.Chrome, version string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.chrome, h.version = c, version
	h.changedLocked()
}

func (h *hand) getState(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(h.state())
}

func (h *hand) getEvents(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = c.CloseNow() }()
	ctx := c.CloseRead(r.Context())

	changed, unwatch := h.watchState()
	defer unwatch()

	var last string
	for {
		s := h.state()
		// The files under ChromeDir are written by another program, so they are polled. Asleep, the
		// wake is soon enough to read them.
		var poll <-chan time.Time
		if s.Chrome != wire.ChromeAsleep {
			poll = time.After(h.poll)
		}
		b, err := json.Marshal(s)
		if err != nil {
			return
		}
		if string(b) != last {
			last = string(b)
			wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err = c.Write(wctx, websocket.MessageText, b)
			cancel()
			if err != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-poll:
		}
	}
}

// body reads a request's JSON into v, and answers 400 when it cannot.
func body(w http.ResponseWriter, r *http.Request, v any) bool {
	// Chrome takes at most 1 MB from its native host.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(v); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	return true
}

func (h *hand) postClaude(w http.ResponseWriter, r *http.Request) {
	var req wire.ClaudeRequest
	if !body(w, r, &req) {
		return
	}
	h.setClaude(req.In)
	w.WriteHeader(http.StatusNoContent)
}

func (h *hand) postOpen(w http.ResponseWriter, r *http.Request) {
	var req wire.OpenRequest
	if !body(w, r, &req) {
		return
	}
	if req.URL == "" {
		http.Error(w, "no url", http.StatusBadRequest)
		return
	}
	h.order(w, r, wire.ToExtension{T: wire.NativeOpen, URL: req.URL, Target: req.Target, Site: req.Site})
}

func (h *hand) postInsert(w http.ResponseWriter, r *http.Request) {
	var req wire.InsertRequest
	if !body(w, r, &req) {
		return
	}
	if req.S == "" {
		http.Error(w, "no text", http.StatusBadRequest)
		return
	}
	h.order(w, r, wire.ToExtension{T: wire.NativeInsert, S: req.S})
}

func (h *hand) postClose(w http.ResponseWriter, r *http.Request) {
	h.order(w, r, wire.ToExtension{T: wire.NativeClose})
}

func (h *hand) postBack(w http.ResponseWriter, r *http.Request) {
	h.order(w, r, wire.ToExtension{T: wire.NativeBack})
}

// postRestart answers once the old Chrome has gone. It wakes none that sleeps.
func (h *hand) postRestart(w http.ResponseWriter, r *http.Request) {
	ended := make(chan struct{})
	select {
	case h.restart <- ended:
	case <-r.Context().Done():
		return
	}
	select {
	case <-ended:
		w.WriteHeader(http.StatusNoContent)
	case <-r.Context().Done():
	}
}
