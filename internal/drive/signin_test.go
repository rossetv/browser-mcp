package drive_test

import (
	"context"
	"errors"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser-mcp/internal/drive"
)

func TestAnAddressIsGivenWithoutWhatSignsIn(t *testing.T) {
	const at = "https://harbourstays.example"
	for address, want := range map[string]string{
		at + "/back?code=4/0Ab;c?d&scope=mail&state=Zx81":   at + "/back?code=[hidden]&scope=mail&state=[hidden]",
		at + "/#access_token=ey1.a&expires_in=3600":         at + "/#access_token=[hidden]&expires_in=3600",
		at + "/#/home?id_token=ey1.a":                       at + "/#/home?id_token=[hidden]",
		at + "/cas?ticket=ST-1-abc":                         at + "/cas?ticket=[hidden]",
		at + "/acs?SAMLResponse=PHNh%3D%3D&RelayState=r7":   at + "/acs?SAMLResponse=[hidden]&RelayState=[hidden]",
		at + "/?oauth_verifier=v1&sessionId=9;jsessionid=8": at + "/?oauth_verifier=[hidden]&sessionId=[hidden]",
		at + "/?c%6fde=4821&user_code=WDJB-MJHT":            at + "/?c%6fde=[hidden]&user_code=[hidden]",
		at + "/?code=ab1%26cd2%23ef3&page=2":                at + "/?code=[hidden]&page=2",
		at + "/go?next=https://a.example/b?code=ab12cd&p=2": at + "/go?next=https://a.example/b?code=[hidden]&p=2",
		at + "/go?next=%2Fb%3Fcode%3Dab12%2526cd%26p%3D2":   at + "/go?next=%2Fb%3Fcode%3D[hidden]%26p%3D2",
		at + "/go/https%253A%252F%252Fb%253Ftoken%253Dab12": at + "/go/https%253A%252F%252Fb%253Ftoken%253D[hidden]",
		at + "/oauth/callback?code=SUMMER":                  at + "/oauth/callback?code=[hidden]",
		at + "/?code=IE&state=ab12cd":                       at + "/?code=[hidden]&state=[hidden]",
		// With nothing in front, in the path, and by any name around a sign-in.
		"code=4/0Ab9 or /access_token=x1.y":                                  "code=[hidden] or /access_token=[hidden]",
		at + "/magic/Ab3dE-fGh_1jKlMnOpQrSt":                                 at + "/magic/[hidden]",
		at + "/users/password/reset/0f9e8d7c6b5a?lang=en-GB&page=2":          at + "/users/password/reset/[hidden]?lang=en-GB&page=2",
		at + "/login?next=" + "https%3A%2F%2Fb.example%2Fmagic%2FAb3dE9fGh1": at + "/login?next=https%3A%2F%2Fb.example%2Fmagic%2F[hidden]",
		at + "/wp-login.php?action=rp&key=Xy12Zw34Ab56&login=sam":            at + "/wp-login.php?action=rp&key=[hidden]&login=sam",
		at + "/?__clerk_ticket=Ab12Cd":                                       at + "/?__clerk_ticket=[hidden]",
		at + "/verify?confirmation=482913&meta=aQzWkTbnPe&hash=9f8e7d6c":     at + "/verify?confirmation=[hidden]&meta=[hidden]&hash=[hidden]",
		at + "/?user=sam&pass=weekend":                                       at + "/?user=sam&pass=[hidden]",
		at + "/reset-link/Ab3dE9fGh1":                                        at + "/reset-link/[hidden]", at + "/reset-token/Ab3dE9fGh1": at + "/reset-token/[hidden]",
		at + "/resets/Ab3dE9fGh1": at + "/resets/[hidden]", at + "/recovery-link/Ab3dE9fGh1": at + "/recovery-link/[hidden]",
		at + "/reset.php?k=Ab3dE9fGh1": at + "/reset.php?k=[hidden]", at + "/reset#Ab3dE9fGh1": at + "/reset#[hidden]",
		at + "/?token_v2=a&p=1": at + "/?token_v2=[hidden]&p=1", at + "/?token2=a&token_id=b&token_data=c": at + "/?token2=[hidden]&token_id=[hidden]&token_data=[hidden]",
		// In JSON, in JSON in a string, and a signed token anywhere.
		`{"accessToken":"4\/0Ab.c", "otp": 482913, "page":"x9-1"}`: `{"accessToken":"[hidden]", "otp": [hidden], "page":"x9-1"}`,
		`"{\"refresh_token\":\"r7Zk\"}"`:                           `"{\"refresh_token\":\"[hidden]\"}"`,
		"It is eyJhbGciOiJub25l.eyJzdWIiOiIxIn0.c2ln here":         "It is [hidden] here",
		// The whole of a value in JSON, whatever is in it, and an address there.
		`{"refresh_token":"AbC\u002Bd\"e'f g","page":"x9-1"}`:             `{"refresh_token":"[hidden]","page":"x9-1"}`,
		`{"password":"two words", 'password':'it "is" two'}`:              `{"password":"[hidden]", 'password':'[hidden]'}`,
		`{"to":"https:\/\/a.example?scope=mail\u0026code=4/0A\u0026p=2"}`: `{"to":"https:\/\/a.example?scope=mail\u0026code=[hidden]\u0026p=2"}`,
		`{"body":"{\"password\":\"a \\\"b\\\" c\"}"}`:                     `{"body":"{\"password\":\"[hidden]\"}"}`,
		// In settings, in a header and between tags.
		"access_token: abc and on":                              "access_token: [hidden] and on",
		"curl -H 'Authorization: Bearer abc' -H 'X-Api-Key: b'": "curl -H 'Authorization: Bearer [hidden]' -H 'X-Api-Key: [hidden]'",
		"<a:access_token type=\"b\">abc d</a:access_token>":     "<a:access_token type=\"b\">[hidden]</a:access_token>",
		"Your password: Xy12Zw34":                               "Your password: [hidden]",
		// A line that ends within one.
		at + "/cb?code=4/0AbCd\nEf9Gh1Jk2Lm3Np4Q and on":      at + "/cb?code=[hidden]\n[hidden] and on",
		"See " + at + "/a?token=ab12, or \"?state=x9-1\" now": "See " + at + "/a?token=[hidden] or \"?state=[hidden]\" now",
	} {
		if got := drive.Hide(address); got != want {
			t.Errorf("%s\n gives %s\n  want %s", address, got, want)
		}
	}
	for _, address := range []string{
		at + "/deals?code=SUMMER26&sort=price", at + "/phone?code=+353", at + "/shop?code=en-GB", at + "/shop?country_code=IE&promoCode=HX7Q2Z",
		at + "/issues?state=open&page=2", at + "/map?city=San+Jose&state=New+Mexico", at + "/show?ticket=adult&session=2",
		at + "/dp/B0C12XYZ34?th=1&psc=1", at + "/maps/@53.34,-6.26,15z/data=!4m6!3d53.3?authuser=0", at + "/s?q=what+is+a+token%3F&k=a%3Db",
		"What is this? code = 7, x=1", "code=IE", at + "/?code=10001", at + "/?code=SW1A+1AA", at + "/?code=NOT_FOUND",
		at + "/watch?v=dQw4w9WgXcQ&list=PL12ab34CD56ef78GH90", at + "/rooms/4829133/harbour-view-204", at + "/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqpt/edit",
		at + "/login?redirect_uri=https://www.example.com/en-GB/rooms/204&scope=openid%20profile&code_challenge_method=S256",
		"The callback for room 4829133 is at 10:30", `{"state":"open", "code":"IE", "sku":"B0C12XYZ34", "requirePassword":true}`,
		at + "/cb?page=2 Ef9Gh1Jk2Lm3Np4Q", at + "/w/index.php?title=OAuth&oldid=1393412787", at + "/confirm/4829133",
		at + "/recovery-shoes/B0C12XYZ34", `{"tokenCount": 1234, "max":"2"}`, "pass=12 fail=3", "code=P2002", "status=200;code=E11000",
		"Password: at least 8 letters", "Code: HX7Q2Z", "Authorization: required", "<token> goes here", "Day pass: 12", `{"code":"Not found"}`,
	} {
		if got := drive.Hide(address); got != address {
			t.Errorf("%s\n gives %s", address, got)
		}
	}
}

func TestWhereAStoppedLoadWasGoingIsToldOfThePressedLinkAlone(t *testing.T) {
	r := newRig(t)
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/signs")), "/cb", "0Ab", "reply")
	page := r.ok(r.Open(r.ctx, r.here+"/leads"))
	for _, element := range []string{`link "Continue"`, `link "A link from a mail"`, `link "A long one"`, `link "A short one to sign in with"`,
		`link "Moved"`, `button "Script"`, `button "Form"`} {
		got := r.ok(r.Click(r.ctx, r.ref(page, element)))
		r.has(got, `"localhost" is not a site the person added`, "with open_page")
		r.lacks(got, "Open \"http", "reply", "Zk29", "mPq7", "aQzW")
	}
	got := r.ok(r.Click(r.ctx, r.ref(page, `link "A product"`)))
	r.has(got, "Open "+strconv.Quote(r.there+"/cb?product=B0C12&q=red+shoes&code=IE&state=open#sizes"))
	got = r.ok(r.Click(r.ctx, r.ref(page, `link "How to sign in"`)))
	r.has(got, "Open "+strconv.Quote(r.there+"/login/how-to-reset-a-router?page=12"))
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

// The texts are long enough that work which grows with the square of the length
// misses the limit, and short enough that the race detector leaves much of it spare.
func TestALongTextIsGoneThroughOnce(t *testing.T) {
	const long = 1 << 16
	known := make([]string, 100_000)
	for i := range known {
		known[i] = strings.Repeat("a", 8+i%100) + strconv.Itoa(i)
	}
	if got := drive.Hide("it is AAAAAAAA0 here", known...); got != "it is [hidden] here" {
		t.Error(got)
	}
	texts := map[string]string{}
	for _, shape := range []string{"a=", "code=", "code=IE;", "a=%26", "%3D%253D", "%25", "/", "//a", "/login/", "?&;#=", "a", "a ", "eyJabcdefghij", "eyJabcdefghij.",
		`"a":`, `"code":"`, `\\`, "token ", "=\n", "login?a1b2c3d4=", "%", "aaaaaaaa ", "token:", "token: ", `"token":"`, "<token>a", `"token":"\\`, `\u0025`} {
		texts[shape] = strings.Repeat(shape, long/len(shape))
	}
	// This one has the most to look ahead over: a name every other letter, and
	// nothing that ends a value. It is longer, so that the square of it shows.
	texts["a="] = strings.Repeat("a=", 4*long/2)
	done := make(chan struct{})
	go func() {
		for shape, text := range texts {
			if text = drive.Hide(text, known...); text == "" {
				t.Errorf("nothing is left of %q", shape)
			}
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("it takes longer the longer the text is")
	}
}

func TestALongTextIsHiddenAsAShortOneIs(t *testing.T) {
	words := strings.Repeat("a word ", 1<<20/7-3)
	for i := 0; i < 30; i += 6 { // where the text is taken apart is somewhere in it
		text := words + strings.Repeat("x", i) + " code=4/0Ab correct horse " + words
		if got := drive.Hide(text, "correct horse"); strings.Contains(got, "0Ab") || strings.Contains(got, "horse") ||
			len(got) != len(text)-len("4/0Ab correct horse")+len("[hidden] [hidden]") {
			t.Errorf("%d letters further on: %d of %d are left", i, len(got), len(text))
		}
	}
}

// It does not run beside others, whose memory would count.
func TestAPageOfManyMegabytesTakesLittleMemoryMore(t *testing.T) {
	// long is what would show in memory if it were gone through at once. A text with
	// spaces is gone through in parts and takes time by its length, so a part and a half do.
	const long, parted, most = 4 << 20, 3 << 19, 150 << 20
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	for name, text := range map[string]string{
		"unbroken":           strings.Repeat("/", long),
		"long pieces":        strings.Repeat(strings.Repeat("/", 1<<19-9)+" ", parted>>19),
		"names":              strings.Repeat("a:", long/2),
		"names with a space": strings.Repeat("a: ", parted/3),
	} {
		runtime.GC()
		var is runtime.MemStats
		runtime.ReadMemStats(&is)
		before, peak := is.HeapAlloc, uint64(0)
		done := make(chan string)
		go func() { done <- drive.Hide(text, "a secret") }()
		for got := ""; got == ""; {
			select {
			case got = <-done:
				if name == "unbroken" && got != "[hidden]" {
					t.Errorf("%d letters of it are left", len(got))
				}
			case <-time.After(time.Millisecond):
				runtime.ReadMemStats(&is)
				peak = max(peak, is.HeapAlloc)
			}
		}
		if peak > before+most {
			t.Errorf("%s: %d MB more", name, (peak-before)>>20)
		}
		t.Logf("%s: %d MB", name, (max(peak, before)-before)>>20)
	}
}

func TestNobodyWaitsForASlowAnswerLongerThanTheyMay(t *testing.T) {
	d := drive.New(drive.Options{})
	d.Hold()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for name, wait := range map[string]func() error{
		"the clean window":  func() error { return d.DisposeClean(ctx) },
		"the end of a task": func() error { _, err := d.Close(ctx); return err },
		"the hand-back":     func() error { return d.Attach(ctx, "") },
		"going to sleep":    func() error { d.Rest(ctx); return context.Canceled },
		"what Stop ended": func() error {
			go d.Stop()
			_, err := d.Read(context.Background(), 1)
			return err
		},
	} {
		ended := make(chan error, 1)
		go func() { ended <- wait() }()
		cancel()
		select {
		case err := <-ended:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("%s still waits", name)
		}
	}
}

func TestASecretThatThePageBreaksIsHiddenWhole(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/broken"))
	r.lacks(page, "Rest", "horse", "battery")
	r.has(page, `link "Rooms and prices"`, `[hidden] and this is after"`, `"Next to it"`, `"A block below"`)
}
