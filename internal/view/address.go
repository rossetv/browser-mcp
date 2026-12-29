package view

import (
	"net/netip"
	"net/url"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"

	"browser-mcp/internal/wire"
)

// Address cuts the address of a page for showing: the registrable domain apart
// from what comes before and after it. It is nil for one that cannot be read,
// or whose host is not in ASCII, as Chrome gives it, so that no look-alike is shown.
// A user part, path and query are never in it.
func Address(raw string) *wire.Address {
	scheme, rest, ok := strings.Cut(raw, ":")
	scheme = strings.ToLower(scheme)
	if !ok || scheme == "" {
		return nil
	}
	if scheme != "http" && scheme != "https" {
		if scheme == "about" && raw == "about:blank" {
			return &wire.Address{Site: raw}
		}
		return &wire.Address{Site: scheme + ":"}
	}
	// Only the authority is parsed: Chrome keeps paths that url.Parse refuses.
	authority, ok := strings.CutPrefix(rest, "//")
	if !ok {
		return nil
	}
	if end := strings.IndexAny(authority, `/?#\`); end >= 0 {
		authority = authority[:end]
	}
	u, err := url.Parse(scheme + "://" + authority)
	if err != nil {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.IndexFunc(host, func(r rune) bool { return r >= utf8.RuneSelf || r == '%' }) >= 0 {
		return nil
	}
	a := &wire.Address{Site: host, Secure: scheme == "https"}
	if port := u.Port(); port != "" {
		a.After = ":" + port
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Is6() {
			a.Site = "[" + host + "]"
		}
		return a
	}
	name := strings.TrimSuffix(host, ".")
	// An error means the name has no registrable domain, and is shown whole.
	if site, err := publicsuffix.EffectiveTLDPlusOne(name); err == nil {
		a.Before = strings.TrimSuffix(name, site)
		a.Site = host[len(a.Before):]
	}
	return a
}
