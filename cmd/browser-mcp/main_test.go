package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"browser-mcp/internal/egress"
	"browser-mcp/internal/wire"
)

func TestTheEgressCommandMapsNoName(t *testing.T) {
	// Every setting a person might reach for, so that none of them fills the map.
	for name, value := range map[string]string{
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
	if o := got[0]; len(o.BlockedSites) != 2 || len(o.BlockedHomes) != 1 || len(o.Resolvers) != 1 {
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

	for c, healthy := range map[wire.Chrome]bool{wire.ChromeUp: true, wire.ChromeGetting: true, wire.ChromeDown: false} {
		chrome = c
		if err := run(context.Background(), []string{"health", "hand"}); (err == nil) != healthy {
			t.Errorf("chrome %s: %v", c, err)
		}
	}
}

func TestAnUnknownCommandIsRefused(t *testing.T) {
	for _, args := range [][]string{nil, {"gate"}, {"health"}, {"health", "gate"}} {
		if err := run(context.Background(), args); !errors.Is(err, errUsage) {
			t.Errorf("%q: %v", args, err)
		}
	}
}
