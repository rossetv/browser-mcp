package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"browser-mcp/internal/egress"
	"browser-mcp/internal/wire"
)

func TestTheEgressCommandMapsNoName(t *testing.T) {
	// Every setting a person might reach for, so that none of them fills the map.
	for name, value := range map[string]string{
		"BROWSER_MCP_SITE_URL":      "https://browser.harbourstays.example",
		"BROWSER_MCP_MAP":           "harbourstays.example=127.0.0.1:80",
		"BROWSER_MCP_RESOLVER":      "192.0.2.1",
		"BROWSER_MCP_BLOCKED_SITES": "example.com, example.org",
		"BROWSER_MCP_BLOCKED_HOMES": "home.example",
	} {
		t.Setenv(name, value)
	}
	var got []egress.Options
	old := serveEgress
	serveEgress = func(_ context.Context, o egress.Options) error { got = append(got, o); return nil }
	t.Cleanup(func() { serveEgress = old })

	if err := run(context.Background(), []string{"egress"}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Map != nil {
		t.Fatalf("the proxy started with %+v", got)
	}
	if o := got[0]; !slices.Contains(o.BlockedSites, "browser.harbourstays.example") || len(o.BlockedSites) != 3 || len(o.BlockedHomes) != 1 || len(o.Resolvers) != 1 {
		t.Errorf("the settings did not reach the proxy: %+v", o)
	}
}

func TestHandIsUnhealthyOnlyWhenChromeIsDownOrHandRefuses(t *testing.T) {
	var chrome wire.Chrome
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != wire.HandHost {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"chrome":"` + string(chrome) + `"}`))
	}))
	t.Cleanup(server.Close)
	old := handURL
	handURL = server.URL
	t.Cleanup(func() { handURL = old })

	for c, healthy := range map[wire.Chrome]bool{wire.ChromeUp: true, wire.ChromeGetting: true, wire.ChromeAsleep: true, wire.ChromeDown: false} {
		chrome = c
		if err := run(context.Background(), []string{"health", "hand"}); (err == nil) != healthy {
			t.Errorf("chrome %s: %v", c, err)
		}
	}
}

// The updater starts once the proxy is healthy, so healthy must not mean merely listening.
func TestEgressIsHealthyOnlyOnceTheBlockedHomesAreLookedUp(t *testing.T) {
	old := egressAddr
	t.Cleanup(func() { egressAddr = old })

	for name, c := range map[string]struct {
		homes   []string
		healthy bool
	}{
		"no home to look up":         {nil, true},
		"a home nobody has answered": {[]string{"home.harbourstays.example"}, false},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		var listen net.ListenConfig
		l, err := listen.Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan error, 1)
		go func() {
			served <- egress.Serve(ctx, l, egress.Options{Resolvers: []string{"127.0.0.1:9"}, BlockedHomes: c.homes})
		}()
		egressAddr = l.Addr().String()
		if err := run(ctx, []string{"health", "egress"}); (err == nil) != c.healthy {
			t.Errorf("%s: %v", name, err)
		}
		cancel()
		<-served
	}
}

func TestAnUnknownCommandIsRefused(t *testing.T) {
	for _, args := range [][]string{nil, {"bare"}, {"health"}, {"health", "bare"}} {
		if err := run(context.Background(), args); !errors.Is(err, errUsage) {
			t.Errorf("%q: %v", args, err)
		}
	}
}
