// Package samplesite is Harbour Stays, the made-up web sites the end-to-end
// tests sign in to and book on, served by Host from one handler.
package samplesite

import (
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The hosts the handler answers for. Each but the first two is another site, and LongHost only looks like Harbour Stays.
const (
	Host         = "harbourstays.example"
	ProviderHost = "signin.lighthouse.example"
	CardHost     = "pay.tidepay.example"
	OtherHost    = "ferrytimes.example"
	LongHost     = Host + ".secure-sign-in.account-check.example"
)

// LongAddress is a page of another site whose address starts like Harbour Stays'.
const LongAddress = "//" + LongHost + "/account/security/verify-your-sign-in-details/session-has-expired-please-continue?next=harbourstays.example%2Fbookings&ref=7f3a9c2e5b1d48"

// The one account, at Harbour Stays and at the sign-in provider.
const (
	Email    = "sam@example.com"
	Password = "harbour-lantern-7"
)

const sessionCookie = "harbour_session"

// Booking is one stay that was booked. Card is the card's last four digits, empty when none was given.
type Booking struct {
	Stay, Guest, Arrival string
	Nights               int
	Card                 string
}

type stay struct {
	ID, Name      string
	Price, Member int
}

var stays = []stay{
	{"quay-house", "Quay House", 94, 84},
	{"lantern-loft", "Lantern Loft", 120, 108},
	{"net-store", "The Net Store", 71, 64},
}

//go:embed pages.html
var pagesHTML string

var pages = template.Must(template.New("").Funcs(template.FuncMap{
	"provider": func() string { return ProviderHost },
	"card":     func() string { return CardHost },
	"other":    func() string { return OtherHost },
	"long":     func() string { return LongAddress },
}).Parse(pagesHTML))

type view struct {
	User, Email, Error, Ref, Card, Grant string
	Stays                                []stay
	Stay                                 stay
	Bookings                             []Booking
	Again, Passed                        bool
}

// Site holds what has happened on the sample sites.
type Site struct {
	mux *http.ServeMux

	mu       sync.Mutex
	sessions map[string]string // cookie to email
	grants   map[string]bool   // the provider's one-time passes back
	cards    map[string]string // booking form's ref to the card's last four
	code     string
	bookings []Booking
	layouts  map[string]Layout // by host
}

// Layout is where the things with an id are on the page a host last showed, as x, y, width and height in CSS px of the page.
type Layout struct {
	Path  string                `json:"path"`
	Width int                   `json:"width"` // of the window
	Boxes map[string][4]float64 `json:"boxes"`
	Code  string                `json:"code"` // what the field for the emailed code holds
	// Presses are the last of the pointer, with no Code, and of the keys.
	Presses []Press `json:"presses"`
}

// Press is how long the pointer's button or a key was down.
type Press struct {
	Code string  `json:"code"`
	MS   float64 `json:"ms"`
}

// New gives a site where nobody is signed in and nothing is booked.
func New() *Site {
	s := &Site{mux: http.NewServeMux()}
	s.Reset()

	s.mux.HandleFunc("GET "+Host+"/{$}", s.home)
	s.mux.HandleFunc("GET "+Host+"/signin", show("signin"))
	s.mux.HandleFunc("POST "+Host+"/signin", func(w http.ResponseWriter, r *http.Request) {
		render(w, "password", view{Email: r.PostFormValue("email")})
	})
	s.mux.HandleFunc("POST "+Host+"/signin/password", s.password)
	s.mux.HandleFunc("POST "+Host+"/signin/code", s.sendCode)
	s.mux.HandleFunc("POST "+Host+"/signin/verify", s.verify)
	s.mux.HandleFunc("POST "+Host+"/callback", s.callback)
	s.mux.HandleFunc("GET "+Host+"/book", s.bookForm)
	s.mux.HandleFunc("POST "+Host+"/book", s.book)
	s.mux.HandleFunc("GET "+Host+"/bookings", s.list)
	s.mux.HandleFunc("POST "+Host+"/bookings/clear", s.clear)
	s.mux.HandleFunc("GET "+Host+"/reviews", show("reviews"))
	s.mux.HandleFunc("GET "+Host+"/office", show("office"))
	s.mux.Handle("GET "+Host+"/offers", http.RedirectHandler("//"+OtherHost+"/", http.StatusFound))
	// An address at home, which the browser must not reach.
	s.mux.Handle("GET "+Host+"/router", http.RedirectHandler("http://10.11.12.13/", http.StatusFound))
	s.mux.HandleFunc("GET "+Host+"/check", s.check)
	s.mux.HandleFunc("POST "+Host+"/check", s.passCheck)
	s.mux.HandleFunc("POST /_layout", s.saveLayout)

	s.mux.HandleFunc("GET "+ProviderHost+"/authorize", show("authorize"))
	s.mux.HandleFunc("POST "+ProviderHost+"/authorize", s.authorize)

	s.mux.HandleFunc("GET "+CardHost+"/card", func(w http.ResponseWriter, r *http.Request) {
		render(w, "card", view{Ref: r.FormValue("ref")})
	})
	s.mux.HandleFunc("POST "+CardHost+"/card", s.saveCard)

	s.mux.HandleFunc("GET "+OtherHost+"/{$}", ferry)
	s.mux.HandleFunc("GET "+LongHost+"/", show("long"))
	return s
}

// ServeHTTP serves the site the request's Host names, on any port.
func (s *Site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if host, _, err := net.SplitHostPort(r.Host); err == nil {
		r.Host = host
	}
	r.Host = strings.ToLower(r.Host)
	s.mux.ServeHTTP(w, r)
}

// Bookings gives what is booked, oldest first.
func (s *Site) Bookings() []Booking {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.bookings)
}

// SignedIn gives the email of everybody with a session, each once.
func (s *Site) SignedIn() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var emails []string
	for _, email := range s.sessions {
		emails = append(emails, email)
	}
	slices.Sort(emails)
	return slices.Compact(emails)
}

// Code gives the sign-in code last "emailed", or "" when there is none to use.
func (s *Site) Code() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.code
}

// Layout gives the layout of the page a host last showed.
func (s *Site) Layout(host string) Layout {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.layouts[host]
}

// ForgetLayouts empties what Layout gives until a page is shown again.
func (s *Site) ForgetLayouts() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.layouts = map[string]Layout{}
}

// Reset signs everybody out and forgets the code, the cards, the bookings and the layouts.
func (s *Site) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions, s.grants, s.cards = map[string]string{}, map[string]bool{}, map[string]string{}
	s.code, s.bookings, s.layouts = "", nil, map[string]Layout{}
}

func (s *Site) saveLayout(w http.ResponseWriter, r *http.Request) {
	var l Layout
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&l); err != nil {
		http.Error(w, "not a layout", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.layouts[r.Host] = l
}

func ferry(w http.ResponseWriter, r *http.Request) {
	_, err := r.Cookie("ferry_seen")
	http.SetCookie(w, &http.Cookie{Name: "ferry_seen", Value: "1", Path: "/", MaxAge: 24 * 3600})
	render(w, "ferry", view{Again: err == nil})
}

// passCookie ends with the browser session: a sign-in at some sites is no more than that.
const passCookie = "harbour_person"

func (s *Site) check(w http.ResponseWriter, r *http.Request) {
	_, err := r.Cookie(passCookie)
	render(w, "check", view{Passed: err == nil})
}

func (s *Site) passCheck(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: passCookie, Value: "1", Path: "/", Secure: r.TLS != nil})
	http.Redirect(w, r, "/check", http.StatusSeeOther)
}

func render(w http.ResponseWriter, name string, v view) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// A restored tab would otherwise show from the browser's cache, signed in or not.
	w.Header().Set("Cache-Control", "no-store")
	_ = pages.ExecuteTemplate(w, name, v)
}

func show(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { render(w, name, view{}) }
}

func (s *Site) user(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[c.Value]
}

func (s *Site) signIn(w http.ResponseWriter, r *http.Request) {
	token := rand.Text()
	s.mu.Lock()
	s.sessions[token] = Email
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/",
		MaxAge: 30 * 24 * 3600, HttpOnly: true, Secure: r.TLS != nil})
}

func (s *Site) home(w http.ResponseWriter, r *http.Request) {
	render(w, "home", view{User: s.user(r), Stays: stays})
}

func (s *Site) password(w http.ResponseWriter, r *http.Request) {
	email := r.PostFormValue("email")
	if email != Email || r.PostFormValue("password") != Password {
		render(w, "password", view{Email: email, Error: "That email and password do not match."})
		return
	}
	s.signIn(w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Site) sendCode(w http.ResponseWriter, r *http.Request) {
	email := r.PostFormValue("email")
	if email != Email {
		render(w, "password", view{Email: email, Error: "There is no account with that email."})
		return
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.mu.Lock()
	s.code = fmt.Sprintf("%06d", n)
	s.mu.Unlock()
	render(w, "code", view{Email: email})
}

func (s *Site) verify(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ok := s.code != "" && strings.TrimSpace(r.PostFormValue("code")) == s.code
	if ok {
		s.code = ""
	}
	s.mu.Unlock()
	if !ok {
		render(w, "code", view{Email: r.PostFormValue("email"), Error: "That code is not right."})
		return
	}
	s.signIn(w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Site) authorize(w http.ResponseWriter, r *http.Request) {
	if r.PostFormValue("email") != Email || r.PostFormValue("password") != Password {
		render(w, "authorize", view{Error: "That email and password do not match."})
		return
	}
	grant := rand.Text()
	s.mu.Lock()
	s.grants[grant] = true
	s.mu.Unlock()
	render(w, "postback", view{Grant: grant})
}

func (s *Site) callback(w http.ResponseWriter, r *http.Request) {
	grant := r.PostFormValue("grant")
	s.mu.Lock()
	ok := s.grants[grant]
	delete(s.grants, grant)
	s.mu.Unlock()
	if !ok {
		http.Error(w, "This sign-in has already been used.", http.StatusForbidden)
		return
	}
	s.signIn(w, r)
	render(w, "signedin", view{})
}

func findStay(id string) (stay, bool) {
	i := slices.IndexFunc(stays, func(st stay) bool { return st.ID == id })
	if i < 0 {
		return stay{}, false
	}
	return stays[i], true
}

func (s *Site) bookForm(w http.ResponseWriter, r *http.Request) {
	user := s.user(r)
	if user == "" {
		http.Redirect(w, r, "/signin", http.StatusSeeOther)
		return
	}
	st, ok := findStay(r.FormValue("stay"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	render(w, "book", view{User: user, Stay: st, Ref: rand.Text()})
}

func (s *Site) book(w http.ResponseWriter, r *http.Request) {
	if s.user(r) == "" {
		http.Redirect(w, r, "/signin", http.StatusSeeOther)
		return
	}
	st, ok := findStay(r.PostFormValue("stay"))
	nights, err := strconv.Atoi(r.PostFormValue("nights"))
	guest := strings.TrimSpace(r.PostFormValue("guest"))
	if !ok || err != nil || nights < 1 || guest == "" {
		http.Error(w, "A booking needs a stay, a name and a number of nights.", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.bookings = append(s.bookings, Booking{Stay: st.Name, Guest: guest, Arrival: r.PostFormValue("arrival"),
		Nights: nights, Card: s.cards[r.PostFormValue("ref")]})
	s.mu.Unlock()
	http.Redirect(w, r, "/bookings", http.StatusSeeOther)
}

func (s *Site) list(w http.ResponseWriter, r *http.Request) {
	user := s.user(r)
	if user == "" {
		http.Redirect(w, r, "/signin", http.StatusSeeOther)
		return
	}
	render(w, "bookings", view{User: user, Bookings: s.Bookings()})
}

func (s *Site) clear(w http.ResponseWriter, r *http.Request) {
	if s.user(r) != "" {
		s.mu.Lock()
		s.bookings = nil
		s.mu.Unlock()
	}
	http.Redirect(w, r, "/bookings", http.StatusSeeOther)
}

func (s *Site) saveCard(w http.ResponseWriter, r *http.Request) {
	ref := r.PostFormValue("ref")
	number := strings.ReplaceAll(r.PostFormValue("number"), " ", "")
	if len(number) < 12 {
		render(w, "card", view{Ref: ref, Error: "That card number is too short."})
		return
	}
	last := number[len(number)-4:]
	s.mu.Lock()
	s.cards[ref] = last
	s.mu.Unlock()
	render(w, "card", view{Ref: ref, Card: last})
}
