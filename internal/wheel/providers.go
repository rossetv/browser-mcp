package wheel

import (
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// providers are the sites that sign people in to others and hold an account of
// their own, each under its provider's name, with their short names.
var providers = map[string]string{
	"1drv.ms":             "microsoft",
	"a.co":                "amazon",
	"aka.ms":              "microsoft",
	"amzn.eu":             "amazon",
	"amzn.to":             "amazon",
	"apple.com":           "apple",
	"atlassian.com":       "atlassian",
	"atlassian.net":       "atlassian",
	"auth0.com":           "auth0",
	"bitbucket.org":       "atlassian",
	"cloud.microsoft":     "microsoft",
	"discord.com":         "discord",
	"discord.gg":          "discord",
	"dropbox.com":         "dropbox",
	"facebook.com":        "facebook",
	"fb.com":              "facebook",
	"forms.gle":           "google",
	"github.com":          "github",
	"gitlab.com":          "gitlab",
	"gmail.com":           "google",
	"goo.gl":              "google",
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
	"onenote.com":         "microsoft",
	"outlook.com":         "microsoft",
	"paypal.com":          "paypal",
	"redd.it":             "reddit",
	"reddit.com":          "reddit",
	"sharepoint.com":      "microsoft",
	"slack.com":           "slack",
	"spoti.fi":            "spotify",
	"spotify.com":         "spotify",
	"steamcommunity.com":  "steam",
	"t.co":                "x",
	"tiktok.com":          "tiktok",
	"trello.com":          "atlassian",
	"twitch.tv":           "twitch",
	"twitter.com":         "x",
	"windows.net":         "microsoft",
	"x.com":               "x",
	"ymail.com":           "yahoo",
}

// provider is the provider a site is of, and whether it is a known one. Any
// other is taken for its own, under the name it has with every ending, and with a
// dot, so that it passes for no known one.
func provider(site string) (name string, known bool) {
	if name, known = providers[site]; known {
		return name, true
	}
	ending, public := publicsuffix.PublicSuffix(site)
	if !public && strings.Contains(ending, ".") {
		return site, false // anybody can have any name at a host of other people's sites
	}
	name = strings.TrimSuffix(site, "."+ending)
	// These have a site for each country.
	if slices.Contains([]string{"amazon", "google", "yahoo"}, name) {
		return name, true
	}
	return name + ".", false
}

// loadsAs is what a site is known to load by: a known provider's stand for one
// another, and any other for itself, as a mistyped ending may be nobody's.
func loadsAs(site string) string {
	if of, known := provider(site); known {
		return of
	}
	return site
}

func ofProvider(sites []string, name string) bool {
	return slices.ContainsFunc(sites, func(site string) bool { of, _ := provider(site); return of == name })
}

// asking are the sites a hand-back adds when one is asked for: that one, and
// those of its provider's that were passed.
func asking(site string, passed []string) []string {
	of, _ := provider(site)
	asked := []string{site}
	for _, other := range passed {
		if its, _ := provider(other); its == of && other != site {
			asked = append(asked, other)
		}
	}
	// Every one of Microsoft's comes back through this one, which holds nothing of the person's.
	if of == "microsoft" {
		asked = append(asked, "microsoftonline.com")
	}
	return asked
}

// onScreen is the site to add for a page on screen, "" for none. To be on a page
// that signs people in to other sites does not say that it was asked for.
func onScreen(address string, asked []string) string {
	site := siteOf(address)
	of, known := provider(site)
	if ofProvider(asked, of) || !known && !signsInToAnother(address) {
		return site
	}
	return ""
}

// signsInToAnother says that the query of an address asks for a sign-in that
// does not go back to the address's own site.
func signsInToAnother(address string) bool {
	_, after, _ := strings.Cut(address, "?")
	query, _ := url.ParseQuery(after) // what can be read of it
	of, _ := provider(siteOf(address))
	asks, own := false, false
	for name, values := range query {
		switch strings.ToLower(name) {
		case "client_id", "oauth_token", "samlrequest":
			asks = true
		case "redirect_uri", "service":
			back := siteOf(values[0])
			its, _ := provider(back)
			if back != "" && its != of {
				return true
			}
			own = own || back != ""
		}
	}
	return asks && !own
}
