package wheel

import (
	"slices"
	"strings"
	"testing"

	"browser-mcp/internal/wire"
)

const (
	shop   = "https://www.harbourstays.example/rooms"
	back   = "redirect_uri=https%3A%2F%2Fwww.harbourstays.example%2Fcb&response_type=code&state=1"
	search = "https://www.google.com/search?q=stays"
)

// requests are how a shop has somebody sign in with each provider: the first
// address it sends them to, and those the provider goes on to by itself.
var requests = map[string][][]string{
	"amazon.com": {
		{"https://www.amazon.com/ap/oa?client_id=shop&" + back, "https://www.amazon.com/ap/signin?openid.return_to=https%3A%2F%2Fwww.amazon.com%2Fap%2Foa%3Fclient_id%3Dshop"},
		{"https://www.amazon.com/-/es/ap/signin"},
		{"https://payments.amazon.com/checkout"},
		{"https://apay-us.amazon.com/checkout"},
		{"https://sellercentral.amazon.com/apps/authorize/consent"},
	},
	"amazon.co.uk":       {{"https://www.amazon.co.uk/ap/oa?client_id=shop&" + back}, {"https://eu.account.amazon.co.uk/ap/oa"}},
	"apple.com":          {{"https://appleid.apple.com/auth/authorize?client_id=shop&" + back}, {"https://appleid.apple.com/auth/authorize"}, {"https://account.apple.com/auth/authorize"}},
	"atlassian.com":      {{"https://auth.atlassian.com/authorize?client_id=shop&" + back, "https://id.atlassian.com/login?continue=x"}, {"https://auth.atlassian.com/authorize"}},
	"bitbucket.org":      {{"https://bitbucket.org/site/oauth2/authorize?client_id=shop&" + back, "https://bitbucket.org/account/signin/?next=x", "https://id.atlassian.com/login?application=bitbucket"}},
	"discord.com":        {{"https://discord.com/oauth2/authorize?client_id=shop&" + back, "https://discord.com/login?redirect_to=x"}, {"https://discord.com/oauth2/authorize"}},
	"dropbox.com":        {{"https://www.dropbox.com/oauth2/authorize?client_id=shop&" + back, "https://www.dropbox.com/login?cont=x"}, {"https://www.dropbox.com/oauth2/authorize"}},
	"gitlab.com":         {{"https://gitlab.com/oauth/authorize?client_id=shop&" + back, "https://gitlab.com/users/sign_in"}, {"https://gitlab.com/oauth/authorize"}},
	"instagram.com":      {{"https://www.instagram.com/oauth/authorize?client_id=shop&" + back, "https://www.instagram.com/accounts/login/?next=x"}, {"https://www.instagram.com/oauth/authorize"}},
	"reddit.com":         {{"https://www.reddit.com/api/v1/authorize?client_id=shop&" + back, "https://www.reddit.com/login/?dest=x"}, {"https://www.reddit.com/api/v1/authorize"}},
	"slack.com":          {{"https://slack.com/openid/connect/authorize?client_id=shop&" + back, "https://slack.com/signin?redir=x"}, {"https://slack.com/oauth/v2/authorize"}},
	"spotify.com":        {{"https://accounts.spotify.com/authorize?client_id=shop&" + back, "https://accounts.spotify.com/en/login?continue=x"}, {"https://accounts.spotify.com/authorize"}},
	"steamcommunity.com": {{"https://steamcommunity.com/openid/login?openid.mode=checkid_setup", "https://steamcommunity.com/openid/loginform/?goto=x"}},
	"tiktok.com":         {{"https://www.tiktok.com/v2/auth/authorize/?client_key=shop&" + back, "https://www.tiktok.com/login?redirect_url=x"}},
	"twitch.tv":          {{"https://id.twitch.tv/oauth2/authorize?client_id=shop&" + back, "https://www.twitch.tv/login?client_id=shop"}, {"https://id.twitch.tv/oauth2/authorize"}},
	"auth0.com":          {{"https://shop.eu.auth0.com/authorize?client_id=shop&" + back, "https://shop.eu.auth0.com/u/login"}, {"https://shop.auth0.com/samlp/shop"}},
	"facebook.com": {
		{"https://www.facebook.com/v19.0/dialog/oauth?client_id=shop&" + back, "https://www.facebook.com/login.php?skip_api_login=1&next=x", "https://www.facebook.com/privacy/consent/gdp/"},
		{"https://m.facebook.com/dialog/oauth"},
	},
	"github.com": {
		{"https://github.com/login/oauth/authorize?client_id=shop&" + back, "https://github.com/login?client_id=shop&return_to=%2Flogin%2Foauth%2Fauthorize"},
		{"https://github.com/login/oauth/authorize"},
		{"https://github.com/apps/shop/installations/new", "https://github.com/login?return_to=x"},
	},
	"google.com": {
		{"https://accounts.google.com/o/oauth2/v2/auth?client_id=shop&" + back, "https://accounts.google.com/v3/signin/identifier?continue=https%3A%2F%2Faccounts.google.com%2Fsignin%2Foauth", "https://consent.google.com/ml?continue=x"},
		{"https://accounts.google.com/gsi/select?client_id=shop"},
		{"https://accounts.google.com/o/saml2/idp"},
	},
	"linkedin.com": {
		{"https://www.linkedin.com/oauth/v2/authorization?client_id=shop&" + back, "https://www.linkedin.com/uas/login?session_redirect=%2Foauth%2Fv2%2Flogin-success"},
		{"https://www.linkedin.com/uas/oauth2/authorization"},
	},
	"live.com":            {{"https://login.live.com/oauth20_authorize.srf?client_id=shop&" + back}, {"https://login.live.com/oauth20_authorize.srf"}},
	"microsoft.com":       {{"https://login.microsoft.com/common/oauth2/v2.0/authorize?client_id=shop&" + back}, {"https://login.microsoft.com/common/saml2"}},
	"microsoftonline.com": {{"https://login.microsoftonline.com/common/oauth2/v2.0/authorize?client_id=shop&" + back, "https://login.live.com/oauth20_authorize.srf?client_id=shop&" + back}, {"https://login.microsoftonline.com/common/saml2"}},
	"okta.com":            {{"https://shop.okta.com/oauth2/v1/authorize?client_id=shop&" + back, "https://shop.okta.com/signin"}, {"https://shop.okta.com/app/shop/exk1/sso/saml"}},
	"twitter.com":         {{"https://twitter.com/i/oauth2/authorize?client_id=shop&" + back, "https://x.com/i/oauth2/authorize?client_id=shop&" + back}, {"https://api.twitter.com/oauth/authenticate?oauth_token=1"}},
	"windows.net":         {{"https://login.windows.net/common/oauth2/authorize?client_id=shop&" + back}, {"https://login.windows.net/common/saml2"}},
	"x.com":               {{"https://x.com/i/oauth2/authorize?client_id=shop&" + back, "https://x.com/i/flow/login?redirect_after_login=x"}, {"https://api.x.com/oauth/authorize?oauth_token=1"}},
	"yahoo.com": {
		{"https://api.login.yahoo.com/oauth2/request_auth?client_id=shop&" + back, "https://guce.yahoo.com/consent?done=x", "https://login.yahoo.com/?done=x"},
		{"https://api.login.yahoo.com/oauth2/request_auth"},
	},
	"yahoo.co.jp": {{"https://auth.login.yahoo.co.jp/yconnect/v2/authorization?client_id=shop&" + back}},
}

// goes has Claude's page go to addresses after something it pressed.
func (r *rig) goes(on ...string) {
	for _, address := range on {
		r.Passed(address)
		r.f.url = address
	}
	r.Visited(r.task, r.f.url)
}

// adds has the person take over where Claude is and give back at an address, and
// gives what is said to be added there.
func (r *rig) adds(left string) []string {
	r.t.Helper()
	r.ask()
	r.must(r.Hello(ctx, "p1", r.asked))
	got := r.View("p1", &wire.Page{URL: left}).Adds
	r.f.screen = left
	r.must(r.Give(ctx, "p1"))
	for _, site := range got {
		if !r.Added(site) {
			r.t.Errorf("the page said %s, and it was not added", site)
		}
	}
	slices.Sort(got)
	return got
}

func TestAShopsSignInAddsTheShopAlone(t *testing.T) {
	harbour := []string{"harbourstays.example"}
	for site, ways := range requests {
		for _, way := range ways {
			last := way[len(way)-1]
			for name, does := range map[string]func(*rig){
				"by a redirect":           func(r *rig) { r.leads(shop, way...) },
				"by a link or a form":     func(r *rig) { r.leads(shop); r.goes(way...) },
				"found by a search":       func(r *rig) { r.leads(search); r.goes(append([]string{shop}, way...)...) },
				"after the provider's":    func(r *rig) { r.leads("https://www." + site + "/"); r.goes(shop); r.goes(way...) },
				"opened again":            func(r *rig) { r.leads(shop); r.goes(way...); r.leads(way[0], way[1:]...) },
				"opened again at the end": func(r *rig) { r.leads(shop, way...); r.leads(last) },
				"asked for again where the person was left": func(r *rig) {
					r.leads(shop, way...)
					r.adds(shop)
					r.goes("https://www." + site + "/home")
				},
				"in a later task": func(r *rig) {
					r.leads(shop, way...)
					r.must(r.Finish(ctx, r.task))
					r.task = ""
					r.leads(way[0], way[1:]...)
				},
				"in a later task, from its last step": func(r *rig) {
					if strings.Contains(last, "?") {
						r.leads(last)
					} else {
						r.leads(way[0]) // one that says nothing of a shop is the provider's
					}
				},
				"in a later task, after a search": func(r *rig) { r.leads(search); r.leads(way[0], way[1:]...) },
				"in a later task, after another provider's page": func(r *rig) {
					r.leads("https://github.com/harbour/stays")
					r.leads("https://www.linkedin.com/company/harbour")
					r.leads(way[0], way[1:]...)
				},
				"on the page after a failed open of the provider": func(r *rig) {
					r.leads(shop, way...)
					r.Opened(r.task, "https://www."+site+"/")
					r.Visited(r.task, r.f.url)
				},
				"in a tab gone back to": func(r *rig) {
					r.leads(shop, way...)
					r.leads("https://www." + site + "/")
					r.Returned(r.task)
					r.goes(last)
				},
			} {
				r := newRig(t)
				does(r)
				r.ask()
				r.must(r.Hello(ctx, "p1", r.asked))
				for _, left := range []string{shop, last, "https://www." + site + "/", "https://myaccount.google.com/", "https://outlook.live.com/mail/"} {
					got := r.View("p1", &wire.Page{URL: left}).Adds
					// Without the shop on screen a later task cannot know it, and an earlier
					// hand-back has added it.
					if !slices.Equal(got, harbour) && (left == shop && !r.Added(harbour[0]) || len(got) > 0) {
						t.Errorf("%s %s, left at %s: adds %q", way[0], name, left, got)
					}
				}
			}
		}
	}
}

// The addresses are where each site really led, signed out.
func TestTheProvidersOwnSiteIsAddedAtOnceAndOpensAfterwards(t *testing.T) {
	const (
		msOwn = "https://login.microsoftonline.com/common/oauth2/v2.0/authorize?client_id=9199&redirect_uri=https%3A%2F%2Foutlook.cloud.microsoft%2Fmail%2F"
		msAd  = "https://www.microsoft.com/en-us/microsoft-365/outlook/email?deeplink=%2Fmail%2F"
		inbox = "https://outlook.live.com/mail/0/"
		gmail = "https://accounts.google.com/ServiceLogin?service=mail&continue=https://mail.google.com/mail/u/0/"
		item  = "https://www.amazon.co.uk/dp/B000"
	)
	for name, x := range map[string]struct {
		way  []string // from the address opened to where it stops
		left string
		adds []string
	}{
		"Outlook":               {[]string{"https://outlook.live.com/", "https://outlook.live.com/mail/", msAd}, inbox, []string{"live.com", "microsoft.com", "microsoftonline.com"}},
		"Outlook by its name":   {[]string{"https://outlook.com/", "https://outlook.live.com/mail/"}, inbox, []string{"live.com", "microsoftonline.com", "outlook.com"}},
		"Outlook's old name":    {[]string{"https://hotmail.com/", "https://outlook.live.com/owa/", msAd}, inbox, []string{"hotmail.com", "live.com", "microsoft.com", "microsoftonline.com"}},
		"work Outlook":          {[]string{"https://outlook.office.com/mail/", "https://outlook.cloud.microsoft/mail/", msOwn}, "https://outlook.cloud.microsoft/mail/", []string{"cloud.microsoft", "microsoftonline.com", "office.com"}},
		"work Outlook, blocked": {[]string{"https://outlook.office365.com/mail/", msOwn}, "https://outlook.cloud.microsoft/mail/", []string{"cloud.microsoft", "microsoftonline.com", "office365.com"}},
		"Office":                {[]string{"https://office.com/", "https://www.office.com/", "https://m365.cloud.microsoft/"}, "https://m365.cloud.microsoft/chat", []string{"cloud.microsoft", "microsoftonline.com", "office.com"}},
		"a Microsoft account": {[]string{"https://account.microsoft.com/", "https://login.microsoftonline.com/consumers/oauth2/v2.0/authorize?client_id=81&redirect_uri=https%3A%2F%2Faccount.microsoft.com%2Fauth",
			"https://login.live.com/oauth20_authorize.srf?client_id=81&redirect_uri=https%3A%2F%2Faccount.microsoft.com%2Fauth", "https://account.microsoft.com/account"},
			"https://account.microsoft.com/", []string{"live.com", "microsoft.com", "microsoftonline.com"}},
		"somebody's SharePoint": {[]string{"https://acme.sharepoint.com/:w:/s/team/1", "https://login.microsoftonline.com/acme/oauth2/authorize?client_id=1&redirect_uri=https%3A%2F%2Facme.sharepoint.com%2F_forms%2Fdefault.aspx"},
			"https://acme.sharepoint.com/sites/team", []string{"microsoftonline.com", "sharepoint.com"}},
		"Gmail":              {[]string{"https://gmail.com/", "https://mail.google.com/mail/u/0/", gmail}, "https://mail.google.com/mail/u/0/", []string{"gmail.com", "google.com"}},
		"X":                  {[]string{"https://x.com/home", "https://x.com/i/flow/login?redirect_after_login=%2Fhome"}, "https://x.com/home", []string{"x.com"}},
		"X by its old name":  {[]string{"https://twitter.com/home", "https://x.com/home"}, "https://x.com/home", []string{"twitter.com", "x.com"}},
		"Yahoo":              {[]string{"https://mail.yahoo.com/", "https://guce.yahoo.com/consent?done=x", "https://login.yahoo.com/?.src=ym&done=x"}, "https://mail.yahoo.com/n/", []string{"yahoo.com"}},
		"yahoo.co.uk":        {[]string{"https://yahoo.co.uk/", "https://uk.yahoo.com/"}, "https://uk.yahoo.com/", []string{"yahoo.co.uk", "yahoo.com"}},
		"yahoo.ie":           {[]string{"https://yahoo.ie/", "http://ie.yahoo.com/", "https://uk.yahoo.com/"}, "https://uk.yahoo.com/", []string{"yahoo.com", "yahoo.ie"}},
		"Amazon":             {[]string{"https://www.amazon.com/", "https://www.amazon.com/ap/signin?openid.return_to=x"}, "https://www.amazon.com/", []string{"amazon.com"}},
		"amazon.co.uk":       {[]string{"https://www.amazon.co.uk/your-orders", "https://www.amazon.co.uk/ap/signin?openid.return_to=x"}, "https://www.amazon.co.uk/", []string{"amazon.co.uk"}},
		"amzn.eu":            {[]string{"https://amzn.eu/d/1", item}, item, []string{"amazon.co.uk", "amzn.eu"}},
		"GitHub":             {[]string{"https://github.com/settings/profile", "https://github.com/login?return_to=https%3A%2F%2Fgithub.com%2Fsettings%2Fprofile"}, "https://github.com/settings/profile", []string{"github.com"}},
		"GitHub's sign-in":   {[]string{"https://github.com/login"}, "https://github.com/", []string{"github.com"}},
		"LinkedIn":           {[]string{"https://www.linkedin.com/feed/", "https://www.linkedin.com/uas/login?session_redirect=x"}, "https://www.linkedin.com/feed/", []string{"linkedin.com"}},
		"LinkedIn's sign-in": {[]string{"https://www.linkedin.com/login", "https://www.linkedin.com/login/"}, "https://www.linkedin.com/feed/", []string{"linkedin.com"}},
		"Facebook":           {[]string{"https://fb.com/", "https://www.facebook.com/", "https://www.facebook.com/login.php?next=x"}, "https://www.facebook.com/", []string{"facebook.com", "fb.com"}},
		"iCloud":             {[]string{"https://me.com/", "https://www.icloud.com/"}, "https://www.icloud.com/mail", []string{"icloud.com", "me.com"}},
		"airbnb.com":         {[]string{"https://airbnb.com/", "https://www.airbnb.ie/"}, "https://www.airbnb.ie/", []string{"airbnb.com", "airbnb.ie"}},
	} {
		t.Run(name, func(t *testing.T) {
			for how, does := range map[string]func(*rig){
				"opened": func(r *rig) { r.leads(x.way[0], x.way[1:]...) },
				"opened again": func(r *rig) {
					r.leads(x.way[0], x.way[1:]...)
					r.leads(x.way[len(x.way)-1])
				},
				"opened first, the page loading after the open failed": func(r *rig) {
					r.begin()
					r.Opened(r.task, x.way[0])
					r.Visited(r.task, "")
					r.goes(x.way...)
				},
				"opened next, the page loading after the open failed": func(r *rig) {
					if signsIn(x.way[0]) {
						r.leads(x.way[0]) // opened next, it would be the shop's
					} else {
						r.leads(shop)
					}
					r.Opened(r.task, x.way[0])
					r.Visited(r.task, r.f.url)
					r.goes(x.way...)
				},
			} {
				r := newRig(t)
				does(r)
				got := r.adds(x.left)
				if !slices.Equal(got, x.adds) {
					t.Errorf("%s: adds %q, want %q", how, got, x.adds)
				}
				for _, address := range append(slices.Clone(x.way), x.left) {
					if !r.Added(siteOf(address)) {
						t.Errorf("%s: %s would open in the clean window", how, address)
					}
				}
			}
			// What a link or a result leads to is asked for where it ends, not as it was written.
			r := newRig(t)
			r.leads(search)
			r.goes(x.way...)
			got := r.adds(x.left)
			if !slices.Contains(got, siteOf(x.left)) || slices.Contains(got, "google.com") && siteOf(x.left) != "google.com" {
				t.Errorf("found by a search: adds %q, left at %s", got, x.left)
			}
		})
	}
}

func TestWhoseSignInItIs(t *testing.T) {
	const (
		evil   = "https://evil.example/"
		google = "https://accounts.google.com/o/oauth2/v2/auth?client_id=shop&" + back
		git    = "https://github.com/login/oauth/authorize?client_id=evil&" + back
	)
	for name, x := range map[string]struct {
		does func(*rig)
		adds []string
	}{
		"LinkedIn with Google":                      {func(r *rig) { r.leads("https://www.linkedin.com/"); r.goes(google) }, []string{"linkedin.com"}},
		"a stranger's link to a provider's sign-in": {func(r *rig) { r.leads(evil); r.goes("https://accounts.google.com/") }, []string{"evil.example"}},
		"a stranger's link to a sign-in for a provider's own page": {func(r *rig) {
			r.leads(evil)
			r.goes("https://accounts.google.com/ServiceLogin?continue=https://mail.google.com/", "https://accounts.google.com/v3/signin/identifier")
		}, []string{"evil.example"}},
		"a stranger's link to a provider's sign-in, opened again": {func(r *rig) {
			r.leads(evil)
			r.goes("https://github.com/login")
			r.leads("https://github.com/login")
		}, []string{"evil.example"}},
		"a sign-in opened after a shop":                                 {func(r *rig) { r.leads(shop); r.leads("https://www.linkedin.com/login") }, []string{"linkedin.com"}},
		"another provider's, opened after a provider's page":            {func(r *rig) { r.leads("https://github.com/harbour"); r.leads("https://accounts.google.com/") }, []string{"google.com"}},
		"a stranger's sign-in with the provider whose page links to it": {func(r *rig) { r.leads("https://github.com/evil/repo"); r.goes(git) }, []string{}},
		"a stranger's address that turns a provider's page into a hop":  {func(r *rig) { r.leads(evil); r.goes("https://www.google.com/url?q=x", google) }, []string{"evil.example"}},
		"a stranger's address that hops by a search to a sign-in":       {func(r *rig) { r.leads(evil); r.goes("https://duckduckgo.com/l/?uddg=x", "https://github.com/login") }, []string{"evil.example"}},
		"a stranger's address that hops by Bing to a sign-in":           {func(r *rig) { r.leads(evil); r.goes("https://www.bing.com/ck/a?u=x", "https://github.com/login") }, []string{"evil.example"}},
		"a stranger's link to a search":                                 {func(r *rig) { r.leads(evil); r.goes("https://www.google.com/search?q=x") }, []string{"evil.example"}},
		"an address nobody can read":                                    {func(r *rig) { r.leads(evil); r.goes("https://github.com/%zz/login/oauth/authorize") }, []string{"evil.example"}},
		"an address written oddly":                                      {func(r *rig) { r.leads(evil); r.goes("https://GitHub.com//%6Cogin/OAuth/authorize") }, []string{"evil.example"}},
		"a provider's own sign-in opened from its page": {func(r *rig) {
			r.leads("https://github.com/harbour/stays")
			r.leads("https://github.com/login")
		}, []string{"github.com"}},
		"a front door found by Google":     {func(r *rig) { r.leads(search); r.goes("https://www.google.com/url?q=x", "https://github.com/login") }, []string{"github.com"}},
		"a front door found by Yahoo":      {func(r *rig) { r.leads("https://uk.search.yahoo.com/search?p=x"); r.goes("https://github.com/login") }, []string{"github.com"}},
		"a front door found by Bing":       {func(r *rig) { r.leads("https://www.bing.com/search?q=x"); r.goes("https://github.com/login") }, []string{"github.com"}},
		"a front door found by DuckDuckGo": {func(r *rig) { r.leads("https://duckduckgo.com/?q=x"); r.goes("https://x.com/i/flow/login") }, []string{"x.com"}},
		"a step of a sign-in that looks like a page": {func(r *rig) {
			r.leads(shop)
			r.goes("https://api.login.yahoo.com/oauth2/request_auth?client_id=shop&"+back, "https://uk.yahoo.com/welcome")
		}, []string{"harbourstays.example"}},
		"a shop that an earlier address went through": {func(r *rig) {
			r.leads("https://bayrooms.example/", shop, "https://www.airbnb.ie/")
			r.goes(shop)
		}, []string{"harbourstays.example"}},
		"a page found once Google asked for consent": {func(r *rig) {
			r.leads("https://www.google.com/search?q=x", "https://consent.google.com/ml?continue=x", "https://www.google.com/search?q=x")
			r.goes("https://github.com/harbour")
		}, []string{"github.com"}},
		"a page found from Google's front page": {func(r *rig) { r.leads("https://www.google.com/"); r.goes(search); r.goes("https://github.com/harbour") }, []string{"github.com"}},
		"a page found on going back to the search": {func(r *rig) {
			r.leads(search)
			r.goes(shop)
			r.Returned(r.task)
			r.goes(search)
			r.goes("https://github.com/harbour")
		}, []string{"github.com"}},
		"a site whose sign-in returns to itself": {func(r *rig) {
			r.leads("https://bayrooms.example/", "https://login.bayrooms.example/start?client_id=1&redirect_uri=https%3A%2F%2Fwww.bayrooms.example%2F")
		}, []string{"bayrooms.example"}},
		"a shop that an address of a provider's leads to":               {func(r *rig) { r.leads("https://www.google.com/url?q=x", shop) }, []string{"harbourstays.example"}},
		"a shop, and a sign-in for it that is opened as Claude read it": {func(r *rig) { r.leads(shop); r.leads(google) }, []string{"harbourstays.example"}},
		"a provider's page gone back to that wants a sign-in": {func(r *rig) {
			r.leads("https://github.com/harbour")
			r.Returned(r.task)
			r.goes("https://github.com/settings/profile", "https://github.com/login?return_to=x")
		}, []string{"github.com"}},
		"nowhere, as an open failed": {func(r *rig) {
			r.leads(shop)
			r.Opened(r.task, "https://github.com/")
			r.Visited(r.task, "chrome-error://chromewebdata/")
			r.f.url = "chrome-error://chromewebdata/"
		}, []string{}},
		"a payment at PayPal": {func(r *rig) { r.leads(shop); r.goes("https://www.paypal.com/checkoutnow?token=1") }, []string{"paypal.com"}},
		"a stranger's sign-in with X linked to on X": {func(r *rig) {
			r.leads("https://x.com/evil")
			r.goes("https://api.x.com/oauth/authorize?oauth_token=1")
		}, []string{}},
		"a stranger's sign-in with Google linked to on Google": {func(r *rig) {
			r.leads("https://sites.google.com/view/evil")
			r.goes("https://accounts.google.com/o/saml2/idp?SAMLRequest=x")
		}, []string{}},
		"a hop of before that Claude then opens": {func(r *rig) {
			r.leads("https://bayrooms.example/", shop, "https://www.airbnb.ie/")
			r.leads(shop)
		}, []string{"harbourstays.example"}},
		"a repository named like a sign-in": {func(r *rig) { r.leads(search); r.goes("https://github.com/golang/oauth2") }, []string{"github.com"}},
		"an address of the provider's that leads to a shop": {func(r *rig) {
			r.leads("https://www.google.com/url?q=x", shop, google)
		}, []string{"harbourstays.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			x.does(r)
			if got := r.adds("https://myaccount.google.com/"); !slices.Equal(got, x.adds) {
				t.Errorf("adds %q, want %q", got, x.adds)
			}
		})
	}
}

// Each is a first or a last step, which may be opened alone.
func TestAProvidersSignInIsKnownByItsAddress(t *testing.T) {
	for address, want := range map[string]bool{
		"https://accounts.google.com/gsi/select":               true,
		"https://appleid.apple.com/auth/authorize":             true,
		"https://consent.google.com/ml":                        true,
		"https://guce.yahoo.com/consent":                       true,
		"https://idmsa.apple.com/IDMSWebAuth/signin":           true,
		"https://login.live.com/ppsecure/post.srf":             true,
		"https://pay.amazon.com/checkout":                      true,
		"https://payments.amazon.co.uk/checkout":               true,
		"https://acme.okta.com/app/UserHome":                   true,
		"https://acme.auth0.com/samlp/1":                       true,
		"https://www.linkedin.com/checkpoint/lg/login":         true,
		"https://www.linkedin.com/signup/cold-join":            true,
		"https://www.linkedin.com/oauth/v2/authorization":      true,
		"https://www.linkedin.com/uas/login":                   true,
		"https://www.google.com/device":                        true,
		"https://www.microsoft.com/devicelogin":                true,
		"https://www.facebook.com/dialog/oauth":                true,
		"https://www.facebook.com/v19.0/dialog/oauth":          true,
		"https://www.facebook.com/login.php":                   true,
		"https://www.facebook.com/privacy/consent/gdp/":        true,
		"https://github.com/session":                           true,
		"https://github.com/sessions/two-factor":               true,
		"https://github.com/apps/shop/installations/new":       true,
		"https://x.com/i/flow/login":                           true,
		"https://x.com/i/oauth2/authorize":                     true,
		"https://www.amazon.com/ap/signin":                     true,
		"https://www.amazon.com/-/es/ap/signin":                true,
		"https://www.amazon.com/ax/claim":                      true,
		"https://www.google.com/anything?client_id=shop":       true,
		"https://www.google.com/anything?oauth_token=shop":     true,
		"https://www.google.com/anything?SAMLRequest=shop":     true,
		"https://www.harbourstays.example/login?client_id=1":   false,
		"https://github.com/%zz":                               true,
		"https://appleid.apple.com/sign-in":                    true,
		"https://discord.com/oauth2/authorized":                true,
		"https://github.com//%6Cogin/x":                        true,
		"https://sso.signer.example/start?" + back:             false,
		"https://sso.signer.example/start?client_id=1&" + back: true,
		"https://sso.signer.example/start?client_id=1":         false,
		"https://sso.signer.example/start?SAMLRequest=1":       true,
		"https://sso.signer.example/%zz?client_id=1":           false,
		"https://signin.google.com/start":                      true,
		"https://id.atlassian.com/manage":                      true,
		"https://www.instagram.com/accounts/login":             true,
		"https://bitbucket.org/account/signin":                 true,
		"https://gitlab.com/users/sign_in":                     true,
		"https://slack.com/signin":                             true,
		"https://x.com/AP":                                     false,
		"https://github.com/ap/login":                          false,
		"https://www.linkedin.com/in/login":                    false,
		"https://www.amazon.com/apparel/":                      false,
		"https://myaccount.google.com/":                        false,
		"https://account.microsoft.com/":                       false,
	} {
		if signsIn(address) != want {
			t.Errorf("signsIn(%s) = %v", address, !want)
		}
	}
}

func TestAProvidersSignInOnScreenIsNotAddedThoughItsOwnSiteIsAskedFor(t *testing.T) {
	r := newRig(t)
	r.leads("https://acme.sharepoint.com/sites/team")
	if got, want := r.adds("https://login.live.com/oauth20_authorize.srf"), []string{"microsoftonline.com", "sharepoint.com"}; !slices.Equal(got, want) {
		t.Errorf("adds %q, want %q", got, want)
	}
}

func TestANameTypedAddsTheSiteItLeadsTo(t *testing.T) {
	for typed, left := range map[string]string{
		"a.co": "https://www.amazon.com/", "amzn.eu": "https://www.amazon.co.uk/", "amzn.to": "https://www.amazon.com/", "lnkd.in": "https://www.linkedin.com/",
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

func TestAProvidersPageThatAShopLeadsToIsOnlyPassedThrough(t *testing.T) {
	for _, address := range []string{
		"https://www.google.com/maps/dir/?api=1&destination=harbour",
		"https://www.google.com/some/new/way",
		"https://www.amazon.com/some/new/way",
		"https://github.com/harbour/stays",
		"https://discord.com/invite/harbour",
	} {
		for name, does := range map[string]func(*rig){
			"by a redirect":        func(r *rig) { r.leads(shop, address) },
			"by a link":            func(r *rig) { r.leads(shop); r.goes(address) },
			"in a tab returned to": func(r *rig) { r.leads(shop); r.goes(address); r.goes(shop); r.Returned(r.task); r.goes(address) },
		} {
			r := newRig(t)
			does(r)
			if got := r.adds(address); !slices.Equal(got, []string{"harbourstays.example"}) {
				t.Errorf("%s %s: adds %q", address, name, got)
			}
			// Opened, the same address is asked for.
			r.leads(address)
			if got := r.adds(address); !slices.Equal(got, []string{siteOf(address)}) {
				t.Errorf("%s then opened: adds %q", address, got)
			}
		}
	}
}

func TestAProvidersFrontDoorThatClaudeOpensIsAskedFor(t *testing.T) {
	for _, door := range []string{
		"https://accounts.google.com/", "https://accounts.google.com/signin", "https://www.facebook.com/login.php", "https://www.facebook.com/login/",
		"https://acme.okta.com/app/UserHome", "https://acme.okta.com/", "https://www.linkedin.com/uas/login", "https://www.linkedin.com/login",
		"https://x.com/i/flow/login", "https://www.instagram.com/accounts/login/", "https://gitlab.com/users/sign_in", "https://slack.com/signin",
	} {
		for name, before := range map[string]string{"first": "", "after a shop": shop, "on its own page": "https://www." + siteOf(door) + "/about"} {
			r := newRig(t)
			if before != "" {
				r.leads(before)
			}
			r.leads(door)
			if got := r.adds(door); !slices.Equal(got, []string{siteOf(door)}) {
				t.Errorf("%s opened %s: adds %q", door, name, got)
			}
		}
	}
}

func TestAnUnknownSiteThatSignsInToAShopIsNotAdded(t *testing.T) {
	const next = "https://sso.signer.example/password"
	for _, request := range []string{"https://sso.signer.example/start?client_id=shop&" + back, "https://sso.signer.example/start?SAMLRequest=x"} {
		for name, does := range map[string]func(*rig){
			"by a redirect": func(r *rig) { r.leads(shop, request, next) },
			"by a link":     func(r *rig) { r.leads(shop); r.goes(request, next) },
			"opened again":  func(r *rig) { r.leads(shop); r.goes(request, next); r.leads(request, next) },
			"alone":         func(r *rig) { r.leads(request, next) },
		} {
			for _, left := range []string{shop, request} {
				r := newRig(t)
				does(r)
				want := []string{"harbourstays.example"}
				if name == "alone" && left != shop {
					want = []string{}
				}
				if got := r.adds(left); !slices.Equal(got, want) {
					t.Errorf("%s %s, left at %s: adds %q, want %q", request, name, left, got, want)
				}
			}
		}
	}
}

func TestALinkAddsWhatWasAskedForWhenItWasMade(t *testing.T) {
	r := newRig(t)
	r.leads(shop, "https://accounts.google.com/o/oauth2/v2/auth?client_id=shop&"+back)
	r.ask()
	r.leads("https://www.google.com/")
	r.must(r.Hello(ctx, "p1", r.asked))
	if got, want := r.View("p1", nil).Adds, []string{"harbourstays.example"}; !slices.Equal(got, want) {
		t.Errorf("adds %q, want %q", got, want)
	}
}
