// Package config reads the settings, each command its own, and refuses to go on without valid ones.
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"browser-mcp/internal/egress"
)

const prefix = "BROWSER_MCP_"

// The values deploy/.env.example carries: one left unchanged stops the command.
var examples = []string{
	"https://browser.example.com",
	"example.cloudflareaccess.com",
	strings.Repeat("0", 64),
	strings.Repeat("1", 64),
	"you@example.com",
	"apps.example.com",
	"home.example.com",
	"192.0.2.53",
}

var (
	teamForm     = regexp.MustCompile(`^([a-z0-9-]+\.)+cloudflareaccess\.com$`)
	audienceForm = regexp.MustCompile(`^[0-9a-f]{64}$`)
	ownerForm    = regexp.MustCompile(`^[^@\s,;<>"']+@[^@\s,;<>"']+\.[^@\s,;<>"']+$`)
	nameForm     = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)
	// A name whose last label has a letter, so that an IP address is not taken for one.
	hostForm = regexp.MustCompile(`^([a-z0-9_-]+\.)+[a-z0-9_-]*[a-z][a-z0-9_-]*$`)
	// An IPv4 address written as fewer or other numbers, as a browser would read it.
	numberForm = regexp.MustCompile(`(^|\.)([0-9]+|0x[0-9a-f]*)$`)
)

// Gate is what the gate needs.
type Gate struct {
	Site         string // such as https://browser.example.com, no slash at the end
	Team         string // the Access team's host
	AudienceSite string
	AudienceMCP  string
	Owner        string // in lower case
}

// LoadGate reads the gate's settings. Like every loader here, its error names everything wrong,
// one to a line, and never a value.
func LoadGate() (Gate, error) { return loadGate(os.Getenv) }

// LoadEgress reads the proxy's settings. The site's own host is always among the blocked ones.
func LoadEgress() (egress.Options, error) { return loadEgress(os.Getenv) }

// LoadUpdateHour reads the hour of the updater's nightly check, in the zone TZ names.
func LoadUpdateHour() (int, error) { return loadUpdateHour(os.Getenv) }

type reader struct {
	getenv   func(string) string
	problems []error
}

func (r *reader) bad(name, what string) {
	r.problems = append(r.problems, fmt.Errorf("%s%s %s", prefix, name, what))
}

func (r *reader) err() error { return errors.Join(r.problems...) }

func (r *reader) get(name string) string { return strings.TrimSpace(r.getenv(prefix + name)) }

// required gives the setting if it is there, changed from the example and good.
func (r *reader) required(name string, good func(string) bool, want string) string {
	v := r.get(name)
	switch {
	case v == "":
		r.bad(name, "is missing: it must be "+want)
	case isExample(v):
		r.bad(name, "still holds the example's value: it must be "+want)
	case !good(v):
		r.bad(name, "is wrong: it must be "+want)
	default:
		return v
	}
	return ""
}

// list gives the entries, split at commas and spaces, each made by clean, which refuses one with ""
// and may say what is wrong with it beyond not being what is wanted.
func (r *reader) list(name string, clean func(string) (entry, why string), want string) []string {
	var entries []string
	for _, field := range strings.FieldsFunc(r.get(name), func(c rune) bool {
		return c == ',' || c == ' ' || c == '\t' || c == '\n' || c == '\r'
	}) {
		switch entry, why := clean(field); {
		case why != "":
			r.bad(name, "is wrong: "+why)
		case entry == "":
			r.bad(name, "is wrong: each entry must be "+want)
		case isExample(entry):
			r.bad(name, "still holds the example's value: each entry must be "+want)
		default:
			entries = append(entries, entry)
		}
	}
	return entries
}

func isExample(v string) bool { return slices.Contains(examples, strings.ToLower(v)) }

func (r *reader) site() string {
	return r.required("SITE_URL", isSite, "the site's address in lower case, such as https://browser.example.com, with nothing after the host")
}

func isSite(v string) bool {
	u, err := url.Parse(v)
	if err != nil || v != "https://"+strings.ToLower(u.Host) || !hostForm.MatchString(u.Hostname()) {
		return false
	}
	// A browser leaves port 443 out of the Origin it sends, which would then not match.
	if u.Port() == "" {
		return u.Host == u.Hostname()
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port != 0 && port != 443
}

func loadGate(getenv func(string) string) (Gate, error) {
	r := &reader{getenv: getenv}
	const audience = "the audience tag of its Access application, 64 characters from 0-9 and a-f"
	c := Gate{
		Site:         r.site(),
		Team:         r.required("ACCESS_TEAM", teamForm.MatchString, "the Access team's host, such as example.cloudflareaccess.com"),
		AudienceSite: r.required("ACCESS_AUD_SITE", audienceForm.MatchString, audience),
		AudienceMCP:  r.required("ACCESS_AUD_MCP", audienceForm.MatchString, audience),
		Owner:        strings.ToLower(r.required("OWNER", ownerForm.MatchString, "the one email address that may come in")),
	}
	if c.AudienceSite != "" && c.AudienceSite == c.AudienceMCP {
		r.bad("ACCESS_AUD_SITE", "is the same as "+prefix+"ACCESS_AUD_MCP: each part needs an Access application of its own, or a proof for one opens the other")
	}
	if err := r.err(); err != nil {
		return Gate{}, err
	}
	return c, nil
}

func loadEgress(getenv func(string) string) (egress.Options, error) {
	r := &reader{getenv: getenv}
	site := r.site()
	o := egress.Options{
		BlockedSites: r.list("BLOCKED_SITES", blockedSite, "a bare host name, in punycode if it is not ASCII"),
		BlockedHomes: r.list("BLOCKED_HOMES", blockedHome, "a host name that can be looked up, or an IPv4 address"),
		Resolvers:    r.list("RESOLVER", resolver, "the IPv4 address of a DNS server, with a port if it is not 53"),
	}
	if err := r.err(); err != nil {
		return egress.Options{}, err
	}

	u, err := url.Parse(site)
	if err != nil {
		return egress.Options{}, errors.New(prefix + "SITE_URL is wrong")
	}
	host := u.Hostname()
	covered := slices.ContainsFunc(o.BlockedSites, func(s string) bool {
		return host == s || strings.HasSuffix(host, "."+s)
	})
	if !covered {
		o.BlockedSites = append(o.BlockedSites, host)
	}
	return o, nil
}

// The browser never connects over IPv6, so such an entry would block nothing that is not blocked.
const noIPv6 = "an entry is an IPv6 address or prefix: IPv6 needs no entry, so take it out"

func isIPv6(v string) bool {
	v = strings.Trim(v, "[]")
	if ip, err := netip.ParseAddr(v); err == nil {
		return !ip.Is4()
	}
	prefix, err := netip.ParsePrefix(v)
	return err == nil && !prefix.Addr().Is4()
}

// blockedSite refuses an address however it is written: a name that leads to it would pass.
func blockedSite(v string) (string, string) {
	v = strings.TrimRight(strings.ToLower(v), ".")
	switch {
	case isIPv6(v):
		return "", noIPv6
	case numberForm.MatchString(v):
		return "", "an entry is an IP address, which a name leading there would pass: put it in " + prefix + "BLOCKED_HOMES"
	case !nameForm.MatchString(v):
		return "", ""
	}
	return v, ""
}

func blockedHome(v string) (string, string) {
	v = strings.TrimRight(strings.ToLower(v), ".")
	if isIPv6(v) {
		return "", noIPv6
	}
	if ip, err := netip.ParseAddr(v); err == nil {
		if egress.NeverHome(ip) {
			return "", "an entry is a private or reserved address, which is refused anyway: give the public address that sites see for your home"
		}
		return v, ""
	}
	if !hostForm.MatchString(v) {
		return "", ""
	}
	return v, ""
}

// resolver refuses a name, which would be looked up by Docker's resolver, that knows the other containers.
func resolver(v string) (string, string) {
	if a, err := netip.ParseAddr(v); err == nil && a.Is4() {
		return v, ""
	}
	if a, err := netip.ParseAddrPort(v); err == nil && a.Addr().Is4() && a.Port() != 0 {
		return v, ""
	}
	return "", ""
}

func loadUpdateHour(getenv func(string) string) (int, error) {
	r := &reader{getenv: getenv}
	hour := 4
	if v := r.get("UPDATE_HOUR"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 23 {
			r.bad("UPDATE_HOUR", "is wrong: it must be an hour from 0 to 23")
		}
		hour = n
	}
	// Go takes a zone it does not know for UTC without a word. It reads a leading colon as nothing.
	if _, err := time.LoadLocation(strings.TrimPrefix(getenv("TZ"), ":")); err != nil {
		r.problems = append(r.problems, errors.New("TZ is wrong: it must be a time zone, such as Europe/London"))
	}
	if err := r.err(); err != nil {
		return 0, err
	}
	return hour, nil
}
