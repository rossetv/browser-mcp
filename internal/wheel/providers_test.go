package wheel

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"browser-mcp/internal/wire"
)

const (
	shop   = "https://www.harbourstays.example/rooms"
	back   = "redirect_uri=https%3A%2F%2Fwww.harbourstays.example%2Fcb&response_type=code&state=1"
	search = "https://www.google.com/search?q=stays"
	inbox  = "https://outlook.live.com/mail/0/"
)

// through has Claude's page go through addresses to the last.
func (r *rig) through(addresses ...string) {
	if r.task == "" {
		r.begin()
	}
	for _, address := range addresses {
		r.Passed(address)
		r.f.url = address
	}
}

func (r *rig) askFor(site string) {
	r.t.Helper()
	var err error
	r.asked, err = r.Ask(ctx, r.task, site)
	r.must(err)
}

// given is what the page says a hand-back at an address adds, which must be what it then adds.
func (r *rig) given(left string) []string {
	r.t.Helper()
	got := r.View("p1", &wire.Page{URL: left}).Adds
	r.f.screen = left
	r.must(r.Give(ctx, "p1"))
	if !slices.Equal(r.sites, got) && len(got) > 0 {
		r.t.Errorf("the page said %q, and added are %q", got, r.sites)
	}
	slices.Sort(got)
	return got
}

func TestAHandBackAddsTheSiteNamedAndTheOneOnScreen(t *testing.T) {
	const (
		google   = "https://accounts.google.com/o/oauth2/v2/auth?client_id=shop&" + back
		item     = "https://www.amazon.co.uk/dp/B000"
		linkedIn = "https://www.linkedin.com/in/sam"
		signer   = "https://sso.signer.example/"
	)
	stays := []string{"harbourstays.example"}
	for name, x := range map[string]struct {
		way  []string // to where Claude asks
		site string
		left string
		adds []string
	}{
		"Outlook": {[]string{"https://outlook.live.com/", "https://www.microsoft.com/en-us/microsoft-365/outlook/email"}, "outlook.com", inbox,
			[]string{"live.com", "microsoft.com", "microsoftonline.com", "outlook.com"}},
		"Outlook found by a search":     {[]string{search, "https://outlook.live.com/mail/"}, "outlook.live.com", inbox, []string{"live.com", "microsoftonline.com"}},
		"Outlook left at its sign-in":   {[]string{"https://outlook.office.com/mail/"}, "outlook.office.com", "https://login.live.com/oauth20_authorize.srf?client_id=1", []string{"live.com", "microsoftonline.com", "office.com"}},
		"Amazon":                        {[]string{"https://www.amazon.co.uk/"}, "amazon.co.uk", "https://www.amazon.co.uk/ap/signin?openid.return_to=x", []string{"amazon.co.uk"}},
		"Amazon found by a search":      {[]string{search, item}, "amazon.co.uk", item, []string{"amazon.co.uk"}},
		"Amazon by an ad":               {[]string{search, "https://www.google.com/aclk?sa=l", "https://www.googleadservices.com/pagead/aclk?sa=L", item}, "amazon.co.uk", item, []string{"amazon.co.uk"}},
		"Amazon of another country":     {[]string{"https://www.amazon.ie/"}, "amazon.com", item, []string{"amazon.co.uk", "amazon.com", "amazon.ie"}},
		"GitHub found by a search":      {[]string{search, "https://github.com/harbour"}, "github.com", "https://github.com/login", []string{"github.com"}},
		"LinkedIn found by a search":    {[]string{search, linkedIn}, "linkedin.com", linkedIn, []string{"linkedin.com"}},
		"a GitHub page's LinkedIn":      {[]string{"https://github.com/harbour", linkedIn}, "linkedin.com", linkedIn, []string{"linkedin.com"}},
		"a document's Dropbox":          {[]string{"https://docs.google.com/document/d/1", "https://www.dropbox.com/s/1"}, "dropbox.com", "https://www.dropbox.com/login", []string{"dropbox.com"}},
		"Google at a shop":              {[]string{shop, google}, "harbourstays.example", google, stays},
		"Google left on its own page":   {[]string{shop, google}, "harbourstays.example", "https://myaccount.google.com/", stays},
		"Google's payments at a shop":   {[]string{shop, "https://payments.google.com/gp/w/u/0/home"}, "harbourstays.example", "https://payments.google.com/gp/w/u/0/home", stays},
		"Google's payments, asked for":  {[]string{"https://payments.google.com/gp/w/u/0/home"}, "payments.google.com", "https://payments.google.com/gp/w/u/0/home", []string{"google.com"}},
		"Apple at a shop":               {[]string{shop, "https://appleid.apple.com/auth/authorize"}, "harbourstays.example", "https://appleid.apple.com/auth/authorize", stays},
		"PayPal's login at a shop":      {[]string{shop, "https://www.paypal.com/signin"}, "harbourstays.example", "https://www.paypal.com/signin", stays},
		"a payment at PayPal":           {[]string{shop, "https://www.paypal.com/checkoutnow?token=1"}, "harbourstays.example", "https://www.paypal.com/checkoutnow?token=1", stays},
		"a team's Jira":                 {[]string{"https://harbour.atlassian.net/browse/A-1", "https://id.atlassian.com/login?continue=x", "https://accounts.google.com/"}, "harbour.atlassian.net", "https://harbour.atlassian.net/browse/A-1", []string{"atlassian.com", "atlassian.net"}},
		"a form by its short link":      {[]string{"https://forms.gle/1", "https://docs.google.com/forms/d/1"}, "docs.google.com", "https://accounts.google.com/", []string{"forms.gle", "google.com"}},
		"a file by its short link":      {[]string{"https://1drv.ms/w/1", "https://onedrive.live.com/edit"}, "onedrive.live.com", "https://onedrive.live.com/edit", []string{"1drv.ms", "live.com", "microsoftonline.com"}},
		"a shop by X's short link":      {[]string{"https://t.co/1", shop}, "harbourstays.example", shop, stays},
		"X by its short link":           {[]string{"https://t.co/1", "https://x.com/harbour"}, "x.com", "https://x.com/harbour", []string{"t.co", "x.com"}},
		"Amazon by its short link":      {[]string{"https://amzn.eu/d/1", item}, "amazon.co.uk", item, []string{"amazon.co.uk", "amzn.eu"}},
		"a shop's own second domain":    {[]string{"https://harbour.ie/", "https://signin.harbour.net/?client_id=1"}, "harbour.ie", "https://signin.harbour.net/?client_id=1", []string{"harbour.ie", "harbour.net"}},
		"airbnb.com, which leads to ie": {[]string{"https://airbnb.com/", "https://www.airbnb.ie/"}, "airbnb.com", "https://www.airbnb.ie/", []string{"airbnb.com", "airbnb.ie"}},
		"left on another site":          {[]string{shop}, "harbourstays.example", "https://bayrooms.example/", []string{"bayrooms.example", "harbourstays.example"}},
		"a sign-in back to its own":     {[]string{shop}, "harbourstays.example", "https://login.bayrooms.example/?client_id=1&redirect_uri=https%3A%2F%2Fbayrooms.example%2F", []string{"bayrooms.example", "harbourstays.example"}},
		"an unlisted client_id":         {[]string{shop, signer + "?client_id=shop"}, "harbourstays.example", signer + "?client_id=shop", stays},
		"an unlisted redirect_uri":      {[]string{shop, signer + "?" + back}, "harbourstays.example", signer + "?" + back, stays},
		"an unlisted SAMLRequest":       {[]string{shop, signer + "?SAMLRequest=x"}, "harbourstays.example", signer + "?SAMLRequest=x", stays},
		"an unlisted CAS": {[]string{shop, signer}, "harbourstays.example",
			signer + "cas/login?service=https%3A%2F%2Fwww.harbourstays.example%2F", stays},
		"an unlisted oauth_token": {[]string{shop, signer + "?oauth_token=1"}, "harbourstays.example", signer + "?oauth_token=1", stays},
		// Whose name is like a provider's gets nothing of the provider's.
		"a stranger named like GitHub":                {[]string{"https://github.evil.example/", "https://github.example/", "https://github.com/login"}, "github.example", "https://github.com/", []string{"github.example"}},
		"a stranger named like Google, at a host":     {[]string{"https://google.vercel.app/", "https://accounts.google.com/"}, "google.vercel.app", "https://accounts.google.com/", []string{"google.vercel.app"}},
		"two strangers at hosts, of one name":         {[]string{"https://harbour.vercel.app/", "https://harbour.pages.dev/"}, "harbour.vercel.app", "https://harbour.vercel.app/", []string{"harbour.vercel.app"}},
		"an address in capitals, with www and a path": {[]string{shop}, " HTTPS://WWW.HarbourStays.Example/rooms?q=1 ", shop, stays},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.through(x.way...)
			r.askFor(x.site)
			// Neither where Claude goes next nor a link opened late changes what is added.
			r.through("https://github.com/later", "https://www.google.com/", "https://amazon.fr/", "https://www.office.com/", "https://harbourstays.net/")
			r.must(r.Hello(ctx, "p1", r.asked))
			if got := r.given(x.left); !slices.Equal(got, x.adds) {
				t.Errorf("adds %q, want %q", got, x.adds)
			}
		})
	}
}

func TestASignInInAPopUpWindowAddsTheShopAlone(t *testing.T) {
	for _, address := range []string{"https://accounts.google.com/gsi/select", "https://appleid.apple.com/auth/authorize", "https://www.paypal.com/signin"} {
		r := newRig(t)
		r.hand = popping{r.f, true}
		r.through(shop)
		r.askFor("harbourstays.example")
		r.must(r.Hello(ctx, "p1", r.asked))
		r.f.screen = address
		r.must(r.Give(ctx, "p1"))
		if want := []string{"harbourstays.example"}; !slices.Equal(r.sites, want) {
			t.Errorf("left at %s: added %q, want %q", address, r.sites, want)
		}
	}
}

func TestNoLinkIsMadeForWhatIsNoSiteOfTheTask(t *testing.T) {
	r := newRig(t)
	r.through("https://www.google.com/", "http://10.11.12.13/", "http://gate:8080/", "https://co.uk/", "https://harbour.vercel.app/", shop)
	for _, site := range []string{"bayrooms.example", "github.com", "co.uk", "example", "vercel.app", "google", "", " ", "the shop",
		"https://", "javascript:alert(1)", "file:///etc/passwd", "10.11.12.13", "gate", "http://gate:8080/", "[::1]", "localhost"} {
		if id, err := r.Ask(ctx, r.task, site); !errors.Is(err, ErrSite) || id != "" {
			t.Errorf("%q: %q, %v", site, id, err)
		}
	}

	// What an earlier task was led to does not count.
	r.must(r.Finish(ctx, r.task))
	r.task, r.f.url = "", ""
	r.through("https://github.com/")
	if _, err := r.Ask(ctx, r.task, "harbourstays.example"); !errors.Is(err, ErrSite) {
		t.Errorf("a site of the task before: %v", err)
	}
}

func TestWhatATakeOverWithNoLinkAdds(t *testing.T) {
	const signIn = "https://accounts.google.com/o/oauth2/v2/auth?client_id=shop&" + back
	for name, x := range map[string]struct {
		way  []string
		site string // that Claude asked for, though its link is not what they came by
		left string
		adds []string
	}{
		"on a site and one it leads to": {[]string{"https://airbnb.com/", "https://www.airbnb.ie/"}, "", "https://bayrooms.example/", []string{"airbnb.com", "airbnb.ie", "bayrooms.example"}},
		"on a provider's own page":      {[]string{"https://github.com/harbour", "https://github.com/login?return_to=x"}, "", "https://github.com/", []string{"github.com"}},
		"on Outlook, through Microsoft's own": {[]string{"https://outlook.com/", "https://outlook.live.com/mail/",
			"https://login.microsoftonline.com/common/oauth2/v2.0/authorize?client_id=1&redirect_uri=https%3A%2F%2Foutlook.live.com%2F"}, "", inbox, []string{"live.com", "microsoftonline.com", "outlook.com"}},
		"on a provider's that a shop leads to":   {[]string{shop, "https://github.com/harbour"}, "", "https://github.com/", []string{}},
		"in a provider's sign-in with another":   {[]string{"https://www.linkedin.com/", "https://accounts.google.com/"}, "", "https://accounts.google.com/", []string{}},
		"in a shop's sign-in that Claude opened": {[]string{signIn}, "", "https://accounts.google.com/", []string{}},
		"in a shop's sign-in":                    {[]string{shop, signIn}, "", shop, []string{"harbourstays.example"}},
		"in an unlisted sign-in":                 {[]string{shop, "https://sso.signer.example/?client_id=1"}, "", shop, []string{"harbourstays.example"}},
		"while Claude asks for them":             {[]string{"https://github.com/harbour"}, "github.com", "https://github.com/", []string{"github.com"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.through(x.way...)
			if x.site != "" {
				r.askFor(x.site)
			}
			r.take("")
			if got := r.given(x.left); !slices.Equal(got, x.adds) {
				t.Errorf("adds %q, want %q", got, x.adds)
			}
		})
	}
}

func TestALinkThatHasRunOutAsksForNothing(t *testing.T) {
	r := newRig(t)
	r.through("https://github.com/harbour")
	r.askFor("github.com")
	r.k.pass(linkLife - time.Minute)
	r.through(shop)
	r.must(r.use())
	r.k.pass(2 * time.Minute)
	r.take("")
	if got, want := r.given(shop), []string{"harbourstays.example"}; !slices.Equal(got, want) {
		t.Errorf("adds %q, want %q", got, want)
	}
}

func TestNoProviderThatAShopLeadsToIsAdded(t *testing.T) {
	for _, site := range strings.Fields(`1drv.ms a.co aka.ms amazon.com amazon.co.uk amzn.eu amzn.to apple.com atlassian.com
		atlassian.net auth0.com bitbucket.org cloud.microsoft discord.com discord.gg dropbox.com facebook.com fb.com forms.gle
		github.com gitlab.com gmail.com goo.gl google.com google.ie googlemail.com hotmail.com instagram.com linkedin.com live.com
		lnkd.in microsoft.com microsoft365.com microsoftonline.com office.com office365.com okta.com onedrive.com onenote.com
		outlook.com paypal.com redd.it reddit.com sharepoint.com slack.com spoti.fi spotify.com steamcommunity.com t.co tiktok.com
		trello.com twitch.tv twitter.com windows.net x.com yahoo.co.jp yahoo.com ymail.com`) {
		r := newRig(t)
		at := "https://harbour." + site + "/"
		r.through(shop, at)
		r.askFor("harbourstays.example")
		r.must(r.Hello(ctx, "p1", r.asked))
		if got := r.given(at); !slices.Equal(got, []string{"harbourstays.example"}) {
			t.Errorf("left at %s: adds %q", at, got)
		}
	}
}

func TestANameTypedAddsTheSiteItLeadsTo(t *testing.T) {
	for typed, left := range map[string]string{
		"a.co": "https://www.amazon.com/", "amzn.eu": "https://www.amazon.co.uk/", "amzn.to": "https://www.amazon.com/", "lnkd.in": "https://www.linkedin.com/",
		"goo.gl": "https://www.google.com/maps/", "discord.gg": "https://discord.com/invite/1", "onenote.com": "https://onedrive.live.com/",
		"aka.ms": "https://www.microsoft.com/", "redd.it": "https://www.reddit.com/", "spoti.fi": "https://open.spotify.com/",
		"trello.com": "https://bitbucket.org/", "atlassian.com": "https://trello.com/",
		"amazon.com":          "https://www.amazon.co.uk/",
		"facebook.com":        "https://www.facebook.com/",
		"fb.com":              "https://www.facebook.com/",
		"gmail.com":           "https://mail.google.com/mail/u/0/",
		"googlemail.com":      "https://mail.google.com/mail/u/0/",
		"google.ie":           "https://www.google.com/",
		"hotmail.com":         "https://outlook.live.com/mail/0/",
		"live.com":            "https://outlook.live.com/mail/0/",
		"microsoft365.com":    "https://m365.cloud.microsoft/",
		"microsoft.com":       "https://m365.cloud.microsoft/",
		"office365.com":       "https://outlook.cloud.microsoft/mail/",
		"office.com":          "https://m365.cloud.microsoft/",
		"onedrive.com":        "https://onedrive.live.com/",
		"outlook.com":         "https://outlook.live.com/mail/0/",
		"cloud.microsoft":     "https://outlook.live.com/mail/0/",
		"sharepoint.com":      "https://m365.cloud.microsoft/",
		"twitter.com":         "https://x.com/home",
		"yahoo.co.uk":         "https://uk.yahoo.com/",
		"ymail.com":           "https://mail.yahoo.com/",
		"accounts.google.com": "https://myaccount.google.com/",
	} {
		r := newRig(t)
		r.take(typed)
		r.f.screen = left
		r.must(r.Give(ctx, "p1"))
		if !r.Added(siteOf("https://"+typed)) || !r.Added(siteOf(left)) {
			t.Errorf("%s typed, left at %s: added %q", typed, left, r.sites)
		}
	}
}
