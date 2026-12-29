// Package access checks the proof Cloudflare Access sends with every request.
package access

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
)

// Header is where Cloudflare Access puts its proof.
const Header = "Cf-Access-Jwt-Assertion"

// clockSkew is allowed because a proof is sent the moment it is made, when this machine's clock may still be behind.
const clockSkew = 30 * time.Second

// Part is a part of the site with an Access application of its own.
type Part string

const (
	Site Part = "site"
	MCP  Part = "mcp"
)

// ErrRefused is the one answer to whoever is not the owner, whatever was wrong.
var ErrRefused = errors.New("refused")

// Checker is safe for concurrent use.
type Checker struct {
	issuer    string
	owner     string
	audiences map[Part]string
	keys      *keys
	refused   *refusals
	now       func() time.Time
}

// New takes the team's host, such as example.cloudflareaccess.com, the audience tag of each part, and the
// owner's email address.
func New(team string, audiences map[Part]string, owner string) *Checker {
	issuer := "https://" + team
	return &Checker{
		issuer:    issuer,
		owner:     strings.ToLower(strings.TrimSpace(owner)),
		audiences: audiences,
		keys:      newKeys(issuer + "/cdn-cgi/access/certs"),
		refused:   newRefusals(),
		now:       time.Now,
	}
}

type claims struct {
	jwt.RegisteredClaims
	Email string `json:"email"`
}

// Owner passes a proof made for this part of the site and for the owner, and gives the time it runs out.
// Any other request gets ErrRefused, and only the log says what kind of failure it was.
func (c *Checker) Owner(h http.Header, part Part) (until time.Time, err error) {
	audience, proof := c.audiences[part], h.Get(Header)
	switch {
	case proof == "":
		return c.refuse(noProof)
	case audience == "":
		return c.refuse(invalid)
	}
	var got claims
	_, err = jwt.ParseWithClaims(proof, &got, c.key,
		jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}),
		jwt.WithIssuer(c.issuer),
		jwt.WithAudience(audience),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(clockSkew),
		jwt.WithTimeFunc(c.now),
	)
	email := strings.ToLower(strings.Trim(got.Email, " "))
	if err != nil {
		return c.refuse(kindOf(err))
	}
	if strings.ContainsFunc(got.Email, unaccepted) || email == "" || email != c.owner {
		return c.refuse(notOwner)
	}
	return got.ExpiresAt.Time, nil
}

func (c *Checker) refuse(kind string) (time.Time, error) {
	c.refused.note(kind, c.now())
	return time.Time{}, ErrRefused
}

// unaccepted reports a character an address may not hold: a space other than the ASCII one, text that could
// not be decoded, or a capital that upper-casing its small letter does not give back.
func unaccepted(r rune) bool {
	l := unicode.ToLower(r)
	return r == utf8.RuneError || r != ' ' && unicode.IsSpace(r) || l != r && unicode.ToUpper(l) != r
}

func (c *Checker) key(t *jwt.Token) (any, error) {
	id, _ := t.Header["kid"].(string)
	if id == "" {
		return nil, errors.New("it names no key")
	}
	return c.keys.get(id, c.now())
}
