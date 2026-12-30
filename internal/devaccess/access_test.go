package devaccess

import (
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"browser-mcp/internal/access"
)

const team = "example.cloudflareaccess.com"

var (
	audiences = map[access.Part]string{
		access.Site: strings.Repeat("a", 64), access.MCP: strings.Repeat("c", 64),
	}
	pretend *Access
)

// The app's checker has no way to fetch keys but the default transport.
func TestMain(m *testing.M) {
	var err error
	if pretend, err = New(team, audiences); err != nil {
		panic(err)
	}
	http.DefaultTransport = pretend
	os.Exit(m.Run())
}

func TestAProofOpensItsOwnPartOnly(t *testing.T) {
	t.Parallel()
	checker := access.New(team, audiences, "alex@example.com")
	for made := range audiences {
		proof, err := pretend.Proof("alex@example.com", made)
		if err != nil {
			t.Fatal(err)
		}
		for asked := range audiences {
			_, err := checker.Owner(http.Header{access.Header: {proof}}, asked)
			if (err == nil) != (made == asked) {
				t.Errorf("a proof for %s at %s: %v", made, asked, err)
			}
		}
	}
}

func TestAProofOfAnotherMakerIsRefused(t *testing.T) {
	t.Parallel()
	other, err := New(team, audiences)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := other.Proof("alex@example.com", access.Site)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := access.New(team, audiences, "alex@example.com").Owner(http.Header{access.Header: {proof}}, access.Site); err == nil {
		t.Error("a proof signed with another key was taken")
	}
}

func TestEachPageGetsTheProofOfItsPart(t *testing.T) {
	t.Parallel()
	checker := access.New(team, audiences, "sam@example.com")
	for path, part := range map[string]access.Part{
		"/": access.Site, "/api/week": access.Site, "/connected": access.Site, "/mcpx": access.Site,
		"/mcp": access.MCP, "/mcp/": access.MCP,
	} {
		app := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if _, err := checker.Owner(r.Header, part); err != nil {
				t.Errorf("%s reached the app with a proof that gave %v", path, err)
			}
		})
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set(access.Header, "a proof of the visitor's own")
		pretend.Front(app, "sam@example.com").ServeHTTP(httptest.NewRecorder(), r)
	}
}

func TestACookieSignsInAnotherPersonForThatRequestOnly(t *testing.T) {
	t.Parallel()
	var passed []bool
	app := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, err := access.New(team, audiences, "alex@example.com").Owner(r.Header, access.Site)
		passed = append(passed, err == nil)
	})
	front := pretend.Front(app, "sam@example.com")
	as := httptest.NewRequest(http.MethodGet, "/", nil)
	as.AddCookie(&http.Cookie{Name: "dev-as", Value: "alex@example.com"})
	front.ServeHTTP(httptest.NewRecorder(), as)
	front.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if !slices.Equal(passed, []bool{true, false}) {
		t.Errorf("the app let in %v", passed)
	}
}

func TestNobodyOutsideIsCalled(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"https://elsewhere.example/", "http://" + team + keysPath} {
		if resp, err := http.Get(address); err == nil {
			_ = resp.Body.Close()
			t.Errorf("%s was answered", address)
		}
	}
}
