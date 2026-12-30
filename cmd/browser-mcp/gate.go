package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"browser-mcp/internal/access"
	"browser-mcp/internal/config"
	"browser-mcp/internal/drive"
	"browser-mcp/internal/handclient"
	"browser-mcp/internal/mcp"
	"browser-mcp/internal/site"
	"browser-mcp/internal/wheel"
	"browser-mcp/internal/wire"
)

const (
	gateAddr = ":8080"
	// selfAddr answers `health gate` and `idle`, which only something in this container may ask.
	selfAddr  = "127.0.0.1:8081"
	statePath = "/data/state.json"
	// hand answers to no other Host.
	browserURL = "http://" + wire.HandHost
)

// gate is the running gate: what it serves to the world, what it answers to its own container, and
// the work it does beside.
type gate struct {
	public, private http.Handler

	wheel *wheel.Wheel
	hand  *handclient.Client
	site  *site.Site
	// pause is how long it waits before it tries hand again.
	pause time.Duration
}

func newGate(cfg config.Gate, state, handURL string) (*gate, error) {
	var w *wheel.Wheel
	hc := handclient.New(handURL)
	d := drive.New(drive.Options{
		URL:    "ws" + strings.TrimPrefix(handURL, "http") + "/cdp",
		Added:  func(s string) bool { return w.Added(s) },
		Passed: func(address string) { w.Passed(address) },
	})
	w = wheel.New(state, hc, mcp.ForWheel(d), time.Now)
	checker := access.New(cfg.Team,
		map[access.Part]string{access.Site: cfg.AudienceSite, access.MCP: cfg.AudienceMCP}, cfg.Owner)

	s, err := site.New(site.Options{URL: cfg.Site, Access: checker, Wheel: w, Hand: hc, Drive: d})
	if err != nil {
		return nil, err
	}
	claude := mcp.Handler(mcp.Options{URL: cfg.Site, Access: checker, Wheel: w, Browser: d})

	private := http.NewServeMux()
	private.HandleFunc("GET /health", func(http.ResponseWriter, *http.Request) {})
	private.HandleFunc("GET /idle", func(rw http.ResponseWriter, _ *http.Request) {
		if !w.Free() {
			rw.WriteHeader(http.StatusConflict)
		}
	})

	return &gate{
		// No mux: it would answer some paths with a redirect before anyone's proof is checked.
		public: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/mcp" {
				claude.ServeHTTP(rw, r)
				return
			}
			s.ServeHTTP(rw, r)
		}),
		private: private,
		wheel:   w,
		hand:    hc,
		site:    s,
		pause:   time.Second,
	}, nil
}

// run does the gate's own work until ctx ends.
func (g *gate) run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { g.site.Run(ctx) })
	wg.Go(func() { g.letIn(ctx) })
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := g.wheel.Sweep(ctx); err != nil {
				slog.Warn("an ended task could not be tidied, or Chrome not put to sleep", "error", err)
			}
		}
	}
}

// letIn starts the wheel on each new connection to hand: hand starts with Claude cut off.
func (g *gate) letIn(ctx context.Context) {
	for ctx.Err() == nil {
		started := false
		_ = g.hand.Events(ctx, func(wire.State) {
			for !started && ctx.Err() == nil {
				if err := g.wheel.Start(ctx); err != nil {
					slog.Warn("the browser could not be set up", "error", err)
					g.wait(ctx)
					continue
				}
				started = true
				slog.Info("connected to the browser", "control", g.wheel.Holder())
			}
		})
		g.wait(ctx)
	}
}

func (g *gate) wait(ctx context.Context) {
	select {
	case <-time.After(g.pause):
	case <-ctx.Done():
	}
}

func serveGate(ctx context.Context) error {
	cfg, err := config.LoadGate()
	if err != nil {
		return err
	}
	g, err := newGate(cfg, statePath, browserURL)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var listening net.ListenConfig
	servers := []*http.Server{
		{
			Addr:    gateAddr,
			Handler: g.public,
			// Longer than the longest wait for the person, with the page read after it.
			WriteTimeout: 3 * time.Minute,
		},
		{Addr: selfAddr, Handler: g.private, WriteTimeout: 10 * time.Second},
	}
	served := make(chan error, len(servers))
	for _, server := range servers {
		server.ReadHeaderTimeout = 10 * time.Second
		server.ReadTimeout = 30 * time.Second
		server.IdleTimeout = 2 * time.Minute
		// Ends the page's sockets too, which closing the server does not.
		server.BaseContext = func(net.Listener) context.Context { return ctx }
		l, err := listening.Listen(ctx, "tcp", server.Addr)
		if err != nil {
			return err
		}
		defer func() { _ = server.Close() }()
		go func() { served <- server.Serve(l) }()
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		g.run(ctx)
	}()
	select {
	case <-ctx.Done():
	case err = <-served:
		cancel()
	}
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
