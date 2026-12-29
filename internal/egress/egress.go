// Package egress is the browser's only way out: an HTTP proxy that reaches the public web over
// IPv4 and nothing else.
package egress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Port is where Run listens.
const Port = "3128"

const (
	refusal    = "The browser may not open this address."
	homesEvery = 5 * time.Minute
	homesRetry = 5 * time.Second // while a home has never been looked up
	countEvery = time.Minute
)

// Options says what the proxy refuses, and where it looks names up.
type Options struct {
	// Resolvers are DNS servers, as "address" or "address:port", tried in order.
	// Empty means 1.1.1.1, then 1.0.0.1.
	Resolvers []string
	// BlockedSites are names that are refused together with their sub-domains.
	BlockedSites []string
	// BlockedHomes are names whose addresses are refused, and addresses or prefixes as
	// HomeAddress reads them.
	BlockedHomes []string
	// Map sends a made-up name, in lower case, to a test "host:port", unjudged.
	// It is for tests and the sample site: no setting may ever fill it.
	Map map[string]string
}

var refusedRanges = func() (ranges []netip.Prefix) {
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24",
		"224.0.0.0/3", // multicast and everything reserved above it
	} {
		ranges = append(ranges, netip.MustParsePrefix(s))
	}
	return ranges
}()

// NeverHome says that no site sees a home at this address, and that it is not connected to in any
// case: it is private, or otherwise not the public internet's.
func NeverHome(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.Is4() {
		return slices.ContainsFunc(refusedRanges, func(r netip.Prefix) bool { return r.Contains(ip) })
	}
	return !ip.IsGlobalUnicast() || ip.IsPrivate()
}

// HomeAddress reads a blocked home written as an IPv4 or IPv6 address, or as an IPv6 prefix.
func HomeAddress(s string) (netip.Prefix, bool) {
	if ip, err := netip.ParseAddr(s); err == nil && ip.Zone() == "" {
		ip = ip.Unmap()
		return netip.PrefixFrom(ip, ip.BitLen()), true
	}
	prefix, err := netip.ParsePrefix(s)
	if err != nil || !prefix.Addr().Is6() || prefix.Addr().Is4In6() {
		return netip.Prefix{}, false
	}
	return prefix.Masked(), true
}

var errRefused = errors.New("refused")

type proxy struct {
	resolvers []*net.Resolver
	sites     []string
	homes     []string // the names to look up
	addresses []netip.Addr
	mapped    map[string]string
	problem   string // what was last logged about the homes

	mu    sync.RWMutex
	known map[string][]netip.Addr // a home's addresses, once it has been looked up

	refusals atomic.Int64
	log      *log.Logger
	control  func(network, address string, c syscall.RawConn) error
	// how often the refusals are counted in the log: a line for each would let a page fill the disk
	countEvery time.Duration
	// how long a client has to send its request
	headerTimeout time.Duration
}

// Run serves the proxy on Port until ctx ends.
func Run(ctx context.Context, o Options) error {
	ln, err := net.Listen("tcp", ":"+Port)
	if err != nil {
		return err
	}
	return Serve(ctx, ln, o)
}

// Serve is Run on a listener of the caller's, which it closes.
func Serve(ctx context.Context, ln net.Listener, o Options) error {
	p, err := newProxy(o)
	if err != nil {
		_ = ln.Close()
		return err
	}
	return p.serve(ctx, ln)
}

// Check is the healthcheck: it fails unless the proxy on this machine is listening.
func Check(ctx context.Context) error {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", "127.0.0.1:"+Port)
	if err != nil {
		return err
	}
	return c.Close()
}

func newProxy(o Options) (*proxy, error) {
	p := &proxy{
		mapped:        o.Map,
		known:         map[string][]netip.Addr{},
		log:           log.Default(),
		countEvery:    countEvery,
		headerTimeout: 10 * time.Second,
	}
	p.control = p.judge

	servers := o.Resolvers
	if len(servers) == 0 {
		servers = []string{"1.1.1.1", "1.0.0.1"}
	}
	for _, server := range servers {
		if _, _, err := net.SplitHostPort(server); err != nil {
			server = net.JoinHostPort(server, "53")
		}
		p.resolvers = append(p.resolvers, &net.Resolver{
			PreferGo: true,
			// The address Go offers is the system's resolver, which knows the other containers.
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, server)
			},
		})
	}

	var homes []string
	for _, entry := range o.BlockedHomes {
		address, ok := HomeAddress(strings.TrimSpace(entry))
		switch {
		case !ok:
			homes = append(homes, entry)
		case address.Addr().Is4():
			p.addresses = append(p.addresses, address.Addr())
		}
		// An IPv6 one needs nothing kept: no IPv6 address is ever connected to.
	}
	for _, list := range []struct {
		from []string
		to   *[]string
	}{{o.BlockedSites, &p.sites}, {homes, &p.homes}} {
		for _, entry := range list.from {
			name, ok := normalise(strings.TrimSpace(entry))
			if !ok {
				return nil, fmt.Errorf("blocked name %q: write a bare host name, in punycode if it is not ASCII", entry)
			}
			*list.to = append(*list.to, name)
		}
	}
	return p, nil
}

// normalise gives the one spelling a name is compared and looked up by. It refuses whatever is not
// a plain ASCII name or IPv4 address, which leaves out every way of writing an IPv6 address.
func normalise(host string) (string, bool) {
	host = strings.TrimRight(strings.ToLower(host), ".")
	odd := strings.IndexFunc(host, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '.' && r != '_'
	})
	return host, host != "" && odd < 0
}

func (p *proxy) serve(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	transport := &http.Transport{
		DialContext:        func(ctx context.Context, _, address string) (net.Conn, error) { return p.dial(ctx, address) },
		DisableCompression: true,
		// On a connection kept open, the standard library logs whatever a site sends unasked.
		DisableKeepAlives: true,
	}

	server := &http.Server{
		Handler:           p.handler(transport),
		ReadHeaderTimeout: p.headerTimeout,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	if len(p.homes) == 0 && len(p.addresses) == 0 {
		p.log.Print("egress: the home's own public address is not blocked: if this server is at home, set BROWSER_MCP_BLOCKED_HOMES")
	}
	go p.watchHomes(ctx)
	go p.countRefusals(ctx)
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()

	if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (p *proxy) handler(transport http.RoundTripper) http.Handler {
	// The default error logs name the site that failed.
	quiet := log.New(io.Discard, "", 0)
	forward := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.Host = r.In.URL.Host
			r.Out.URL.RawQuery = r.In.URL.RawQuery
		},
		Transport:     transport,
		FlushInterval: -1,
		ErrorLog:      quiet,
		ErrorHandler:  func(w http.ResponseWriter, _ *http.Request, err error) { p.fail(w, err) },
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodConnect:
			p.tunnel(w, r)
		case r.URL.Scheme == "http" && r.URL.Host != "":
			forward.ServeHTTP(w, r)
		default:
			p.fail(w, errRefused)
		}
	})
}

func (p *proxy) fail(w http.ResponseWriter, err error) {
	if !errors.Is(err, errRefused) {
		http.Error(w, "The address could not be reached.", http.StatusBadGateway)
		return
	}
	p.refusals.Add(1)
	http.Error(w, refusal, http.StatusForbidden)
}

func (p *proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	up, err := p.dial(r.Context(), r.Host)
	if err != nil {
		p.fail(w, err)
		return
	}
	defer func() { _ = up.Close() }()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		p.fail(w, err)
		return
	}
	closeBoth := func() {
		_ = client.Close()
		_ = up.Close()
	}
	defer closeBoth()
	stop := context.AfterFunc(r.Context(), closeBoth)
	defer stop()

	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer closeBoth()
		// The buffer holds what the client sent along with its CONNECT.
		_, _ = io.Copy(up, buffered)
	}()
	_, _ = io.Copy(client, up)
	closeBoth()
	<-done
}

// dial is the one place a connection to a site is made.
func (p *proxy) dial(ctx context.Context, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || (port != "80" && port != "443") {
		return nil, errRefused
	}
	name, ok := normalise(host)
	if !ok || p.blockedSite(name) || !p.homesKnown() {
		return nil, errRefused
	}
	dialer := net.Dialer{Timeout: 10 * time.Second}
	if to, ok := p.mapped[name]; ok {
		return dialer.DialContext(ctx, "tcp", to)
	}
	var addresses []netip.Addr
	if ip, err := netip.ParseAddr(name); err == nil {
		addresses = []netip.Addr{ip}
	} else if addresses, err = p.lookup(ctx, name); err != nil {
		return nil, err
	}
	// Judged here, on the address about to be connected to, whatever was looked up.
	dialer.Control = p.control
	for _, ip := range addresses {
		var conn net.Conn
		conn, err = dialer.DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, err
}

func (p *proxy) judge(_, address string, _ syscall.RawConn) error {
	target, err := netip.ParseAddrPort(address)
	ip := target.Addr()
	if err != nil || !ip.Is4() {
		return errRefused
	}
	if NeverHome(ip) || slices.Contains(p.addresses, ip) {
		return errRefused
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, home := range p.known {
		if slices.Contains(home, ip) {
			return errRefused
		}
	}
	return nil
}

func (p *proxy) blockedSite(name string) bool {
	return slices.ContainsFunc(p.sites, func(site string) bool {
		return name == site || strings.HasSuffix(name, "."+site)
	})
}

// lookup asks each resolver in turn for a name's IPv4 addresses, until one answers.
func (p *proxy) lookup(ctx context.Context, name string) (addresses []netip.Addr, err error) {
	for _, resolver := range p.resolvers {
		one, cancel := context.WithTimeout(ctx, 5*time.Second)
		// The final dot keeps the machine's search domains out.
		addresses, err = resolver.LookupNetIP(one, "ip4", name+".")
		cancel()
		var dns *net.DNSError
		if err == nil || (errors.As(err, &dns) && dns.IsNotFound) {
			break
		}
	}
	for i := range addresses {
		addresses[i] = addresses[i].Unmap()
	}
	return addresses, err
}

// lookHomes looks every blocked home up once. One that fails keeps what it had, and an answer that
// is not a public address is a failure: a DNS server at home gives the address inside.
func (p *proxy) lookHomes(ctx context.Context) {
	failed, private := 0, 0
	for _, home := range p.homes {
		addresses, err := p.lookup(ctx, home)
		if err != nil {
			failed++
			continue
		}
		if addresses = slices.DeleteFunc(addresses, NeverHome); len(addresses) == 0 {
			private++
			continue
		}
		p.mu.Lock()
		p.known[home] = addresses
		p.mu.Unlock()
	}
	var problems []string
	if failed > 0 {
		problems = append(problems, fmt.Sprintf("%d of %d blocked homes could not be looked up", failed, len(p.homes)))
	}
	if private > 0 {
		problems = append(problems, fmt.Sprintf("%d of %d blocked homes gave only a private address, not the one sites see: "+
			"set the address itself, or a BROWSER_MCP_RESOLVER that gives it", private, len(p.homes)))
	}
	// Said when it changes, not at every look.
	if problem := strings.Join(problems, "; "); problem != p.problem && ctx.Err() == nil {
		p.problem = problem
		if problem != "" {
			p.log.Print("egress: " + problem)
		}
	}
}

func (p *proxy) homesKnown() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return !slices.ContainsFunc(p.homes, func(home string) bool {
		_, ok := p.known[home]
		return !ok
	})
}

func (p *proxy) watchHomes(ctx context.Context) {
	if len(p.homes) == 0 {
		return
	}
	for {
		p.lookHomes(ctx)
		wait := homesEvery
		if !p.homesKnown() {
			wait = homesRetry
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (p *proxy) countRefusals(ctx context.Context) {
	told := int64(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(p.countEvery):
		}
		if n := p.refusals.Load(); n > told {
			p.log.Printf("egress: refused %d requests so far", n)
			told = n
		}
	}
}
