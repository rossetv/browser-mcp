package site

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestARequestForAnotherHostIsLoggedAtMostOnceAMinuteAndCutShort(t *testing.T) {
	var log bytes.Buffer
	s, err := New(Options{URL: "https://browser.example.com", Log: slog.New(slog.NewTextHandler(&log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	ask := func(host string) string {
		log.Reset()
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = host
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("got %d", w.Code)
		}
		return log.String()
	}

	line := ask(`typo.example.com" reason="forged`)
	for _, want := range []string{`reason="wrong host"`, "want=browser.example.com", `got="typo.example.com\" reason=\"forged"`} {
		if !strings.Contains(line, want) {
			t.Errorf("the line %q lacks %q", line, want)
		}
	}
	now = now.Add(59 * time.Second)
	if line := ask("other.example.com"); line != "" {
		t.Errorf("a second line within a minute: %q", line)
	}
	now = now.Add(time.Second)
	long := strings.Repeat("a", 5000)
	if line := ask(long); !strings.Contains(line, "got=aaaa") || len(line) > 500 {
		t.Errorf("after a minute, a long host gave a line of %d bytes", len(line))
	}
}
