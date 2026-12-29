package wheel

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"browser-mcp/internal/wire"
)

// popping is a hand whose page in front was opened by another, in a window of its own or not.
type popping struct {
	*fake
	window bool
}

func (h popping) State(ctx context.Context) (wire.State, error) {
	s, err := h.fake.State(ctx)
	if s.Page != nil {
		s.Page.Popup, s.Page.Window = true, h.window
	}
	return s, err
}

func TestATabOpenedByAPageIsAddedAndAPopUpWindowIsNot(t *testing.T) {
	const google = "https://accounts.google.com/o/auth"
	for name, x := range map[string]struct {
		screen string
		window bool
		adds   []string
	}{
		"a tab":                  {"https://bayrooms.example/in", false, []string{"harbourstays.example", "bayrooms.example"}},
		"a window":               {"https://bayrooms.example/in", true, []string{"harbourstays.example"}},
		"a provider in a tab":    {google, false, []string{"harbourstays.example"}},
		"a provider in a window": {google, true, []string{"harbourstays.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.hand = popping{r.f, x.window}
			r.take("harbourstays.example")
			r.f.screen = x.screen
			if got := r.View("p1", &wire.Page{URL: x.screen, Popup: true, Window: x.window}).Adds; !slices.Equal(got, x.adds) {
				t.Errorf("Adds = %q, want %q", got, x.adds)
			}
			r.must(r.Give(ctx, "p1"))
			if !slices.Equal(r.sites, x.adds) {
				t.Errorf("sites added = %q, want %q", r.sites, x.adds)
			}
		})
	}
}

// The addresses are where each site really led, signed out. The last one passed is where Claude asks for the person.
func TestWhatClaudeAskedForOpensSignedInAfterwards(t *testing.T) {
	microsoft := []string{"live.com", "microsoft.com", "microsoftonline.com"}
	for name, x := range map[string]struct {
		opened string
		passed []string
		left   string // where the person gives back
		adds   []string
	}{
		"Outlook, led to an advertisement": {"https://outlook.live.com/", []string{"https://www.microsoft.com/en-gb/microsoft-365/outlook"},
			"https://outlook.live.com/mail/0/", microsoft},
		"Outlook, led to its sign-in": {"https://outlook.live.com/", []string{"https://login.microsoftonline.com/common/oauth2/v2.0/authorize?x=1"},
			"https://outlook.live.com/mail/0/", microsoft},
		"Outlook by its short name": {"https://outlook.com/", []string{"https://outlook.live.com/mail/"},
			"https://outlook.live.com/mail/0/", append([]string{"outlook.com"}, microsoft...)},
		"Outlook by its old name": {"https://hotmail.com/", []string{"https://outlook.live.com/owa/", "https://www.microsoft.com/en-gb/"},
			"https://outlook.live.com/mail/0/", append([]string{"hotmail.com"}, microsoft...)},
		"Outlook at work": {"https://outlook.office365.com/", []string{"https://outlook.cloud.microsoft/mail/"},
			"https://outlook.cloud.microsoft/mail/", append([]string{"cloud.microsoft", "office365.com"}, microsoft...)},
		"Office": {"https://office.com/", []string{"https://www.office.com/", "https://m365.cloud.microsoft/"},
			"https://m365.cloud.microsoft/chat", append([]string{"cloud.microsoft", "office.com"}, microsoft...)},
		"a Microsoft account": {"https://account.microsoft.com/", []string{"https://login.microsoftonline.com/consumers?x=1",
			"https://login.live.com/oauth20_authorize.srf?x=1", "https://account.microsoft.com/account"}, "https://account.microsoft.com/", microsoft},
		"Gmail": {"https://gmail.com/", []string{"https://mail.google.com/mail/u/0/", "https://accounts.google.com/ServiceLogin?x=1"},
			"https://mail.google.com/mail/u/0/", []string{"gmail.com", "google.com"}},
		"X by its old name": {"https://twitter.com/home", []string{"https://x.com/home"}, "https://x.com/home", []string{"twitter.com", "x.com"}},
		"Yahoo's mail by its old name": {"https://ymail.com/", []string{"https://mail.yahoo.com/", "https://login.yahoo.com/?x=1"},
			"https://mail.yahoo.com/", []string{"yahoo.com", "ymail.com"}},
		"Facebook by its short name": {"https://fb.com/", []string{"https://www.facebook.com/"}, "https://www.facebook.com/", []string{"facebook.com", "fb.com"}},
		"Amazon of a country":        {"https://amazon.co.uk/your-orders", []string{"https://www.amazon.co.uk/ap/signin?x=1"}, "https://www.amazon.co.uk/", []string{"amazon.co.uk"}},
		"iCloud, which never leaves": {"https://me.com/", []string{"https://www.icloud.com/"}, "https://www.icloud.com/mail", []string{"icloud.com", "me.com"}},
		"a site with one for each country": {"https://airbnb.com/", []string{"https://www.airbnb.ie/"},
			"https://www.airbnb.ie/", []string{"airbnb.com", "airbnb.ie"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			lands := r.leads(x.opened, x.passed...)
			r.ask()
			r.must(r.Hello(ctx, "p1", r.asked))
			got := r.View("p1", &wire.Page{URL: x.left}).Adds
			r.restart()
			r.must(r.Hello(ctx, "p1", ""))
			r.f.screen = x.left
			r.must(r.Give(ctx, "p1"))
			if !slices.Equal(got, r.sites) {
				t.Errorf("the page said %q, and %q were added", got, r.sites)
			}
			slices.Sort(got)
			slices.Sort(x.adds)
			if !slices.Equal(got, x.adds) {
				t.Errorf("Adds = %q, want %q", got, x.adds)
			}
			for _, address := range append(x.passed, x.opened, lands, x.left) {
				if !r.Added(siteOf(address)) {
					t.Errorf("%s would open in the clean window", address)
				}
			}
		})
	}
}

// leads has Claude open an address that leads through the others to the last, which it gives.
func (r *rig) leads(address string, on ...string) string {
	if r.task == "" {
		r.begin()
	}
	r.Opened(r.task, address)
	r.Passed(address)
	for _, address = range on {
		r.Passed(address)
	}
	r.Visited(r.task, address)
	r.f.url = address
	return address
}

func TestAProviderOnlyPassedThroughIsNotAdded(t *testing.T) {
	const (
		shop    = "https://harbourstays.example/"
		google  = "https://accounts.google.com/o/oauth2/auth?client_id=shop"
		msLogin = "https://login.microsoftonline.com/common/oauth2/v2.0/authorize?client_id=shop"
		live    = "https://login.live.com/oauth20_authorize.srf?client_id=shop"
	)
	harbour := []string{"harbourstays.example"}
	for name, x := range map[string]struct {
		does func(r *rig)
		adds []string
	}{
		"a shop with Google":             {func(r *rig) { r.leads(shop, google) }, harbour},
		"a shop with Microsoft":          {func(r *rig) { r.leads(shop, msLogin, live, "https://login.microsoft.com/common") }, harbour},
		"a shop with a country's Amazon": {func(r *rig) { r.leads(shop, "https://www.amazon.co.uk/ap/oa?client_id=shop") }, harbour},
		"a shop that goes by the mail's name": {func(r *rig) { r.leads(shop, "https://gmail.com/", google) },
			[]string{"harbourstays.example", "gmail.com"}},
		"a link of the provider's to a shop": {func(r *rig) { r.leads("https://google.com/url?q=shop", shop, google) }, harbour},
		"a shop found by a search": {func(r *rig) {
			r.leads("https://www.google.com/search?q=stays")
			r.Passed(shop)
			r.Visited(r.task, google)
			r.f.url = google
		}, harbour},
		"another provider found by a search, which signs in with the first": {func(r *rig) {
			r.leads("https://www.google.com/search?q=git")
			r.Passed("https://github.com/login")
			r.Visited(r.task, google)
			r.f.url = google
		}, []string{}},
		"a sign-in of a shop's that Claude opens again": {func(r *rig) {
			r.leads(shop, google)
			r.leads(google, "https://accounts.google.com/v3/signin/identifier?client_id=shop")
		}, []string{}},
		"a shop left for another by a link": {func(r *rig) {
			r.leads("https://bayrooms.example/")
			r.Passed(shop)
			r.Visited(r.task, msLogin)
			r.f.url = msLogin
		}, harbour},
	} {
		for _, byLink := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, by link %v", name, byLink), func(t *testing.T) {
				r := newRig(t)
				x.does(r)
				if byLink {
					r.ask()
					r.must(r.Hello(ctx, "p1", r.asked))
				} else {
					r.take("")
				}
				for _, left := range []string{r.f.url, google, msLogin, live, "https://www.microsoft.com/", "https://www.amazon.co.uk/ap/oa"} {
					if got := r.View("p1", &wire.Page{URL: left}).Adds; !slices.Equal(got, x.adds) {
						t.Errorf("Adds = %q at %s, want %q", got, left, x.adds)
					}
				}
			})
		}
	}
}

func TestAnAddressTypedInControlIsOpenedAndAdded(t *testing.T) {
	r := newRig(t)
	r.take("harbourstays.example")
	r.f.took()
	r.must(r.Take(ctx, "p1", "accounts.google.com"))
	if got := r.f.took(); !slices.Equal(got, []string{"up", "open https://accounts.google.com"}) {
		t.Errorf("steps = %q", got)
	}
	want := []string{"google.com"}
	if got := r.View("p1", nil).Adds; !slices.Equal(got, want) {
		t.Errorf("Adds = %q, want %q", got, want)
	}
	r.restart()
	if got := r.View("", nil).Adds; !slices.Equal(got, want) {
		t.Errorf("Adds after a restart = %q, want %q", got, want)
	}

	// From a page without control it only moves control, as before.
	r.f.took()
	r.must(r.Hello(ctx, "p1", ""))
	r.must(r.Take(ctx, "p2", "bayrooms.example"))
	if got := r.f.took(); len(got) > 0 || !r.Mine("p2") {
		t.Errorf("steps = %q, Mine = %v", got, r.Mine("p2"))
	}
	if err := r.Take(ctx, "p2", "file:///etc/passwd"); err == nil || !r.View("p2", nil).Failed {
		t.Errorf("an address that is none: %v", err)
	}
	r.is(p)

	r.must(r.Take(ctx, "p2", "gmail.com"))
	want = []string{"gmail.com", "google.com"}
	if got := r.View("p2", &wire.Page{URL: "https://mail.google.com/"}).Adds; !slices.Equal(got, want) {
		t.Errorf("Adds of a provider's other name = %q, want %q", got, want)
	}
}

func TestChromeIsNotRenewedUnderAnybodyAfterARestart(t *testing.T) {
	for name, x := range map[string]struct {
		before  func(*rig)
		renewed bool
	}{
		"nobody was there":   {func(*rig) {}, true},
		"Claude was at work": {func(r *rig) { r.begin(); r.must(r.use()) }, false},
		"Claude had ended":   {func(r *rig) { r.begin(); r.must(r.use()); r.must(r.Finish(ctx, r.task)) }, true},
		"the person had it":  {func(r *rig) { r.take("") }, false},
		"the person gave it back": {func(r *rig) {
			r.take("")
			r.Touch()
			r.must(r.Give(ctx, "p1"))
			r.begin()
			r.must(r.Finish(ctx, r.task))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			x.before(r)
			r.k.pass(5 * time.Minute)
			r.restart()
			r.f.took()
			r.must(r.Renew(ctx))
			if got := slices.Contains(r.f.took(), "restart"); got != x.renewed {
				t.Errorf("Chrome restarted: %v", got)
			}
			if x.renewed {
				return
			}
			r.k.pass(time.Hour)
			r.f.on["restart"] = func() {
				if r.act.TryLock() {
					r.act.Unlock()
					t.Error("somebody could take the browser as Chrome restarts")
				}
			}
			r.must(r.Renew(ctx))
			if got := r.f.took(); !slices.Contains(got, "restart") {
				t.Errorf("Chrome is never restarted: %q", got)
			}
		})
	}
}

// use is one call of Claude's.
func (r *rig) use() error {
	_, done, err := r.Use(ctx, r.task)
	if err != nil {
		return err
	}
	return done()
}

func TestOnlyTheSitesThePageShowedAreAdded(t *testing.T) {
	r := newRig(t)
	r.take("harbourstays.example")
	r.f.screen = "https://bayrooms.example/"
	r.must(r.GiveShown(ctx, "p1", []string{"harbourstays.example", "shown-before.example"}))
	if want := []string{"harbourstays.example"}; !slices.Equal(r.sites, want) {
		t.Errorf("sites added = %q, want %q", r.sites, want)
	}
}

func TestDuringAHandBackThePageIsStillSaidToBeInControl(t *testing.T) {
	r := newRig(t)
	r.take("")
	r.f.on["letIn"] = func() {
		if !r.View("p1", nil).Mine || r.View("p2", nil).Mine {
			t.Error("View does not name the page in control")
		}
		if r.Mine("p1") {
			t.Error("its touches still count")
		}
	}
	r.must(r.Give(ctx, "p1"))
	if r.View("p1", nil).Mine {
		t.Error("the page is still said to be in control")
	}
}

func TestAFailureIsForgottenByTheNextPageAndTheNextTake(t *testing.T) {
	for name, next := range map[string]func(*rig){
		"a page connects":    func(r *rig) { r.must(r.Hello(ctx, "p2", "")) },
		"another page takes": func(r *rig) { r.must(r.Take(ctx, "p2", "")) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.take("")
			r.f.fails["letIn"] = errNot
			if err := r.Give(ctx, "p1"); err == nil {
				t.Fatal("no error")
			}
			changed := r.Changed()
			next(r)
			if r.View("p1", nil).Failed {
				t.Error("still said to have failed")
			}
			select {
			case <-changed:
			default:
				t.Error("no page is told")
			}
		})
	}
}

// deadlined notes how long each change of Claude's way in is given.
type deadlined struct {
	*fake
	given *[]time.Duration
}

func (h deadlined) Claude(ctx context.Context, in bool) error {
	if d, ok := ctx.Deadline(); ok {
		*h.given = append(*h.given, time.Until(d))
	}
	return h.fake.Claude(ctx, in)
}

// hand can take about 21 s over it, and the recovery must not give up first.
func TestUndoingAFailedChangeHasTimeToFinish(t *testing.T) {
	for name, fail := range map[string]struct {
		step string
		do   func(*rig) error
	}{
		"the cut after a failed hand-back": {"attach", func(r *rig) error { r.take(""); return r.Give(ctx, "p1") }},
		"Claude let back after a lock":     {"cut", func(r *rig) error { return r.Lock(ctx) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			var given []time.Duration
			r.hand = deadlined{r.f, &given}
			r.f.fails[fail.step] = errNot
			if err := fail.do(r); err == nil {
				t.Fatal("no error")
			}
			if last := given[len(given)-1]; last < 22*time.Second {
				t.Errorf("the undoing was given %v", last)
			}
		})
	}
}
