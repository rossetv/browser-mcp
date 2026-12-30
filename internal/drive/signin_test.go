package drive_test

import (
	"strconv"
	"testing"

	"browser-mcp/internal/drive"
)

func TestAnAddressIsGivenWithoutWhatSignsIn(t *testing.T) {
	const at = "https://harbourstays.example"
	for address, want := range map[string]string{
		at + "/back?code=4/0Ab;c?d&scope=mail&state=Zx81":     at + "/back?code=[hidden]&scope=mail&state=[hidden]",
		at + "/#access_token=ey1.a&expires_in=3600":           at + "/#access_token=[hidden]&expires_in=3600",
		at + "/#/home?id_token=ey1.a":                         at + "/#/home?id_token=[hidden]",
		at + "/cas?ticket=ST-1-abc":                           at + "/cas?ticket=[hidden]",
		at + "/acs?SAMLResponse=PHNh%3D%3D&RelayState=r7":     at + "/acs?SAMLResponse=[hidden]&RelayState=[hidden]",
		at + "/?oauth_verifier=v1&sessionId=9;jsessionid=8":   at + "/?oauth_verifier=[hidden]&sessionId=[hidden]",
		at + "/?c%6fde=4821&user_code=WDJB-MJHT":              at + "/?c%6fde=[hidden]&user_code=[hidden]",
		at + "/?code=ab1%26cd2%23ef3&page=2":                  at + "/?code=[hidden]&page=2",
		at + "/go?next=https://a.example/b?code=ab12cd&p=2":   at + "/go?next=https://a.example/b?code=[hidden]&p=2",
		at + "/go?next=%2Fb%3Fcode%3Dab12%2526cd%26p%3D2":     at + "/go?next=%2Fb%3Fcode%3D[hidden]%26p%3D2",
		at + "/go/https%253A%252F%252Fb%253Ftoken%253Dab12":   at + "/go/https%253A%252F%252Fb%253Ftoken%253D[hidden]",
		at + "/oauth/callback?code=SUMMER":                    at + "/oauth/callback?code=[hidden]",
		at + "/?code=IE&state=ab12cd":                         at + "/?code=[hidden]&state=[hidden]",
		"See " + at + "/a?token=ab12, or \"?state=x9-1\" now": "See " + at + "/a?token=[hidden] or \"?state=[hidden]\" now",
	} {
		if got := drive.HideSignIn(address); got != want {
			t.Errorf("%s\n gives %s\n  want %s", address, got, want)
		}
	}
	for _, address := range []string{
		at + "/deals?code=SUMMER26&sort=price", at + "/phone?code=+353", at + "/shop?code=en-GB", at + "/shop?country_code=IE&promoCode=HX7Q2Z",
		at + "/issues?state=open&page=2", at + "/map?city=San+Jose&state=New+Mexico", at + "/show?ticket=adult&session=2",
		at + "/dp/B0C12XYZ34?th=1&psc=1", at + "/maps/@53.34,-6.26,15z/data=!4m6!3d53.3?authuser=0", at + "/s?q=what+is+a+token%3F&k=a%3Db",
		"What is this? code = 7, x=1",
	} {
		if got := drive.HideSignIn(address); got != address {
			t.Errorf("%s\n gives %s", address, got)
		}
	}
}

func TestWhereAStoppedLoadWasGoingIsToldOfThePressedLinkAlone(t *testing.T) {
	r := newRig(t)
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/signs")), "/cb", "0Ab", "reply")
	page := r.ok(r.Open(r.ctx, r.here+"/leads"))
	for _, element := range []string{`link "Continue"`, `link "A link from a mail"`, `link "Moved"`, `button "Script"`, `button "Form"`} {
		got := r.ok(r.Click(r.ctx, r.ref(page, element)))
		r.has(got, `"localhost" is not a site the person added`, "with open_page")
		r.lacks(got, "Open \"http", "reply", "Zk29")
	}
	got := r.ok(r.Click(r.ctx, r.ref(page, `link "A product"`)))
	r.has(got, "Open "+strconv.Quote(r.there+"/cb?product=B0C12&q=red+shoes&code=IE&state=open#sizes"))
}

func TestNoWordsOfAPageHoldWhatSignsIn(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/leads?code=4/0AbHere"))
	r.has(page, "Address: "+strconv.Quote(r.here+"/leads?code=[hidden]"), "/cb?token=[hidden]", "/cb?ticket=[hidden]",
		"/cb?next=1&code=[hidden] and a deal at", "/deal?code=SUMMER26")
	r.lacks(page, "0Ab")
	if _, err := r.Picture(r.ctx); err == nil {
		t.Error("a picture shows it")
	}
	asked := r.ok(r.Click(r.ctx, r.ref(page, `button "Ask"`)))
	r.has(asked, "A dialog is open", "/cb#id_token=[hidden]")
	r.lacks(asked, "0Ab")
}
