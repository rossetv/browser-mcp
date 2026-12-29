package egress

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const public = "93.184.216.34"

var errStop = errors.New("judged public, and stopped before a packet left")

// fakeDNS answers A queries from answers, one entry a query, the last one for ever. An entry may
// hold several addresses, separated by spaces.
type fakeDNS struct {
	mu      sync.Mutex
	answers map[string][]string
	asked   []string
}

func (f *fakeDNS) set(name string, ips ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[name] = ips
}

func startDNS(t *testing.T, answers map[string][]string) (*fakeDNS, string) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	f := &fakeDNS{answers: answers}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || len(m.Questions) == 0 {
				continue
			}
			q := m.Questions[0]
			name := strings.ToLower(strings.TrimSuffix(q.Name.String(), "."))
			m.Response, m.RecursionAvailable, m.Additionals = true, true, nil
			f.mu.Lock()
			f.asked = append(f.asked, name)
			ips := f.answers[name]
			if len(ips) == 0 {
				m.RCode = dnsmessage.RCodeNameError
			} else if q.Type == dnsmessage.TypeA {
				for _, ip := range strings.Fields(ips[0]) {
					m.Answers = append(m.Answers, dnsmessage.Resource{
						Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class},
						Body:   &dnsmessage.AResource{A: netip.MustParseAddr(ip).As4()},
					})
				}
				if len(ips) > 1 {
					f.answers[name] = ips[1:]
				}
			}
			f.mu.Unlock()
			out, err := m.Pack()
			if err == nil {
				_, _ = conn.WriteTo(out, from)
			}
		}
	}()
	return f, conn.LocalAddr().String()
}

type harness struct {
	proxy  *proxy
	client *http.Client
	addr   string
	stop   context.CancelFunc
	logs   *lockedBuffer

	mu     sync.Mutex
	judged []string
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// start runs a proxy that records every address judged, and lets no allowed one be reached.
func start(t *testing.T, o Options, change ...func(*proxy)) *harness {
	t.Helper()
	p, err := newProxy(o)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{proxy: p, logs: &lockedBuffer{}}
	p.log = log.New(h.logs, "", 0)
	p.control = func(network, address string, c syscall.RawConn) error {
		h.mu.Lock()
		h.judged = append(h.judged, address)
		h.mu.Unlock()
		if err := p.judge(network, address, c); err != nil {
			return err
		}
		return errStop
	}
	for _, f := range change {
		f(p)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	h.addr, h.stop = ln.Addr().String(), cancel
	transport := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: h.addr})}
	t.Cleanup(transport.CloseIdleConnections)
	h.client = &http.Client{Transport: transport}
	return h
}

func (h *harness) addresses() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.judged)
}

func (h *harness) get(t *testing.T, target string) (int, string) {
	t.Helper()
	res, err := h.client.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

// connect sends CONNECT as written, so that no client library tidies the address first.
func (h *harness) connect(t *testing.T, authority string) (net.Conn, *bufio.Reader, int) {
	t.Helper()
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(c, "CONNECT "+authority+" HTTP/1.1\r\nHost: "+authority+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	// What follows a CONNECT answer is the tunnel, not a body to close.
	res, err := http.ReadResponse(r, &http.Request{Method: http.MethodConnect}) //nolint:bodyclose
	if err != nil {
		t.Fatal(err)
	}
	return c, r, res.StatusCode
}

func TestEveryPrivateRangeIsRefusedFromEndToEnd(t *testing.T) {
	p, err := newProxy(Options{})
	if err != nil {
		t.Fatal(err)
	}
	refused := []string{
		"0.0.0.0", "0.255.255.255", "10.0.0.0", "10.255.255.255", "100.64.0.0", "100.127.255.255",
		"127.0.0.0", "127.255.255.255", "169.254.0.0", "169.254.255.255", "172.16.0.0", "172.31.255.255",
		"192.0.0.0", "192.0.0.255", "192.0.2.0", "192.0.2.255", "192.88.99.0", "192.88.99.255",
		"192.168.0.0", "192.168.255.255", "198.18.0.0", "198.19.255.255", "198.51.100.0", "198.51.100.255",
		"203.0.113.0", "203.0.113.255", "224.0.0.0", "239.255.255.255", "240.0.0.0", "255.255.255.255",
	}
	allowed := []string{
		public, "1.0.0.0", "9.255.255.255", "11.0.0.0", "100.63.255.255", "100.128.0.0", "126.255.255.255",
		"128.0.0.0", "169.253.255.255", "169.255.0.0", "172.15.255.255", "172.32.0.0", "192.0.1.0",
		"192.167.255.255", "192.169.0.0", "198.17.255.255", "198.20.0.0", "223.255.255.255",
	}
	for _, ip := range refused {
		if p.judge("tcp4", ip+":443", nil) == nil {
			t.Errorf("%s was allowed", ip)
		}
	}
	for _, ip := range allowed {
		if p.judge("tcp4", ip+":443", nil) != nil {
			t.Errorf("%s was refused", ip)
		}
	}
	for _, address := range []string{"[::1]:443", "[2606:4700::1111]:443", "[::ffff:93.184.216.34]:443"} {
		if p.judge("tcp6", address, nil) == nil {
			t.Errorf("%s was allowed", address)
		}
	}
}

func TestAWayHomeIsRefusedHoweverItIsWritten(t *testing.T) {
	_, dns := startDNS(t, map[string][]string{"router.example": {"10.11.12.13"}})
	for authority, judged := range map[string][]string{
		"10.11.12.13:443":            {"10.11.12.13:443"},
		"127.0.0.1:80":               {"127.0.0.1:80"},
		"router.example:443":         {"10.11.12.13:443"},
		"ROUTER.Example.:443":        {"10.11.12.13:443"},
		"[::1]:443":                  nil,
		"[fd00::1]:443":              nil,
		"[fe80::1]:443":              nil,
		"[fe80::1%25en0]:443":        nil,
		"[::ffff:10.11.12.13]:443":   nil,
		"[64:ff9b::a0b:c0d]:443":     nil,
		"0x7f.1:443":                 nil,
		"2130706433:443":             nil,
		"router.example.example:443": nil,
	} {
		t.Run(authority, func(t *testing.T) {
			h := start(t, Options{Resolvers: []string{dns}})
			_, _, status := h.connect(t, authority)
			if status == http.StatusOK {
				t.Fatal("a tunnel was opened")
			}
			if got := h.addresses(); !slices.Equal(got, judged) {
				t.Errorf("judged %v, want %v", got, judged)
			}
			if judged != nil && status != http.StatusForbidden {
				t.Errorf("status %d, want 403", status)
			}
		})
	}
}

func TestANameThatChangesItsAnswerCannotPass(t *testing.T) {
	_, dns := startDNS(t, map[string][]string{"rebind.example": {public, "10.11.12.13"}})
	h := start(t, Options{Resolvers: []string{dns}})

	first, _ := h.get(t, "http://rebind.example/")
	second, _ := h.get(t, "http://rebind.example/")

	want := []string{public + ":80", "10.11.12.13:80"}
	if got := h.addresses(); !slices.Equal(got, want) {
		t.Fatalf("judged %v, want %v", got, want)
	}
	if first != http.StatusBadGateway || second != http.StatusForbidden {
		t.Errorf("statuses %d and %d, want the public one tried (502) and then 403", first, second)
	}
}

func TestTheProxysOwnAnswersAloneAreMarked(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(Own, "1")
		_, _ = io.WriteString(w, Refused)
	}))
	defer site.Close()
	_, dns := startDNS(t, map[string][]string{"home.example": {"10.11.12.13"}, "down.example": {public}})
	h := start(t, Options{Resolvers: []string{dns}, Map: map[string]string{"site.example": site.Listener.Addr().String()}})
	for address, own := range map[string]bool{"http://10.11.12.13/": true, "http://home.example/": true, "http://down.example/": true, "http://site.example/": false} {
		res, err := h.client.Get(address)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if got := res.Header.Get(Own) != ""; got != own {
			t.Errorf("%s: marked %v, want %v", address, got, own)
		}
	}
}

func TestARedirectHomeIsRefused(t *testing.T) {
	site := httptest.NewServer(http.RedirectHandler("http://10.11.12.13/admin", http.StatusFound))
	defer site.Close()
	h := start(t, Options{Map: map[string]string{"site.example": site.Listener.Addr().String()}})

	status, body := h.get(t, "http://site.example/")

	if status != http.StatusForbidden || !strings.Contains(body, Refused) {
		t.Errorf("status %d, body %q", status, body)
	}
	if got := h.addresses(); !slices.Equal(got, []string{"10.11.12.13:80"}) {
		t.Errorf("judged %v", got)
	}
}

func TestAPlainRequestIsForwardedWholeToTheNameInItsURL(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Host+" "+r.URL.RequestURI()+" "+r.Header.Get("Cookie"))
	}))
	defer site.Close()
	h := start(t, Options{Map: map[string]string{"site.example": site.Listener.Addr().String()}})

	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = io.WriteString(c, "GET http://site.example/a%2Fb?x=1;y=%zz HTTP/1.1\r\nHost: other.example\r\nCookie: k=v\r\nConnection: close\r\n\r\n")
	answer, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(answer), "site.example /a%2Fb?x=1;y=%zz k=v") {
		t.Errorf("answer %q", answer)
	}
}

func TestOnlyWebPortsAndWebRequestsAreServed(t *testing.T) {
	h := start(t, Options{})
	for _, authority := range []string{public + ":22", public + ":8080", public + ":0443"} {
		if _, _, status := h.connect(t, authority); status != http.StatusForbidden {
			t.Errorf("CONNECT %s: %d", authority, status)
		}
	}
	if status, _ := h.get(t, "http://"+public+":3128/"); status != http.StatusForbidden {
		t.Errorf("plain request to another port: %d", status)
	}
	res, err := http.Get("http://" + h.addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("request to the proxy itself: %d", res.StatusCode)
	}
	if got := h.addresses(); got != nil {
		t.Errorf("judged %v", got)
	}
}

func TestABlockedSiteIsRefusedWithItsSubDomains(t *testing.T) {
	_, dns := startDNS(t, map[string][]string{
		"harbourstays.example": {public}, "a.b.harbourstays.example": {public}, "notharbourstays.example": {public},
	})
	h := start(t, Options{Resolvers: []string{dns}, BlockedSites: []string{" HarbourStays.example. "}})

	for _, authority := range []string{"harbourstays.example:443", "A.B.HARBOURSTAYS.EXAMPLE.:443", "harbourstays.example..:443"} {
		if _, _, status := h.connect(t, authority); status != http.StatusForbidden {
			t.Errorf("%s: %d", authority, status)
		}
	}
	if got := h.addresses(); got != nil {
		t.Errorf("a blocked site was dialled: %v", got)
	}
	h.connect(t, "notharbourstays.example:443")
	if got := h.addresses(); !slices.Equal(got, []string{public + ":443"}) {
		t.Errorf("another site with a like name: judged %v", got)
	}
}

func TestABlockedNameThatCouldNeverMatchIsRejectedAtTheStart(t *testing.T) {
	for _, entry := range []string{"*.example.com", "https://example.com", "bücher.example", ""} {
		if _, err := newProxy(Options{BlockedSites: []string{entry}}); err == nil {
			t.Errorf("%q was accepted", entry)
		}
	}
}

func TestEverythingIsRefusedUntilEachHomeIsKnownAndThenItsAddressToo(t *testing.T) {
	const home = "198.41.0.4"
	f, dns := startDNS(t, map[string][]string{"site.example": {public}, "home.example": {home}})
	p, err := newProxy(Options{Resolvers: []string{dns}, BlockedHomes: []string{"home.example", "second.example"}})
	if err != nil {
		t.Fatal(err)
	}
	// lookHomes is stepped by hand, so no loop runs in the background.
	dial := func() error {
		conn, err := p.dial(context.Background(), "site.example:443")
		if conn != nil {
			_ = conn.Close()
		}
		return err
	}
	var judged []string
	p.log = log.New(io.Discard, "", 0)
	p.control = func(network, address string, c syscall.RawConn) error {
		judged = append(judged, address)
		if err := p.judge(network, address, c); err != nil {
			return err
		}
		return errStop
	}

	p.lookHomes(context.Background()) // second.example does not answer yet
	if err := dial(); !errors.Is(err, errRefused) || judged != nil {
		t.Fatalf("with a home unknown: %v, judged %v", err, judged)
	}

	f.set("second.example", "198.41.0.5")
	p.lookHomes(context.Background())
	if err := dial(); !errors.Is(err, errStop) {
		t.Fatalf("with every home known: %v", err)
	}
	for _, address := range []string{home + ":443", "198.41.0.5:80"} {
		if p.judge("tcp4", address, nil) == nil {
			t.Errorf("a home's address %s was allowed", address)
		}
	}

	f.set("home.example") // a later lookup fails
	p.lookHomes(context.Background())
	if p.judge("tcp4", home+":443", nil) == nil {
		t.Error("a failed lookup forgot the home")
	}
}

func TestABlockedHomesAddressIsRefusedWithoutALookup(t *testing.T) {
	const home = "198.41.0.4"
	_, dns := startDNS(t, map[string][]string{"back.example": {home}, "site.example": {public}})
	h := start(t, Options{Resolvers: []string{dns}, BlockedHomes: []string{home}})

	for _, authority := range []string{home + ":443", "back.example:443", "[::ffff:" + home + "]:443"} {
		if _, _, status := h.connect(t, authority); status != http.StatusForbidden {
			t.Errorf("%s: status %d", authority, status)
		}
	}
	// Anything else is open at once.
	h.connect(t, "site.example:443")
	if got := h.addresses(); !slices.Contains(got, public+":443") {
		t.Errorf("judged %v", got)
	}
}

func TestAPrivateAnswerForAHomeKeepsTheWayShutAndSaysSoOnce(t *testing.T) {
	const home = "198.41.0.4"
	f, dns := startDNS(t, map[string][]string{"home.example": {"10.11.12.13"}})
	p, err := newProxy(Options{Resolvers: []string{dns}, BlockedHomes: []string{"home.example"}})
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	p.log = log.New(logs, "", 0)

	p.lookHomes(context.Background())
	p.lookHomes(context.Background())
	if p.homesKnown() {
		t.Error("a private answer counted as the home's address")
	}
	if got := logs.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "private") {
		t.Errorf("logged %q", got)
	}

	f.set("home.example", "10.11.12.13 "+home)
	p.lookHomes(context.Background())
	if !p.homesKnown() || p.judge("tcp4", home+":443", nil) == nil {
		t.Error("the public one of two answers was not blocked")
	}
}

func TestTheStartSaysWhenNoHomeIsBlocked(t *testing.T) {
	for name, c := range map[string]struct {
		homes []string
		said  bool
	}{
		"nothing set": {nil, true},
		"an address":  {[]string{"198.41.0.4"}, false},
	} {
		h := start(t, Options{BlockedHomes: c.homes})
		h.connect(t, "10.11.12.13:443") // once it answers, it has started
		if got := h.logs.String(); strings.Contains(got, "not blocked") != c.said {
			t.Errorf("%s: logged %q", name, got)
		}
	}
}

func TestTheNextResolverIsAskedWhenOneDoesNotAnswer(t *testing.T) {
	gone, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := gone.LocalAddr().String()
	_ = gone.Close()
	_, dns := startDNS(t, map[string][]string{"site.example": {public}})
	h := start(t, Options{Resolvers: []string{dead, dns}})

	h.connect(t, "site.example:443")

	if got := h.addresses(); !slices.Equal(got, []string{public + ":443"}) {
		t.Errorf("judged %v", got)
	}
}

func TestARefusalIsCountedAndNamesNoSite(t *testing.T) {
	// The home keeps the start from having anything to say.
	h := start(t, Options{BlockedSites: []string{"secret.example"}, BlockedHomes: []string{"198.41.0.4"}})

	status, body := h.get(t, "http://secret.example/path")
	h.connect(t, "secret.example:443")

	if status != http.StatusForbidden || strings.TrimSpace(body) != Refused {
		t.Errorf("status %d, body %q", status, body)
	}
	if got := h.logs.String(); got != "" {
		t.Errorf("a line for each request: %q", got)
	}
}

func TestTheCountOfRefusalsIsWrittenOnlyWhenItGrew(t *testing.T) {
	const tick = 10 * time.Millisecond
	h := start(t, Options{BlockedSites: []string{"secret.example"}}, func(p *proxy) { p.countEvery = tick })

	h.get(t, "http://secret.example/")
	h.get(t, "http://secret.example/")
	for end := time.Now().Add(20 * time.Second); !strings.Contains(h.logs.String(), "refused 2 "); time.Sleep(tick) {
		if time.Now().After(end) {
			t.Fatalf("no count: %q", h.logs.String())
		}
	}
	// Time for more ticks, with nothing new to say.
	time.Sleep(5 * tick)

	if got := h.logs.String(); strings.Count(got, "refused 2 ") != 1 || strings.Contains(got, "secret") {
		t.Errorf("log %q", got)
	}
}

func TestASiteThatAnswersTooMuchWritesNoLogLine(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	left := make(chan struct{})
	go func() {
		defer close(left)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
			return
		}
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\nunasked secret.example")
		// A line, if any, is written before the proxy hangs up.
		_, _ = io.Copy(io.Discard, c)
	}()
	// The standard library writes to the default logger.
	var std lockedBuffer
	before := log.Writer()
	log.SetOutput(&std)
	t.Cleanup(func() { log.SetOutput(before) })
	h := start(t, Options{Map: map[string]string{"site.example": ln.Addr().String()}})

	h.get(t, "http://site.example/")
	<-left

	if got := std.String(); got != "" {
		t.Errorf("the default log holds %q", got)
	}
}

// echoTunnel opens a tunnel to a site on this machine and gives both ends.
func echoTunnel(t *testing.T) (h *harness, client net.Conn, r *bufio.Reader, site net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	h = start(t, Options{Map: map[string]string{"site.example": ln.Addr().String()}})
	client, r, status := h.connect(t, "site.example:443")
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	site, err = ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Close() })
	_ = site.SetDeadline(time.Now().Add(20 * time.Second))

	buf := make([]byte, 4)
	_, _ = io.WriteString(client, "ping")
	if _, err := io.ReadFull(site, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("site got %q, %v", buf, err)
	}
	_, _ = io.WriteString(site, "pong")
	if _, err := io.ReadFull(r, buf); err != nil || string(buf) != "pong" {
		t.Fatalf("client got %q, %v", buf, err)
	}
	return h, client, r, site
}

func closed(t *testing.T, what string, r io.Reader) {
	t.Helper()
	var timeout net.Error
	if _, err := r.Read(make([]byte, 1)); err == nil || (errors.As(err, &timeout) && timeout.Timeout()) {
		t.Errorf("%s was left open: %v", what, err)
	}
}

func TestATunnelClosesBothSidesWhenEitherEnds(t *testing.T) {
	t.Run("the client leaves", func(t *testing.T) {
		_, client, _, site := echoTunnel(t)
		_ = client.Close()
		closed(t, "the site's side", site)
	})
	t.Run("the site leaves", func(t *testing.T) {
		_, _, r, site := echoTunnel(t)
		_ = site.Close()
		closed(t, "the client's side", r)
	})
	t.Run("the proxy stops", func(t *testing.T) {
		h, _, r, site := echoTunnel(t)
		h.stop()
		closed(t, "the site's side", site)
		closed(t, "the client's side", r)
	})
}

func TestAClientThatSendsNothingIsDropped(t *testing.T) {
	h := start(t, Options{}, func(p *proxy) { p.headerTimeout = 100 * time.Millisecond })
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))

	closed(t, "the silent connection", c)
}
