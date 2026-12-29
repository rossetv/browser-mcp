package access

import (
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// logEvery keeps a flood of refused requests from filling the log.
const logEvery = time.Minute

// The kinds of refusal the log tells apart. They are fixed words, so that nothing from a request gets in.
const (
	noProof  = "no proof"
	notOwner = "not the owner"
	invalid  = "not valid"
)

var kinds = []struct {
	err  error
	kind string
}{
	{jwt.ErrTokenMalformed, "malformed"},
	{jwt.ErrTokenUnverifiable, "no key to check its signature with"},
	{jwt.ErrTokenSignatureInvalid, "wrong signature"},
	{jwt.ErrTokenExpired, "expired"},
	{jwt.ErrTokenInvalidAudience, "wrong audience"},
	{jwt.ErrTokenInvalidIssuer, "wrong issuer"},
}

func kindOf(err error) string {
	for _, k := range kinds {
		if errors.Is(err, k.err) {
			return k.kind
		}
	}
	return invalid
}

// refusals logs one line for each kind a minute at most, with how many there were since the last.
type refusals struct {
	mu     sync.Mutex
	log    *slog.Logger
	last   map[string]time.Time
	unsaid map[string]int
}

func newRefusals() *refusals {
	return &refusals{log: slog.Default(), last: map[string]time.Time{}, unsaid: map[string]int{}}
}

func (r *refusals) note(kind string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unsaid[kind]++
	if last, ok := r.last[kind]; ok && now.Sub(last) < logEvery {
		return
	}
	r.log.Warn("refused a request", "reason", kind, "count", r.unsaid[kind])
	r.last[kind], r.unsaid[kind] = now, 0
}
