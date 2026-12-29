package wheel

import (
	"net/url"
	"slices"
	"strings"
)

// signIn are the sites people pass through to sign in somewhere else. Being on
// screen is not enough to add one: that would give Claude the account behind it.
var signIn = []string{
	"amazon.com",
	"apple.com",
	"auth0.com",
	"facebook.com",
	"github.com",
	"google.com",
	"linkedin.com",
	"live.com",
	"microsoft.com",
	"microsoftonline.com",
	"okta.com",
	"twitter.com",
	"x.com",
	"yahoo.com",
}

// names are the sites that lead to a sign-in site of another name, each with one
// name for its provider. A site that keeps to itself once signed in, as
// icloud.com and youtube.com do, needs none.
var names = map[string]string{
	"cloud.microsoft":     "microsoft",
	"fb.com":              "facebook.com",
	"gmail.com":           "google.com",
	"googlemail.com":      "google.com",
	"hotmail.com":         "microsoft",
	"live.com":            "microsoft",
	"microsoft.com":       "microsoft",
	"microsoft365.com":    "microsoft",
	"microsoftonline.com": "microsoft",
	"office.com":          "microsoft",
	"office365.com":       "microsoft",
	"onedrive.com":        "microsoft",
	"outlook.com":         "microsoft",
	"sharepoint.com":      "microsoft",
	"twitter.com":         "x.com",
	"ymail.com":           "yahoo.com",
}

func signsIn(site string) bool {
	// These two sign people in on a site for each country.
	return slices.Contains(signIn, site) || strings.HasPrefix(site, "amazon.") || strings.HasPrefix(site, "yahoo.")
}

// provider is the one name of the provider a site is of, empty when it is of none.
func provider(site string) string {
	if name, ok := names[site]; ok {
		return name
	}
	if signsIn(site) {
		return site
	}
	return ""
}

// withSignIn is the sites with those their provider signs people in on.
func withSignIn(sites []string, of string) []string {
	sites = slices.Clone(sites)
	for _, site := range signIn {
		if provider(site) == of && !slices.Contains(sites, site) {
			sites = append(sites, site)
		}
	}
	return sites
}

// errand is what the task opened, and where that led.
type errand struct {
	// sites are what is asked for: the site opened and the one it led to, or
	// every one of the provider's on the way.
	sites []string
	// provider is set while it is a provider itself that is asked for.
	provider string
	// opening is true until the call that opened the address is over.
	opening bool
	// through are the sign-in addresses other sites led to.
	through map[string]bool
}

// open starts anew at an address. One that is not of the web only forgets.
func (e *errand) open(address string) {
	e.sites, e.provider, e.opening = nil, "", true
	site := siteOf(address)
	// To open again the sign-in that a site led to is not to ask for its provider.
	if at, asks := request(address); site == "" || asks && e.through[at] {
		return
	}
	e.sites, e.provider = []string{site}, provider(site)
}

// goOn follows Claude's page to an address.
func (e *errand) goOn(address string) {
	site := siteOf(address)
	same := e.provider != "" && provider(site) == e.provider
	switch {
	case site == "":
	case signsIn(site) && !same:
		if e.through == nil {
			e.through = map[string]bool{}
		}
		at, _ := request(address)
		e.through[at] = true
		// What comes after may be another site's sign-in.
		if e.provider != "" {
			e.sites, e.provider = nil, ""
		}
	case slices.Contains(e.sites, site):
	case same:
		e.sites = append(e.sites, site)
	case e.opening && e.provider == "" && len(e.sites) > 0:
		e.sites = []string{e.sites[0], site}
	default:
		e.sites, e.provider = []string{site}, ""
	}
}

// asked are the sites asked for when the person takes over at an address.
func (e *errand) asked(address string) []string {
	site := siteOf(address)
	switch {
	case site == "":
		return nil
	case slices.Contains(e.sites, site), signsIn(site) && e.provider == "":
		return withSignIn(e.sites, e.provider)
	case signsIn(site):
		return nil
	}
	return []string{site}
}

// askedByTyping are the sites asked for by typing an address.
func askedByTyping(address string) []string {
	var e errand
	e.open(address)
	return e.asked(address)
}

// request is an address without its query, and whether it had one, as every
// request to sign in to another site does.
func request(address string) (at string, asks bool) {
	u, err := url.Parse(address)
	if err != nil {
		return "", false
	}
	return u.Host + u.Path, u.RawQuery != ""
}
