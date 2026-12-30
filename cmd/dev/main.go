// Command dev plays the parts a deployment has outside the program, for trying it on one machine
// and for the end-to-end tests: Cloudflare Access, a web of made-up sites, and a proxy that leads
// there. It is in the development image alone.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"browser-mcp/cmd/dev/samplesite"
	"browser-mcp/internal/access"
	"browser-mcp/internal/config"
	"browser-mcp/internal/devaccess"
	"browser-mcp/internal/egress"
)

const (
	certificate = "/dev-tls/leaf.crt"
	key         = "/dev-tls/leaf.key"
	// sites is where front serves the made-up sites and the team's keys, and the proxy leads there.
	sites = "front:443"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 1 {
		switch args[0] {
		case "egress":
			return runEgress(ctx)
		case "front":
			return runFront(ctx)
		}
	}
	return errors.New("usage: browser-mcp-dev egress|front")
}

func runEgress(ctx context.Context) error {
	o, err := config.LoadEgress()
	if err != nil {
		return err
	}
	team := os.Getenv("BROWSER_MCP_ACCESS_TEAM")
	o.Map = map[string]string{}
	for _, host := range []string{samplesite.Host, samplesite.ProviderHost, samplesite.CardHost,
		samplesite.OtherHost, samplesite.LongHost, team} {
		o.Map[host] = sites
	}
	return egress.Run(ctx, o)
}

func runFront(ctx context.Context) error {
	cfg, err := config.LoadGate()
	if err != nil {
		return err
	}
	pretend, err := devaccess.New(cfg.Team, map[access.Part]string{access.Site: cfg.AudienceSite, access.MCP: cfg.AudienceMCP})
	if err != nil {
		return err
	}
	gate, err := url.Parse("http://gate:8080")
	if err != nil {
		return err
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(gate)
		r.Out.Host = r.In.Host
	}}
	sample := samplesite.New()
	var cut atomic.Value // the end of the paths on the person's site whose requests break off
	cut.Store("")
	site := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path := cut.Load(); path != "" && strings.HasSuffix(r.URL.Path, path.(string)) {
			panic(http.ErrAbortHandler)
		}
		proxy.ServeHTTP(w, r)
	})

	served := make(chan error, 3)
	servers := []struct {
		addr    string
		handler http.Handler
		tls     bool
	}{
		{":443", web(cfg.Team, pretend, sample), true},
		{":8443", pretend.Front(site, cfg.Owner), true},
		{":8444", control(sample, &cut), false},
	}
	for _, s := range servers {
		server := &http.Server{Addr: s.addr, Handler: s.handler, ReadHeaderTimeout: 10 * time.Second}
		defer func() { _ = server.Close() }()
		go func() {
			if s.tls {
				served <- server.ListenAndServeTLS(certificate, key)
				return
			}
			served <- server.ListenAndServe()
		}()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-served:
		return err
	}
}

// web is what the proxy leads to: the team's keys at the team's host, the sample sites at the others.
func web(team string, pretend *devaccess.Access, sample http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host != team {
			sample.ServeHTTP(w, r)
			return
		}
		req := r.Clone(r.Context())
		req.URL.Scheme, req.URL.Host, req.Body = "https", team, nil
		res, err := pretend.RoundTrip(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = res.Body.Close() }()
		w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	})
}

// control tells the tests what happened on the sample sites, which no page of theirs does, and
// cuts the person's site off from a path until it is given another.
func control(sample *samplesite.Site, cut *atomic.Value) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"bookings": sample.Bookings(), "signedIn": sample.SignedIn(), "code": sample.Code(),
			"layout": sample.Layout(r.URL.Query().Get("host")),
		})
	})
	mux.HandleFunc("POST /unseen", func(http.ResponseWriter, *http.Request) { sample.ForgetLayouts() })
	mux.HandleFunc("POST /cut", func(_ http.ResponseWriter, r *http.Request) { cut.Store(r.URL.Query().Get("path")) })
	mux.HandleFunc("POST /reset", func(http.ResponseWriter, *http.Request) { sample.Reset() })
	return mux
}
