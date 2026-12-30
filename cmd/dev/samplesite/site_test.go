package samplesite

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type direct struct{ site *Site }

func (d direct) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = r.URL.Host
	if r.Body == nil {
		r.Body = http.NoBody
	}
	w := httptest.NewRecorder()
	d.site.ServeHTTP(w, r)
	res := w.Result()
	res.Request = r
	return res, nil
}

type visitor struct {
	t *testing.T
	c *http.Client
}

func visit(t *testing.T, s *Site) visitor {
	jar, _ := cookiejar.New(nil)
	return visitor{t, &http.Client{Jar: jar, Transport: direct{s}}}
}

func (v visitor) do(r *http.Request) (string, int, []*http.Cookie) {
	v.t.Helper()
	r.RequestURI = ""
	res, err := v.c.Do(r)
	if err != nil {
		v.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	return string(body), res.StatusCode, res.Cookies()
}

func (v visitor) get(address string) string {
	v.t.Helper()
	body, _, _ := v.do(httptest.NewRequest("GET", address, nil))
	return body
}

// post sends a form given as name, value, name, value.
func (v visitor) post(address string, fields ...string) (string, int, []*http.Cookie) {
	v.t.Helper()
	form := url.Values{}
	for i := 0; i < len(fields); i += 2 {
		form.Set(fields[i], fields[i+1])
	}
	r := httptest.NewRequest("POST", address, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return v.do(r)
}

func wants(t *testing.T, page string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(page, part) {
			t.Fatalf("the page lacks %q:\n%s", part, page)
		}
	}
}

const home = "https://" + Host

func TestOnlyTheRightPasswordSignsInAndTheSessionOutlivesTheBrowser(t *testing.T) {
	s := New()
	v := visit(t, s)
	wants(t, v.get(home+"/"), "Quay House", "94 a night")

	v.post(home+"/signin/password", "email", Email, "password", "wrong")
	if got := s.SignedIn(); len(got) != 0 {
		t.Fatalf("a wrong password signed in %v", got)
	}

	v.c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	_, _, c := v.post(home+"/signin/password", "email", Email, "password", Password)
	if len(c) != 1 || c[0].MaxAge <= 0 {
		t.Fatalf("no persistent cookie: %v", c)
	}
	wants(t, v.get(home+"/"), "Signed in as "+Email, "84 a night")
	if got := s.SignedIn(); !slices.Equal(got, []string{Email}) {
		t.Fatalf("signed in: %v", got)
	}

	s.Reset()
	wants(t, v.get(home+"/"), "94 a night")
}

func TestTheEmailedCodeIsOnNoPageAndWorksOnce(t *testing.T) {
	s := New()
	v := visit(t, s)
	page, _, _ := v.post(home+"/signin/code", "email", Email)
	code := s.Code()
	if len(code) != 6 || strings.Contains(page, code) {
		t.Fatalf("code %q, page:\n%s", code, page)
	}
	page, _, _ = v.post(home+"/signin/verify", "email", Email, "code", "x"+code)
	wants(t, page, "not right")
	page, _, _ = v.post(home+"/signin/verify", "email", Email, "code", code)
	wants(t, page, "Signed in as "+Email)

	page, _, _ = visit(t, s).post(home+"/signin/verify", "email", Email, "code", code)
	wants(t, page, "not right")
}

func TestTheProvidersPostBackSignsInOnce(t *testing.T) {
	s := New()
	v := visit(t, s)
	page, _, _ := v.post("https://"+ProviderHost+"/authorize", "email", Email, "password", Password)
	wants(t, page, `action="//`+Host+`/callback"`)
	grant := regexp.MustCompile(`name="grant" value="(\w+)"`).FindStringSubmatch(page)[1]

	v.post(home+"/callback", "grant", grant)
	wants(t, v.get(home+"/"), "Signed in as "+Email)

	if _, status, _ := visit(t, s).post(home+"/callback", "grant", grant); status != http.StatusForbidden {
		t.Fatalf("a used grant answered %d", status)
	}
}

func TestABookingWithACardFromTheFrameIsKeptAndListed(t *testing.T) {
	s := New()
	v := visit(t, s)
	wants(t, v.get(home+"/book?stay=quay-house"), "Sign in to Harbour Stays")
	v.post(home+"/signin/password", "email", Email, "password", Password)

	page := v.get(home + "/book?stay=quay-house")
	wants(t, page, `src="//`+CardHost+`/card?ref=`)
	ref := regexp.MustCompile(`name="ref" value="(\w+)"`).FindStringSubmatch(page)[1]
	v.post("https://"+CardHost+"/card", "ref", ref, "number", "4242 4242 4242 4242")
	page, _, _ = v.post(home+"/book", "stay", "quay-house", "ref", ref, "guest", "Sam", "arrival", "3 May", "nights", "2")

	wants(t, page, "Quay House", "card ending 4242")
	want := []Booking{{Stay: "Quay House", Guest: "Sam", Arrival: "3 May", Nights: 2, Card: "4242"}}
	if got := s.Bookings(); !slices.Equal(got, want) {
		t.Fatalf("booked %+v", got)
	}
}

func TestEachHostServesItsOwnSite(t *testing.T) {
	v := visit(t, New())
	wants(t, v.get(home+":443/offers"), "Ferry times")
	wants(t, v.get("https:"+LongAddress), "not Harbour Stays")
	if _, status, _ := v.do(httptest.NewRequest("GET", "https://"+OtherHost+"/signin", nil)); status != http.StatusNotFound {
		t.Fatalf("another site served the sign-in: %d", status)
	}
}
