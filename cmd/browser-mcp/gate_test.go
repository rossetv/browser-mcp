package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/golang-jwt/jwt/v5"

	"browser-mcp/internal/config"
)

var settings = config.Gate{
	Site:         "https://browser.harbourstays.example",
	Team:         "harbourstays.cloudflareaccess.com",
	AudienceSite: strings.Repeat("a", 64),
	AudienceMCP:  strings.Repeat("b", 64),
	Owner:        "sam@example.com",
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// pretendAccess answers for the team's keys, and signs a proof for one audience.
func pretendAccess(t *testing.T) func(audience string) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	list, err := json.Marshal(map[string]any{"keys": []map[string]string{{
		"kid": "one", "kty": "RSA",
		"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != settings.Team {
			return old.RoundTrip(r)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(list)))}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = old })

	return func(audience string) string {
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss": "https://" + settings.Team, "aud": audience, "email": settings.Owner,
			"exp": time.Now().Add(time.Hour).Unix(),
		})
		token.Header["kid"] = "one"
		signed, err := token.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
}

func TestEachDoorTakesOnlyItsOwnProof(t *testing.T) {
	proof := pretendAccess(t)
	g, err := newGate(settings, filepath.Join(t.TempDir(), "state.json"), "http://127.0.0.1:9")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path, proof string
		in          bool
	}{
		{"/", "", false},
		{"/mcp", "", false},
		{"/", proof(settings.AudienceSite), true},
		{"/mcp", proof(settings.AudienceSite), false},
		{"/", proof(settings.AudienceMCP), false},
		{"/mcp", proof(settings.AudienceMCP), true},
	} {
		r := httptest.NewRequest(http.MethodGet, settings.Site+c.path, nil)
		if c.proof != "" {
			r.Header.Set("Cf-Access-Jwt-Assertion", c.proof)
		}
		got := httptest.NewRecorder()
		g.public.ServeHTTP(got, r)
		if (got.Code != http.StatusForbidden) != c.in {
			t.Errorf("%s with the proof %.20q: %d", c.path, c.proof, got.Code)
		}
	}
}

func TestClaudeIsLetInAfterEachNewConnectionOnlyAsTheSavedHolderSays(t *testing.T) {
	for holder, want := range map[string]string{
		"claude": "false true false true",
		"person": "false false",
		"locked": "false false",
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		calls := make(chan string, 16)
		// Each connection to /events gives one state and ends, as when hand restarts.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/claude" {
				b, _ := io.ReadAll(r.Body)
				calls <- strings.TrimSuffix(strings.TrimPrefix(string(b), `{"in":`), "}")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"chrome":"up"}`))
			_ = ws.Close(websocket.StatusNormalClosure, "")
		}))
		state := filepath.Join(t.TempDir(), "state.json")
		if err := os.WriteFile(state, []byte(`{"holder":"`+holder+`","sites":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		g, err := newGate(settings, state, server.URL)
		if err != nil {
			t.Fatal(err)
		}
		g.pause = time.Millisecond
		done := make(chan struct{})
		go func() { defer close(done); g.letIn(ctx) }()

		var got []string
		for range strings.Fields(want) {
			select {
			case c := <-calls:
				got = append(got, c)
			case <-ctx.Done():
				t.Fatalf("%s: only %q", holder, got)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: got %q", holder, got)
		}
		cancel()
		<-done
		server.Close()
	}
}

func TestIdleSucceedsOnlyWhileNobodyUsesTheBrowser(t *testing.T) {
	old := selfURL
	t.Cleanup(func() { selfURL = old })

	for holder, want := range map[string]error{"claude": nil, "person": errInUse} {
		state := filepath.Join(t.TempDir(), "state.json")
		if err := os.WriteFile(state, []byte(`{"holder":"`+holder+`","sites":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		g, err := newGate(settings, state, "http://127.0.0.1:9")
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(g.private)
		selfURL = server.URL
		if err := run(context.Background(), []string{"idle"}); !errors.Is(err, want) {
			t.Errorf("holder %s: %v", holder, err)
		}
		if err := run(context.Background(), []string{"health", "gate"}); err != nil {
			t.Errorf("holder %s: health: %v", holder, err)
		}
		server.Close()
	}
}
