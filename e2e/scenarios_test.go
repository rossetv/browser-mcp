//go:build e2e

package e2e

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"browser-mcp/cmd/dev/samplesite"
)

const (
	signInPage = harbour + "/signin"
	account    = "Signed in as " + samplesite.Email
)

// typePassword signs in with the password, on the sign-in page.
func typePassword(t *testing.T, p *phone) {
	t.Helper()
	p.typeIn(samplesite.Host, "email", "email", samplesite.Email)
	p.enter()
	onPage(t, samplesite.Host, "/signin", "emailcode")
	p.typeIn(samplesite.Host, "password", "password", samplesite.Password)
	p.enter()
}

// signedIn is a task whose person has just signed in through the link, and the site added.
func signedIn(t *testing.T) (c *claude, task, page string) {
	t.Helper()
	c = fresh(t)
	task, _ = c.open(t, signInPage)
	p := openPhone(t, c.ask(t, task))
	p.inControl()
	typePassword(t, p)
	onPage(t, samplesite.Host, "/", "ferry")
	p.give()
	p.close()
	page = c.call(t, "wait_for_person", args{"task": task})
	wants(t, page, "Window: signed-in", account)
	return c, task, page
}

func TestASignInThroughTheLinkLetsClaudeGoOnSignedIn(t *testing.T) {
	c := fresh(t)
	task, page := c.open(t, harbour+"/")
	wants(t, page, "Window: clean", "94 a night")
	lacks(t, page, account)
	c.call(t, "open_page", args{"url": signInPage, "task": task})

	p := openPhone(t, c.ask(t, task))
	p.inControl()
	p.address(samplesite.Host)
	typePassword(t, p)
	onPage(t, samplesite.Host, "/", "ferry")
	p.give()

	wants(t, c.call(t, "wait_for_person", args{"task": task}), "Window: signed-in", account, "84 a night")
	c.finish(t, task)
}

func TestASiteSeesHowLongThePersonPressed(t *testing.T) {
	c := fresh(t)
	task, _ := c.open(t, signInPage)
	p := openPhone(t, c.ask(t, task))
	p.inControl()
	p.hold = 200 * time.Millisecond

	p.tap(samplesite.Host, "email")
	p.see("the keyboard", "d.activeElement.type === 'email'")
	began := time.Now()
	p.key("ArrowLeft", 37)
	// A key whose end is never told comes up by itself, but only after 500 ms.
	longest := float64(time.Since(began).Milliseconds()) + 150

	for _, code := range []string{"", "ArrowLeft"} {
		var got float64
		until(t, "the press of "+code, func() bool {
			i := slices.IndexFunc(sampled(t, samplesite.Host).Layout.Presses, func(p samplesite.Press) bool { return p.Code == code })
			if i >= 0 {
				got = sampled(t, samplesite.Host).Layout.Presses[i].MS
			}
			return i >= 0
		})
		if got < 190 {
			t.Errorf("the press of %q lasted %v ms, want the 200 of the person's", code, got)
		}
		if code != "" && got > longest {
			t.Errorf("the press of %q lasted %v ms, want at most %v", code, got, longest)
		}
	}
}

func TestTheNextTaskNeedsNoLink(t *testing.T) {
	c, task, _ := signedIn(t)
	c.finish(t, task)
	_, page := c.open(t, harbour+"/bookings")
	wants(t, page, "Window: signed-in", account)
}

func TestTheProvidersPopUpShowsItsOwnAddressAndIsNotAdded(t *testing.T) {
	c := fresh(t)
	task, _ := c.open(t, signInPage)
	p := openPhone(t, c.ask(t, task))
	p.inControl()
	p.address(samplesite.Host)

	p.tap(samplesite.Host, "lighthouse")
	p.address("lighthouse.example")
	onPage(t, samplesite.ProviderHost, "/authorize", "password")
	p.typeIn(samplesite.ProviderHost, "email", "email", samplesite.Email)
	p.tab()
	p.types("password", samplesite.Password)
	p.enter()
	p.address(samplesite.Host)
	until(t, "the session the provider gave", func() bool { return len(sampled(t, "").SignedIn) == 1 })
	onPage(t, samplesite.Host, "/", "ferry")
	p.give()

	wants(t, c.call(t, "wait_for_person", args{"task": task}), "Window: signed-in", account)
	wants(t, c.call(t, "open_page", args{"url": "https://" + samplesite.ProviderHost + "/authorize", "task": task}), "Window: clean")
}

func TestAnEmailedCodeIsPastedIntoItsField(t *testing.T) {
	c := fresh(t)
	task, _ := c.open(t, signInPage)
	p := openPhone(t, c.ask(t, task))
	p.inControl()
	p.typeIn(samplesite.Host, "email", "email", samplesite.Email)
	p.enter()
	onPage(t, samplesite.Host, "/signin", "emailcode")
	p.tap(samplesite.Host, "emailcode")
	onPage(t, samplesite.Host, "/signin/code", "code")
	var code string
	until(t, "a code", func() bool { code = sampled(t, "").Code; return code != "" })
	p.check(p.run("function(s) { return this.defaultView.navigator.clipboard.writeText(s) }", nil, code))
	p.tap(samplesite.Host, "code")
	p.see("the keyboard for the code", "d.activeElement.autocomplete === 'one-time-code'")

	p.click("#paste")
	until(t, "the code in its field", func() bool { return sampled(t, samplesite.Host).Layout.Code == code })
	p.enter()

	until(t, "the site to let them in", func() bool { return len(sampled(t, "").SignedIn) == 1 })
	p.give()
	wants(t, c.call(t, "wait_for_person", args{"task": task}), account)
}

func TestClaudeBooksAndPaysAsAskedWithNoStopOnTheWay(t *testing.T) {
	c, task, _ := signedIn(t)
	call := func(tool string, a args) string {
		a["task"] = task
		return c.call(t, tool, a)
	}
	call("open_page", args{"url": harbour + "/book?stay=quay-house"})
	onPage(t, samplesite.CardHost, "/card", "number")
	page := call("read_page", args{})
	call("fill", args{"fields": []args{
		{"ref": refOf(t, page, "Card number"), "value": "4242 4242 4242 4242"},
		{"ref": refOf(t, page, "Expiry (MM/YY)"), "value": "12/31"},
		{"ref": refOf(t, page, "Security code"), "value": "123"},
	}})
	page = call("read_page", args{})
	page = call("click", args{"ref": refOf(t, page, "Save card")})
	wants(t, page, "Card ending 4242 saved")
	page = call("choose", args{"ref": refOf(t, page, "Arrival"), "option": "10 May"})
	page = call("fill", args{"fields": []args{{"ref": refOf(t, page, "Name on the booking"), "value": "Sam"}}})
	page = call("click", args{"ref": refOf(t, page, "Confirm booking")})

	wants(t, page, "card ending 4242")
	want := []samplesite.Booking{{Stay: "Quay House", Guest: "Sam", Arrival: "10 May", Nights: 1, Card: "4242"}}
	if got := sampled(t, "").Bookings; !slices.Equal(got, want) {
		t.Fatalf("booked %+v", got)
	}
}

func TestASiteNeverAddedOpensCleanAndIsForgottenWithTheTask(t *testing.T) {
	c := fresh(t)
	task, page := c.open(t, ferry)
	wants(t, page, "Window: clean")
	lacks(t, page, "Welcome back")
	wants(t, c.call(t, "open_page", args{"url": ferry, "task": task}), "Welcome back")

	c.finish(t, task)
	_, page = c.open(t, ferry)

	lacks(t, page, "Welcome back")
}

func TestASignedInPageCannotLeadClaudeToASiteNotAdded(t *testing.T) {
	c, task, page := signedIn(t)
	call := func(tool string, a args) string {
		a["task"] = task
		text, _ := c.try(tool, a)
		return text
	}
	blocked := func(how, text string) {
		t.Helper()
		if !strings.Contains(text, "not a site the person added") {
			t.Fatalf("%s: nothing was refused:\n%s", how, text)
		}
		lacks(t, text, "Boats leave the quay")
	}

	blocked("a link", call("click", args{"ref": refOf(t, page, "Ferry times")}))
	blocked("a redirect", call("open_page", args{"url": harbour + "/offers"}))
	call("open_page", args{"url": harbour + "/"})

	// The person visits the other site and comes back, which leaves it behind in the history.
	p := openPhone(t, c.ask(t, task))
	p.inControl()
	p.tap(samplesite.Host, "ferry")
	p.address(samplesite.OtherHost)
	onPage(t, samplesite.OtherHost, "/", "stays")
	p.tap(samplesite.OtherHost, "stays")
	p.address(samplesite.Host)
	p.give()
	wants(t, call("wait_for_person", args{}), account)
	blocked("the back button", call("go_back", args{}))

	page = call("open_page", args{"url": harbour + "/"})
	blocked("a new tab", call("click", args{"ref": refOf(t, page, "Ferry times in a new window")}))
}

func TestARefusedNewWindowLeavesClaudeOnItsPage(t *testing.T) {
	c, task, _ := signedIn(t)
	call := func(tool string, a args) string {
		a["task"] = task
		text, _ := c.try(tool, a)
		return text
	}
	page := call("open_page", args{"url": harbour + "/office"})
	page = call("click", args{"ref": refOf(t, page, "Front page in a new window")})
	wants(t, page, `Address: "`+harbour+`/"`, "Harbour office")

	page = call("click", args{"ref": refOf(t, page, "Ferry times in a new window")})

	wants(t, page, "not a site the person added", `Address: "`+harbour+`/"`)
}

func TestClaudeIsShutOutWhileThePersonTypes(t *testing.T) {
	c := fresh(t)
	task, _ := c.open(t, signInPage)
	p := openPhone(t, c.ask(t, task))
	p.inControl()
	p.typeIn(samplesite.Host, "email", "email", samplesite.Email)
	p.enter()
	onPage(t, samplesite.Host, "/signin", "emailcode")
	p.typeIn(samplesite.Host, "password", "password", samplesite.Password)

	for tool, a := range map[string]args{
		"read_page": {}, "screenshot": {}, "click": {"ref": 1}, "choose": {"ref": 1, "option": "1"},
		"fill": {"fields": []args{{"ref": 1, "value": "x"}}}, "press_key": {"key": "Enter"},
		"scroll": {"direction": "down"}, "go_back": {}, "switch_tab": {"tab": 1}, "close_tab": {"tab": 1}, "answer_dialog": {"accept": true},
		"ask_person": {"site": samplesite.Host}, "finish": {}, "open_page": {"url": harbour + "/"},
	} {
		a["task"] = task
		said := c.refused(t, tool, a)
		wants(t, said, "person has control")
		lacks(t, said, "Harbour", "password", "[a picture]")
	}
	p.enter()
	onPage(t, samplesite.Host, "/", "ferry")
	p.give()
	wants(t, c.call(t, "wait_for_person", args{"task": task}), account)
	c.call(t, "screenshot", args{"task": task})
	if said := heardThePassword(); said != "" {
		t.Fatalf("Claude heard the password:\n%s", said)
	}
}

func TestClosingThePageGivesNothingBack(t *testing.T) {
	c := fresh(t)
	task, _ := c.open(t, signInPage)
	p := openPhone(t, c.ask(t, task))
	p.inControl()

	p.close()
	wants(t, c.refused(t, "read_page", args{"task": task}), "person has control")

	again := openPhone(t, site+"/")
	again.inControl()
	again.give()
	wants(t, c.call(t, "read_page", args{"task": task}), "Sign in to Harbour Stays")
}

// A phone that changes network while the page loads loses some of its files.
func TestThePageComesBackByItselfWhenAFileOfItWasLost(t *testing.T) {
	for _, file := range []string{"/websock.js", "/app.js", "/app.css"} {
		t.Run(file, func(t *testing.T) {
			c := fresh(t)
			task, _ := c.open(t, signInPage)
			link := c.ask(t, task)
			cutOff(t, file)
			t.Cleanup(func() { cutOff(t, "") })
			p := openPhone(t, link)
			p.see("the page to have loaded what it could", "d.readyState === 'complete'")

			cutOff(t, "")

			p.inControl()
			p.see("the page's looks", "getComputedStyle(d.getElementById('stream')).position === 'relative'")
			p.typeIn(samplesite.Host, "email", "email", samplesite.Email)
			p.enter()
			onPage(t, samplesite.Host, "/signin", "emailcode")
		})
	}
}

func TestLockHoldsThroughARestartUntilThePersonUnlocks(t *testing.T) {
	c := fresh(t)
	task, _ := c.open(t, ferry)
	p := openPhone(t, site+"/")
	p.click("#lock")
	p.see("the locked screen", "!d.getElementById('locked').hidden")
	wants(t, c.refused(t, "read_page", args{"task": task}), "locked")

	c = restartGate(t)
	wants(t, c.refused(t, "open_page", args{"url": ferry}), "locked")
	p.goTo(site + "/")
	p.see("the locked screen", "!d.getElementById('locked').hidden")

	p.click("#unlock")
	p.see("the lock to go", "d.getElementById('locked').hidden")
	_, page := c.open(t, ferry)
	wants(t, page, "Boats leave the quay")
}

func TestAStrangerWithTheLinkSeesNothing(t *testing.T) {
	c := fresh(t)
	task, _ := c.open(t, signInPage)
	link := c.ask(t, task)

	bc, err := phoneConn.Browser().CreateBrowserContext(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = phoneConn.Browser().DisposeBrowserContext(context.Background(), bc) })
	stranger := openPhoneIn(t, bc, site+"/nothing-here")
	stranger.check(stranger.run("function() { this.cookie = 'dev-as=mallory@example.com' }", nil))
	stranger.goTo(link)
	stranger.see("the refusal", "d.body.textContent.trim() === 'refused'")

	for _, path := range []string{strings.TrimPrefix(link, site), "/ws", "/rfb"} {
		req, _ := http.NewRequestWithContext(ctx(t), http.MethodGet, site+path, nil)
		req.Header.Set("Origin", site)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString(make([]byte, 16)))
		req.AddCookie(&http.Cookie{Name: "dev-as", Value: "mallory@example.com"})
		res, err := web.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusForbidden || strings.TrimSpace(string(body)) != "refused" {
			t.Errorf("%s answered a stranger %d: %s", path, res.StatusCode, body)
		}
	}
	if s, err := connect("mallory@example.com"); err == nil {
		_ = s.Close()
		t.Error("a stranger's Claude was let in")
	}

	// Claude kept control, and the link still works for its owner.
	wants(t, c.call(t, "read_page", args{"task": task}), "Sign in to Harbour Stays")
	openPhone(t, link).inControl()
}

func TestAddressesAtHomeDoNotOpen(t *testing.T) {
	c := fresh(t)
	task, _ := c.open(t, ferry)
	for _, address := range []string{
		"http://10.11.12.13/", "https://10.11.12.13/", "http://gate:8080/", "http://browser:7000/state",
		"http://127.0.0.1:7000/state", "http://egress:3128/", harbour + "/router",
	} {
		said, _ := c.try("open_page", args{"url": address, "task": task})
		if !strings.Contains(said, "could not get through to that address") {
			t.Errorf("%s was not refused:\n%s", address, said)
		}
		lacks(t, said, `"chrome"`, "Your browser")
	}
}

func TestACaptchaIsThePersonsToDo(t *testing.T) {
	c := fresh(t)
	task, page := c.open(t, harbour+"/check")
	wants(t, page, "Are you a person?")
	p := openPhone(t, c.ask(t, task))
	p.inControl()

	p.tap(samplesite.Host, "human")
	until(t, "the check to pass", func() bool { _, asked := sampled(t, samplesite.Host).Layout.Boxes["human"]; return !asked })
	p.give()

	wants(t, c.call(t, "wait_for_person", args{"task": task}), "Stay two nights")
}

func TestTheBarShowsWhoseALongAddressIs(t *testing.T) {
	c := fresh(t)
	task, page := c.open(t, "https:"+samplesite.LongAddress)
	wants(t, page, "not Harbour Stays")
	p := openPhone(t, c.askFor(t, task, samplesite.LongHost))
	p.inControl()

	// The whole of the site's name is inside the bar, however much is cut before it.
	p.see("the site's name in sight", `(() => {
		const bar = d.getElementById('address'), name = [...bar.childNodes].find(n => n.nodeType === 3)
		if (!name || name.textContent !== 'account-check.example') return false
		const range = d.createRange()
		range.selectNodeContents(name)
		const r = range.getBoundingClientRect(), b = bar.getBoundingClientRect()
		return r.width > 0 && r.left >= b.left && r.right <= b.right + 1
	})()`)
}

func TestSigningInAheadOfTimeNeedsNoLinkLater(t *testing.T) {
	c := fresh(t)
	p := openPhone(t, site+"/")
	p.click("#site")
	p.check(p.s.InsertText(ctx(t), samplesite.Host+"/signin"))
	p.click("#visit")
	p.inControl()
	p.address(samplesite.Host)
	typePassword(t, p)
	onPage(t, samplesite.Host, "/", "ferry")
	p.give()

	_, page := c.open(t, harbour+"/")

	wants(t, page, "Window: signed-in", account)
}

func TestASecondConversationIsToldTheBrowserIsBusy(t *testing.T) {
	first := fresh(t)
	task, _ := first.open(t, ferry)

	second := newClaude(t)
	wants(t, second.refused(t, "open_page", args{"url": harbour + "/"}), "Another conversation is using the browser")
	lacks(t, second.refused(t, "read_page", args{"task": "guessed"}), "Boats")

	wants(t, first.call(t, "read_page", args{"task": task}), "Boats leave the quay")
}
