package wheel

// signIn are the sites people pass through to sign in somewhere else. Being on
// screen is not enough to add one: that would give Claude the account behind it.
var signIn = map[string]bool{
	"amazon.com":          true,
	"apple.com":           true,
	"auth0.com":           true,
	"facebook.com":        true,
	"github.com":          true,
	"google.com":          true,
	"linkedin.com":        true,
	"live.com":            true,
	"microsoft.com":       true,
	"microsoftonline.com": true,
	"okta.com":            true,
	"twitter.com":         true,
	"x.com":               true,
	"yahoo.com":           true,
}

// names are a provider's other names, each with the site its sign-in is on.
var names = map[string]string{
	"fb.com":           "facebook.com",
	"gmail.com":        "google.com",
	"googlemail.com":   "google.com",
	"hotmail.com":      "live.com",
	"icloud.com":       "apple.com",
	"microsoft365.com": "microsoftonline.com",
	"office.com":       "microsoftonline.com",
	"outlook.com":      "live.com",
	"twitter.com":      "x.com",
}

// named is one name for all of a provider's.
func named(site string) string {
	if name, ok := names[site]; ok {
		return name
	}
	return site
}
