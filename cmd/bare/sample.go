package main

import (
	"context"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"browser-mcp/internal/egress"
)

// The made-up sites the self-test signs in to. They are reached through the
// proxy's map alone, and what is logged here is only what the self-test typed.
const (
	sampleSite    = "harbourstays.example"
	sampleAccount = "accounts.harbourstays.example"
	signedCookie  = "harbour"
)

// sample is the proxy as the self-test runs it, with the sample site behind it.
func sample(ctx context.Context) error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	site := &http.Server{Handler: sampleHandler(say), ReadHeaderTimeout: 10 * time.Second}
	context.AfterFunc(ctx, func() { _ = site.Close() })
	go func() { _ = site.Serve(listener) }()

	proxy, err := net.Listen("tcp", ":"+egress.Port)
	if err != nil {
		return err
	}
	to := listener.Addr().String()
	return egress.Serve(ctx, proxy, egress.Options{Map: map[string]string{sampleSite: to, sampleAccount: to}})
}

func sampleHandler(say func(string)) http.Handler {
	page := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// A restored tab would otherwise show from Chrome's cache, which proves nothing.
		w.Header().Set("Cache-Control", "no-store")
		_, _ = fmt.Fprintf(w, samplePage, body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if r.Host == sampleAccount {
			page(w, `<div class="at head">Harbour account</div><div class="at" style="top:110px">A second window, for signing in.</div>`)
			return
		}
		if who, err := r.Cookie(signedCookie); err == nil {
			name, _ := url.QueryUnescape(who.Value)
			say("sample: visit signed in")
			page(w, `<div class="at head">Harbour Stays</div><div class="at in">Signed in as `+html.EscapeString(name)+`</div>`+sampleButtons)
			return
		}
		say("sample: visit signed out")
		page(w, `<div class="at head">Harbour Stays</div><form method="post" action="/login">
<input class="at field" name="who" placeholder="Email or name" autocomplete="off" autocapitalize="off">
<button class="at" style="top:180px">Continue</button></form>`+sampleButtons)
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		who := r.PostFormValue("who")
		say("sample: signed in as " + strconv.Quote(who))
		// One cookie that ends with the browser's session, one that does not.
		for _, c := range []*http.Cookie{
			{Name: signedCookie, Value: url.QueryEscape(who), Path: "/"},
			{Name: signedCookie + "-kept", Value: "1", Path: "/", MaxAge: 3600},
		} {
			http.SetCookie(w, c)
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /seen", func(w http.ResponseWriter, r *http.Request) {
		h, _ := strconv.Atoi(r.FormValue("h"))
		y, _ := strconv.Atoi(r.FormValue("y"))
		say(fmt.Sprintf("sample: height %d scrolled %d", h, y))
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

const sampleButtons = `<button type="button" class="at" style="top:260px" onclick="document.getElementById('map').classList.toggle('dark')">Show the map</button>
<button type="button" class="at" style="top:340px" onclick="window.open('http://` + sampleAccount + `/','_blank','popup,width=400,height=600')">Sign in with Harbour account</button>
<div id="map" class="at" style="top:430px;height:160px">Map of the harbour</div>`

// CSS spells it "color".
//
//nolint:misspell
const samplePage = `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Harbour Stays</title><style>
body { margin: 0; height: 2400px; font: 20px sans-serif; background: #fff; color: #123 }
.at { position: absolute; left: 20px; width: 460px; box-sizing: border-box; min-height: 56px }
.head { top: 20px; font-size: 32px; font-weight: bold; color: #0a5c66 }
.field { top: 100px; font-size: 22px; padding: 0 16px; border: 2px solid #789; border-radius: 10px }
button { font-size: 20px; border: 0; border-radius: 10px; background: #0a5c66; color: #fff }
.in { top: 100px; background: #dff3e4; padding: 16px; border-radius: 10px }
#map { background: #bfe3ef; padding: 16px }
#map.dark { background: #10303a; color: #fff }
</style>%s<script>
let timer
const seen = () => { clearTimeout(timer); timer = setTimeout(() => fetch('/seen?h=' + innerHeight + '&y=' + Math.round(scrollY)), 300) }
addEventListener('resize', seen); addEventListener('scroll', seen); seen()
</script>`
