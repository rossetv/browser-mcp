package hand

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"browser-mcp/internal/wire"
)

func TestOnlyTheGateAndThisMachineAreAnswered(t *testing.T) {
	gate := []net.IP{net.ParseIP("172.21.0.3")}
	var unknown error
	h := newHand(Options{lookup: func(_ context.Context, _, host string) ([]net.IP, error) {
		if host != "gate" {
			return nil, errors.New("no such host")
		}
		return gate, unknown
	}})
	handler := h.server(context.Background()).Handler
	answer := func(from string) int {
		r := httptest.NewRequest(http.MethodGet, "http://"+wire.HandHost+"/state", nil)
		r.RemoteAddr = from
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	check := func(what, from string, want int) {
		if got := answer(from); got != want {
			t.Errorf("%s: %d, want %d", what, got, want)
		}
	}
	check("the gate", "172.21.0.3:40000", http.StatusOK)
	check("the health check", "127.0.0.1:40000", http.StatusOK)
	check("a neighbour", "172.21.0.4:40000", http.StatusForbidden)
	gate = []net.IP{net.ParseIP("172.21.0.9")}
	check("the gate at its next address", "172.21.0.9:40000", http.StatusOK)
	check("its last address", "172.21.0.3:40000", http.StatusForbidden)
	unknown = errors.New("no such host")
	check("anybody while there is no gate", "172.21.0.9:40000", http.StatusForbidden)
}
