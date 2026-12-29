package wheel

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"browser-mcp/internal/view"
)

// providers are the sites of those who sign people in to other sites, each with
// its provider. Not here: one that keeps to itself once signed in, as
// icloud.com and youtube.com do.
var providers = map[string]string{
	"apple.com":           "apple",
	"auth0.com":           "auth0",
	"cloud.microsoft":     "microsoft",
	"facebook.com":        "facebook",
	"fb.com":              "facebook",
	"github.com":          "github",
	"gmail.com":           "google",
	"googlemail.com":      "google",
	"hotmail.com":         "microsoft",
	"linkedin.com":        "linkedin",
	"live.com":            "microsoft",
	"microsoft.com":       "microsoft",
	"microsoft365.com":    "microsoft",
	"microsoftonline.com": "microsoft",
	"office.com":          "microsoft",
	"office365.com":       "microsoft",
	"okta.com":            "okta",
	"onedrive.com":        "microsoft",
	"outlook.com":         "microsoft",
	"sharepoint.com":      "microsoft",
	"twitter.com":         "x",
	"windows.net":         "microsoft",
	"x.com":               "x",
	"ymail.com":           "yahoo",
}

// provider is the provider a site is of, empty when it is of none.
func provider(site string) string {
	// These have a site for each country.
	for _, name := range []string{"amazon", "google", "yahoo"} {
		if strings.HasPrefix(site, name+".") {
			return name
		}
	}
	return providers[site]
}

func ofProvider(sites []string, name string) bool {
	return slices.ContainsFunc(sites, func(site string) bool { return provider(site) == name })
}

// How a provider's sign-in is known: by its host, by its path, which may come
// after a version or X's "i", or by a request in its query.
var (
	signInHost = regexp.MustCompile(`(^|\.)(accounts|appleid|consent|idmsa|login|pay|payments)\.|(^|\.)(auth0|okta)\.com$`)
	signInPath = regexp.MustCompile(`^[^/]+(/i|/v[\d.]+)?/(checkpoint|consent|device(login)?|dialog|flow|login(\.php)?|` +
		`oauth2?|privacy/consent|sessions?|signup|uas)(/|$)|(^|\.)amazon\.[^/]+(/-/[^/]+)?/(ap|ax)/|^github\.com/apps/`)
	signInQuery = []string{"client_id", "oauth_token", "samlrequest"}

	// frontDoor is where somebody goes to sign in to the provider itself.
	frontDoor = regexp.MustCompile(`^[^/]+/((i/flow/)?login)?$`)

	searches = regexp.MustCompile(`^(www\.)?google\.[^/]+/(search|url)$|(^|\.)(bing|duckduckgo|search\.yahoo)\.com/`)
)

// place is an address's host and path, as a site reads them, and whether its
// query makes a request to sign in, with where that returns to. It is not ok for
// an address that cannot be read.
func place(address string) (host, at string, asks bool, returns string, ok bool) {
	u, err := url.Parse(address)
	a := view.Address(address)
	if err != nil || a == nil {
		return "", "", false, "", false
	}
	for name, values := range u.Query() {
		name = strings.ToLower(name)
		asks = asks || slices.Contains(signInQuery, name)
		if name == "redirect_uri" {
			returns = values[0]
		}
	}
	host = strings.TrimSuffix(a.Before+a.Site, ".")
	return host, host + strings.ToLower(path.Clean("/"+u.Path)), asks, returns, true
}

// signsIn says an address of a provider's is one where people sign in, to
// whichever site. One that cannot be read is taken for that.
func signsIn(address string) bool {
	host, at, asks, _, ok := place(address)
	return provider(siteOf(address)) != "" && (!ok || asks || signInHost.MatchString(host) || signInPath.MatchString(at))
}

// forAnother says a sign-in with a provider is plainly to a site not its own.
func forAnother(address string) bool {
	_, _, asks, returns, ok := place(address)
	return !ok || asks && provider(siteOf(returns)) != provider(siteOf(address))
}

func isFrontDoor(address string) bool {
	_, at, _, _, ok := place(address)
	return ok && !strings.Contains(address, "?") && frontDoor.MatchString(at)
}

func isSearch(address string) bool {
	_, at, _, _, _ := place(address)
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
	if site := siteOf(address); site != "" && !signsIn(address) && !slices.Contains(e.sites, site) {
		e.anew(site)
	}
	e.opening, e.chosen, e.before = true, true, &before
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
	of := provider(site)
	switch {
	case signsIn(address):
		e.signIn(address, of)
	case of != "" && !ofProvider(e.sites, of) && len(e.signIns(of)) > 0:
		// A page in the middle of a sign-in, such as one that asks for consent.
	case slices.Contains(e.sites, site):
		e.search = isSearch(address)
	case !e.opening || len(e.sites) == 0:
		e.anew(site)
		e.search = isSearch(address)
	case of != "" && provider(e.sites[len(e.sites)-1]) == of:
		e.sites = append(slices.Clip(e.sites), site)
	case provider(e.sites[0]) == "":
		e.sites = []string{e.sites[0], site}
	default:
		e.anew(site)
	}
	e.chosen = false
	passed := slices.DeleteFunc(slices.Clone(e.passed), func(earlier string) bool { return earlier == address })
	e.passed = append(passed[max(0, len(passed)-maxPassed+1):], address)
}

// signIn is goOn for a sign-in with a provider. It takes away what it shows not
// to be asked for, and adds only a front door that nothing led to.
func (e *errand) signIn(address, of string) {
	if e.search {
		e.anew()
	}
	door := isFrontDoor(address)
	if len(e.sites) == 0 && len(e.passed) == 0 && door {
		e.sites = []string{siteOf(address)}
	}
	unled := e.chosen && !slices.Contains(e.passed, address)
	e.sites = slices.DeleteFunc(slices.Clone(e.sites), func(site string) bool {
		switch provider(site) {
		case "":
			return false
		case of:
			return unled && !door || forAnother(address)
		}
		return unled
	})
}

// signIns are the sites of a provider's that were passed to sign in.
func (e *errand) signIns(of string) (sites []string) {
	for _, address := range e.passed {
		if site := siteOf(address); provider(site) == of && signsIn(address) {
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
		if of := provider(site); of != "" {
			sites = append(sites, e.signIns(of)...)
		}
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
