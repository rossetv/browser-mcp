package wheel

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"browser-mcp/internal/view"
)

// providers are the sites that many pages lead to and that hold an account of
// their own: of those who sign people in to other sites, each under its
// provider's name with its short names, and of searches.
var providers = map[string]string{
	"a.co":                "amazon",
	"amzn.eu":             "amazon",
	"amzn.to":             "amazon",
	"apple.com":           "apple",
	"atlassian.com":       "atlassian",
	"auth0.com":           "auth0",
	"bing.com":            "bing",
	"bitbucket.org":       "atlassian",
	"cloud.microsoft":     "microsoft",
	"discord.com":         "discord",
	"dropbox.com":         "dropbox",
	"duckduckgo.com":      "duckduckgo",
	"facebook.com":        "facebook",
	"fb.com":              "facebook",
	"github.com":          "github",
	"gitlab.com":          "gitlab",
	"gmail.com":           "google",
	"googlemail.com":      "google",
	"hotmail.com":         "microsoft",
	"instagram.com":       "instagram",
	"linkedin.com":        "linkedin",
	"live.com":            "microsoft",
	"lnkd.in":             "linkedin",
	"microsoft.com":       "microsoft",
	"microsoft365.com":    "microsoft",
	"microsoftonline.com": "microsoft",
	"office.com":          "microsoft",
	"office365.com":       "microsoft",
	"okta.com":            "okta",
	"onedrive.com":        "microsoft",
	"outlook.com":         "microsoft",
	"reddit.com":          "reddit",
	"sharepoint.com":      "microsoft",
	"slack.com":           "slack",
	"spotify.com":         "spotify",
	"steamcommunity.com":  "steam",
	"tiktok.com":          "tiktok",
	"trello.com":          "atlassian",
	"twitch.tv":           "twitch",
	"twitter.com":         "x",
	"windows.net":         "microsoft",
	"x.com":               "x",
	"ymail.com":           "yahoo",
}

// provider is the provider a site is of, and whether it is a known one. Any
// other site is taken for its own.
func provider(site string) (name string, known bool) {
	// These have a site for each country.
	for _, name := range []string{"amazon", "google", "yahoo"} {
		if strings.HasPrefix(site, name+".") {
			return name, true
		}
	}
	if name, known = providers[site]; known {
		return name, true
	}
	return site, false
}

func ofProvider(sites []string, name string) bool {
	return slices.ContainsFunc(sites, func(site string) bool { of, _ := provider(site); return of == name })
}

// How a provider's sign-in is known: by its host, by its path, which may come
// after a version or X's "i", or by a request in its query.
var (
	signInHost = regexp.MustCompile(`(^|\.)(accounts|appleid|consent|id|idmsa|login|a?pay(ments)?(-[^.]+)?|signin)\.|(^|\.)(auth0|okta)\.com$`)
	signInPath = regexp.MustCompile(`^[^/]+(/i|/v[\d.]+)?/(checkpoint|consent|device(login)?|dialog|flow|login(\.php)?|` +
		`oauth2?|openid|privacy/consent|sessions?|signin|signup|uas)(/|$)|/authorize(/|$)|/(accounts?|users)/(login|sign_?in)$|` +
		`(^|\.)amazon\.[^/]+(/-/[^/]+)?/(ap|ax)/|^github\.com/apps/`)
	signInQuery = []string{"client_id", "oauth_token", "samlrequest"}

	// frontDoor is where somebody goes to sign in to the provider itself.
	frontDoor = regexp.MustCompile(`^[^/]+/((i/flow/|uas/|accounts/)?login|login\.php|signin|users/sign_in)?$|\.okta\.com/app/userhome$`)

	searches = regexp.MustCompile(`^(www\.)?google\.[^/]+/(search|url)$|(^|\.)(bing|duckduckgo|search\.yahoo)\.com/`)
)

// place is an address's host and path, as a site reads them, and what its query
// holds of signInQuery and redirect_uri, by names in lower case. It is not ok for
// an address that cannot be read.
func place(address string) (host, at string, query map[string]string, ok bool) {
	u, err := url.Parse(address)
	a := view.Address(address)
	if err != nil || a == nil {
		return "", "", nil, false
	}
	query = map[string]string{}
	for name, values := range u.Query() {
		if name = strings.ToLower(name); name == "redirect_uri" || slices.Contains(signInQuery, name) {
			query[name] = values[0]
		}
	}
	host = strings.TrimSuffix(a.Before+a.Site, ".")
	return host, host + strings.ToLower(path.Clean("/"+u.Path)), query, true
}

func asks(query map[string]string) bool {
	return slices.ContainsFunc(signInQuery, func(name string) bool { _, has := query[name]; return has })
}

// signsIn says an address is one where people sign in: at a provider to
// whichever site, and one that cannot be read is taken for that, or at any site
// to another.
func signsIn(address string) bool {
	host, at, query, ok := place(address)
	if _, known := provider(siteOf(address)); !known {
		return forAnother(address)
	}
	return !ok || asks(query) || signInHost.MatchString(host) || signInPath.MatchString(at)
}

// forAnother says a sign-in is plainly to a site other than its own.
func forAnother(address string) bool {
	_, _, query, _ := place(address)
	if _, saml := query["samlrequest"]; saml {
		return true
	}
	of, known := provider(siteOf(address))
	to, _ := provider(siteOf(query["redirect_uri"]))
	return asks(query) && to != of && (known || to != "")
}

func isFrontDoor(address string) bool {
	_, at, _, ok := place(address)
	return ok && !strings.Contains(address, "?") && frontDoor.MatchString(at)
}

func isSearch(address string) bool {
	_, at, _, _ := place(address)
	return searches.MatchString(at)
}

// errand is what the task is after: the last page that was no sign-in, with the
// address opened that led to it. A sign-in belongs to the page that led there.
type errand struct {
	sites []string
	// passed are the last addresses gone to since it began.
	passed []string
	// search is true while that page is a search, which leads anywhere.
	search bool
	// opening is true until the address opened has led to a page, and chosen until
	// the first address of a call, where no page led to it.
	opening, chosen bool
	// before is the errand that an opening replaced, and late one whose opening failed.
	before, late *errand
}

const maxPassed = 50

func (e *errand) anew(sites ...string) {
	*e = errand{sites: sites, opening: e.opening, chosen: e.chosen, before: e.before}
}

// open is Claude opening an address.
func (e *errand) open(address string) {
	before := *e
	before.before, before.late = nil, nil
	itself := !signsIn(address) || isFrontDoor(address) && !slices.Contains(e.passed, address)
	if site := siteOf(address); site != "" && itself && !slices.Contains(e.sites, site) {
		e.anew(site)
	}
	e.opening, e.chosen, e.before = true, !itself, &before
	e.goOn(address)
}

// stay is where Claude's page is once a call is over. Where it was before an
// opening, that did not work, and counts only if its page loads after all.
func (e *errand) stay(address string) {
	if e.opening && slices.Contains(e.before.passed, address) {
		failed := *e
		*e = *e.before
		e.late = &failed
	}
	e.goOn(address)
	// Nowhere yet, its page may still load.
	e.opening, e.chosen = e.opening && siteOf(address) == "", false
}

// goOn follows Claude's page to an address.
func (e *errand) goOn(address string) {
	site := siteOf(address)
	if site == "" {
		return
	}
	if e.late != nil && slices.Contains(e.late.passed, address) {
		*e = *e.late
	}
	of, known := provider(site)
	found := e.search || e.chosen && isSearch(address)
	switch {
	case signsIn(address):
		e.signIn(address, of)
	case slices.Contains(e.sites, site):
		e.search = isSearch(address)
	case (known || len(e.through(of)) > 0) && !ofProvider(e.sites, of) && !found:
		// Only passed through, as far as anybody can tell: it may be a step of a sign-in.
	case !e.opening || len(e.sites) == 0:
		e.anew(site)
		e.search = isSearch(address)
	case known && ofProvider(e.sites, of):
		e.sites = append(slices.Clip(e.sites), site)
	default:
		first := e.sites[0]
		e.anew(site)
		if _, known := provider(first); !known {
			e.sites = []string{first, site}
		}
	}
	e.chosen = false
	passed := slices.DeleteFunc(slices.Clone(e.passed), func(earlier string) bool { return earlier == address })
	e.passed = append(passed[max(0, len(passed)-maxPassed+1):], address)
}

// signIn is goOn for a sign-in. It takes away the providers that it shows not to
// be asked for, and adds only a front door that a search led to.
func (e *errand) signIn(address, of string) {
	if e.search && !ofProvider(e.sites, of) {
		e.anew()
		if isFrontDoor(address) {
			e.sites = []string{siteOf(address)}
		}
	}
	unled := e.chosen && !slices.Contains(e.passed, address)
	another := forAnother(address)
	e.sites = slices.DeleteFunc(slices.Clone(e.sites), func(site string) bool {
		theirs, known := provider(site)
		return known && (unled || another && theirs == of)
	})
}

// through are the sites of a provider's that were passed.
func (e *errand) through(of string) (sites []string) {
	for _, address := range e.passed {
		site := siteOf(address)
		if its, _ := provider(site); its == of {
			sites = append(sites, site)
		}
	}
	return sites
}

// askedAt are the sites asked for when the person takes over at an address.
func (e *errand) askedAt(address string) []string {
	if siteOf(address) == "" {
		return nil
	}
	e.goOn(address)
	sites := slices.Clone(e.sites)
	for _, site := range e.sites {
		of, _ := provider(site)
		sites = append(sites, e.through(of)...)
	}
	return withSignIn(sites)
}

// askedByTyping are the sites asked for by typing an address.
func askedByTyping(address string) []string {
	if site := siteOf(address); site != "" {
		return withSignIn([]string{site})
	}
	return nil
}

// withSignIn adds the one site that every one of Microsoft's comes back through.
// It holds nothing of the person's, so it may go with any of them.
func withSignIn(sites []string) []string {
	if ofProvider(sites, "microsoft") {
		sites = append(sites, "microsoftonline.com")
	}
	slices.Sort(sites)
	return slices.Compact(sites)
}
