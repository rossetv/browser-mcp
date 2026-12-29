package main

// The self-test's phone: a headless Chrome on this machine that opens the link
// as the person's phone would, and touches the page.

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"browser-mcp/internal/cdp"
)

const (
	phoneW, phoneH = 390, 713
	macChrome      = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	// The page's width in the browser, and Chrome's bars above it.
	remoteW, remoteBars = 500, 87
	// The containers try.sh starts.
	sampleLogs = "browser-mcp-bare-egress-1"
	gateLogs   = "browser-mcp-bare-gate-1"
	browserRun = "browser-mcp-bare-browser-1"
)

type phone struct {
	ctx   context.Context
	s     *cdp.Session
	shots string
}

func phoneTest(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("phone", flag.ContinueOnError)
	link := flags.String("link", "", "the link try.sh made")
	shots := flags.String("shots", "", "a folder for pictures of the phone's page")
	look := flags.Bool("look", false, "only look at the first page, and type nothing")
	if err := flags.Parse(args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()

	profile, err := os.MkdirTemp("", "bare-phone-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(profile) }()
	chrome := exec.Command(macChrome, "--headless=new", "--remote-debugging-port=0", "--user-data-dir="+profile,
		"--no-first-run", "--disable-features=MacAppCodeSignClone")
	if err := chrome.Start(); err != nil {
		return err
	}
	defer func() { _ = chrome.Process.Kill(); _ = chrome.Wait() }()

	var endpoint string
	err = eventually(ctx, "the phone's Chrome", 30*time.Second, func() (bool, error) {
		b, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort"))
		port, path, ok := strings.Cut(strings.TrimSpace(string(b)), "\n")
		endpoint = "ws://127.0.0.1:" + port + path
		return err == nil && ok, nil
	})
	if err != nil {
		return err
	}
	conn, err := cdp.Dial(ctx, endpoint, cdp.Options{})
	if err != nil {
		return err
	}
	defer conn.Close()
	target, err := conn.Browser().CreateTarget(ctx, "about:blank", "", false)
	if err != nil {
		return err
	}
	s, err := conn.Session(ctx, target)
	if err != nil {
		return err
	}
	p := &phone{ctx: ctx, s: s, shots: *shots}
	for _, call := range []struct {
		method string
		params any
	}{
		{"Page.enable", nil},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": phoneW, "height": phoneH, "deviceScaleFactor": 3, "mobile": true}},
		{"Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true}},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `// Kept in the DOM: our calls run in a world that cannot see the page's variables.
const note = s => document.documentElement.setAttribute('data-errors', (document.documentElement.getAttribute('data-errors') || '') + s + '; ')
addEventListener('securitypolicyviolation', e => note('policy: ' + e.violatedDirective))
addEventListener('error', e => note(e.message))
addEventListener('unhandledrejection', e => note(e.reason))`}},
	} {
		if err := s.Call(ctx, call.method, call.params, nil); err != nil {
			return err
		}
	}
	if !*look {
		if err := p.strangers(*link); err != nil {
			return err
		}
	}
	local, stop, err := plain(*link)
	if err != nil {
		return err
	}
	defer stop()
	if *look {
		return p.look(local)
	}
	return p.run(*link, local)
}

func (p *phone) open(link string) (time.Duration, error) {
	began := time.Now()
	if err := p.s.Navigate(p.ctx, link); err != nil {
		return 0, err
	}
	err := p.wait("the page to be live", `return document.querySelector('#who')?.textContent === "Live. Claude can't see this."`)
	if err != nil {
		return 0, err
	}
	// The screen has been set and drawn once the picture has the size asked for.
	return time.Since(began), p.wait("the picture", `const c = document.querySelector('#picture canvas:last-of-type') || document.querySelector('#picture > div canvas')
		return !!c && c.width === 1000 && c.height > 300 && c.getContext('2d').getImageData(500, 100, 1, 1).data[3] === 255`)
}

func (p *phone) look(link string) error {
	took, err := p.open(link)
	if err != nil {
		p.picture("first-page-failed")
		return err
	}
	fmt.Printf("phone: live %.1f s after opening the link\n", took.Seconds())
	// A real site goes on drawing for a while.
	select {
	case <-time.After(20 * time.Second):
	case <-p.ctx.Done():
		return p.ctx.Err()
	}
	var address string
	if err := p.eval(&address, `return document.querySelector('#address').textContent`); err != nil {
		return err
	}
	fmt.Println("phone: the address shown is", address)
	p.picture("first-page")
	return p.noErrors()
}

// strangers checks, before the phone opens it, what others on the Wi-Fi get.
func (p *phone) strangers(link string) error {
	base, _, _ := strings.Cut(link, "/k/")
	for _, path := range []string{"/", "/ws", "/rfb", "/static/app.js", "/k/0000"} {
		status, err := get(p.ctx, base+path, nil)
		if err != nil {
			return err
		}
		if status != http.StatusNotFound {
			return fmt.Errorf("a stranger got %d for %s", status, path)
		}
	}
	fmt.Println("ok   a stranger gets 404")
	return nil
}

func get(ctx context.Context, url string, header http.Header) (int, error) {
	client := &http.Client{
		// The certificate is this run's own.
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, //nolint:gosec
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header = header
	if req.Header == nil {
		req.Header = http.Header{}
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	_ = res.Body.Close()
	return res.StatusCode, nil
}

func (p *phone) run(link, local string) error {
	took, err := p.open(local)
	if err != nil {
		p.picture("open-failed")
		return err
	}
	fmt.Printf("ok   the phone is live %.1f s after opening the link\n", took.Seconds())
	status, err := get(p.ctx, link, nil)
	if err != nil {
		return err
	}
	if status != http.StatusNotFound {
		return fmt.Errorf("the link worked a second time: %d", status)
	}
	fmt.Println("ok   the link works once")

	// The screen really changed to the phone's shape, and Chrome's window with it.
	var screen struct{ W, H, Box, BoxW float64 }
	if err := p.eval(&screen, `const c = document.querySelector('#picture > div canvas'), s = document.querySelector('#stream')
		// The box hello sent was the one before any strip was shown.
		const strips = [...document.querySelectorAll('.strip')].reduce((h, el) => h + el.offsetHeight, 0)
		return { W: c.width, H: c.height, Box: s.clientHeight + strips, BoxW: s.clientWidth }`); err != nil {
		return err
	}
	want := int(remoteW*screen.Box/screen.BoxW + 0.5)
	height := int(screen.H)/2 - remoteBars
	if height < want-4 || height > want+4 {
		return fmt.Errorf("the screen is %v x %v, a page %d high, and about %d was asked", screen.W, screen.H, height, want)
	}
	if err := p.logged("the page in Chrome to fill the screen", sampleLogs, fmt.Sprintf("sample: height %d ", height), 1); err != nil {
		return err
	}
	fmt.Printf("ok   the screen is %v x %v, and the page in it 500 x %d\n", screen.W, screen.H, height)

	if err := p.tapRemote(250, 128); err != nil {
		return err
	}
	if err := p.wait("the keyboard to open", `return document.activeElement?.classList.contains('typing')`); err != nil {
		p.picture("keyboard-failed")
		return err
	}
	fmt.Println("ok   a tap on the field opens the keyboard")
	for _, r := range "aZ@é қ" {
		if err := p.s.InsertText(p.ctx, string(r)); err != nil {
			return err
		}
		if err := p.pause(150 * time.Millisecond); err != nil {
			return err
		}
	}
	if err := p.pause(time.Second); err != nil {
		return err
	}
	p.picture("sign-in")
	for _, kind := range []string{"keyDown", "keyUp"} {
		e := cdp.KeyEvent{Type: kind, Key: "Enter", Code: "Enter", KeyCode: 13}
		if err := p.s.DispatchKeyEvent(p.ctx, e); err != nil {
			return err
		}
	}
	if err := p.logged("the typed text to arrive", sampleLogs, `sample: signed in as "aZ@é қ"`, 1); err != nil {
		p.picture("typing-failed")
		return err
	}
	fmt.Println(`ok   typed aZ@é қ and it arrived as typed`)
	signedIn := time.Now()

	// From a tap to the picture changing.
	if err := p.pause(1500 * time.Millisecond); err != nil {
		return err
	}
	var quickest, slowest time.Duration
	for i := range 4 {
		took, err := p.mapTap(i%2 == 0)
		if err != nil {
			return err
		}
		if i == 0 || took < quickest {
			quickest = took
		}
		slowest = max(slowest, took)
		if err := p.pause(500 * time.Millisecond); err != nil {
			return err
		}
	}
	fmt.Printf("ok   a tap shows in the picture after %d to %d ms\n", quickest.Milliseconds(), slowest.Milliseconds())

	if err := p.swipe(); err != nil {
		return err
	}
	if err := p.logged("the page to scroll", sampleLogs, "scrolled ", 1); err != nil {
		return err
	}
	if err := p.scrolled(); err != nil {
		return err
	}
	fmt.Println("ok   a swipe scrolls the page, and back")

	if err := p.tapRemote(250, 368); err != nil {
		return err
	}
	if err := p.wait("the pop-up's address and its strip", `// The page cuts the front of a long name.
		const at = document.querySelector('#address').textContent
		return at !== 'harbourstays.example' && at.endsWith('harbourstays.example') && !document.querySelector('#second').hidden`); err != nil {
		p.picture("popup-failed")
		return err
	}
	if err := p.pause(time.Second); err != nil {
		return err
	}
	p.picture("second-window")
	if err := p.tap("#close"); err != nil {
		return err
	}
	if err := p.wait("the first page again", `return document.querySelector('#address').textContent === 'harbourstays.example' && document.querySelector('#second').hidden`); err != nil {
		p.picture("close-failed")
		return err
	}
	fmt.Println("ok   the address follows a second window, and Close it closes it")
	if err := p.pause(time.Second); err != nil {
		return err
	}
	p.picture("signed-in")

	// try.sh opens the next site to sign in to this way.
	for _, step := range []struct{ url, shows string }{
		{"http://" + sampleAccount + "/", "return document.querySelector('#address').textContent !== 'harbourstays.example'"},
		{"http://" + sampleSite + "/", "return document.querySelector('#address').textContent === 'harbourstays.example'"},
	} {
		if out, err := exec.CommandContext(p.ctx, "docker", "exec", gateLogs, "bare", "open", step.url).CombinedOutput(); err != nil {
			return fmt.Errorf("bare open: %w: %s", err, out)
		}
		if err := p.wait("another page to be opened", step.shows); err != nil {
			return err
		}
	}
	fmt.Println("ok   another site can be opened on the phone")

	visits, err := count(p.ctx, sampleLogs, "sample: visit signed in")
	if err != nil {
		return err
	}
	if err := p.tap("#give"); err != nil {
		return err
	}
	if err := p.wait("the handed-back page", `return !document.querySelector('#back').hidden`); err != nil {
		return err
	}
	p.picture("handed-back")
	if err := p.logged("Claude to attach and reload", gateLogs, "bare: attached and reloaded", 1); err != nil {
		return err
	}
	if err := p.logged("the reload to be signed in", sampleLogs, "sample: visit signed in", visits+1); err != nil {
		return err
	}
	fmt.Println("ok   given back: Claude attached, reloaded, and the site is still signed in")

	// A browser that is stopped a little after a sign-in keeps it.
	if err := p.pause(time.Until(signedIn.Add(5 * time.Second))); err != nil {
		return err
	}
	visits, err = count(p.ctx, sampleLogs, "sample: visit signed in")
	if err != nil {
		return err
	}
	for _, verb := range []string{"stop", "start"} {
		if out, err := exec.CommandContext(p.ctx, "docker", verb, browserRun).CombinedOutput(); err != nil {
			return fmt.Errorf("docker %s: %w: %s", verb, err, out)
		}
	}
	if err := p.logged("the restored page to be signed in", sampleLogs, "sample: visit signed in", visits+1); err != nil {
		return err
	}
	fmt.Println("ok   the sign-in lasts a restart of the browser")
	// The cookie still opens the page, and takes control again.
	base, _, _ := strings.Cut(local, "/k/")
	if _, err = p.open(base + "/"); err != nil {
		p.picture("reload-failed")
		return err
	}
	if err := p.pause(2 * time.Second); err != nil {
		return err
	}
	p.picture("after-restart")
	fmt.Println("ok   the phone's page reloads and has control again")
	return p.noErrors()
}

// plain puts the link behind plain HTTP on this machine. The headless Chrome here
// never finishes checking a certificate it does not know, so the TLS end is Go's.
// Chrome counts http://127.0.0.1 as secure, so the cookie and sockets work alike.
func plain(link string) (local string, stop func(), err error) {
	target, err := url.Parse(link)
	if err != nil {
		return "", nil, err
	}
	origin := target.Scheme + "://" + target.Host
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(&url.URL{Scheme: target.Scheme, Host: target.Host})
			if r.In.Header.Get("Origin") != "" {
				r.Out.Header.Set("Origin", origin)
			}
		},
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, //nolint:gosec
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	return "http://" + listener.Addr().String() + target.Path, func() { _ = server.Close() }, nil
}

func (p *phone) noErrors() error {
	var errs string
	if err := p.eval(&errs, `return document.documentElement.getAttribute('data-errors') || ''`); err != nil {
		return err
	}
	if errs != "" {
		return fmt.Errorf("the phone's page reported: %s", errs)
	}
	return nil
}

// eval runs the body of a function of ours in the phone's page.
func (p *phone) eval(result any, body string, args ...any) error {
	doc, err := p.s.GetDocument(p.ctx)
	if err != nil {
		return err
	}
	id, err := p.s.ResolveNode(p.ctx, doc.BackendNodeID)
	if err != nil {
		return err
	}
	return p.s.CallFunctionOn(p.ctx, id, "function(...args) {"+body+"}", result, args...)
}

func (p *phone) wait(what, body string) error {
	return eventually(p.ctx, what, 40*time.Second, func() (bool, error) {
		var ok bool
		// The document changes under us while a page loads.
		err := p.eval(&ok, body)
		return err == nil && ok, nil
	})
}

func eventually(ctx context.Context, what string, limit time.Duration, probe func() (bool, error)) error {
	end := time.Now().Add(limit)
	for {
		ok, err := probe()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(end) || ctx.Err() != nil {
			return errors.New("waited in vain for " + what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (p *phone) pause(d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-p.ctx.Done():
		return p.ctx.Err()
	}
}

func count(ctx context.Context, container, text string) (int, error) {
	out, err := exec.CommandContext(ctx, "docker", "logs", container).CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("docker logs: %w", err)
	}
	return strings.Count(string(out), text), nil
}

func (p *phone) logged(what, container, text string, times int) error {
	return eventually(p.ctx, what, 40*time.Second, func() (bool, error) {
		n, err := count(p.ctx, container, text)
		return n >= times, err
	})
}

func (p *phone) touch(kind string, points ...map[string]float64) error {
	if points == nil {
		points = []map[string]float64{}
	}
	return p.s.Call(p.ctx, "Input.dispatchTouchEvent", map[string]any{"type": kind, "touchPoints": points}, nil)
}

func (p *phone) tapAt(x, y float64) error {
	if err := p.touch("touchStart", map[string]float64{"x": x, "y": y}); err != nil {
		return err
	}
	return p.touch("touchEnd")
}

func (p *phone) tap(selector string) error {
	var at struct{ X, Y float64 }
	err := p.eval(&at, `const r = document.querySelector(args[0]).getBoundingClientRect()
		return { X: r.x + r.width / 2, Y: r.y + r.height / 2 }`, selector)
	if err != nil {
		return err
	}
	return p.tapAt(at.X, at.Y)
}

// onPhone is where a point of the browser's page is on the phone's.
func (p *phone) onPhone(x, y float64) (float64, float64, error) {
	var box struct{ X, Y, W float64 }
	err := p.eval(&box, `const r = document.querySelector('#stream').getBoundingClientRect()
		return { X: r.x, Y: r.y, W: r.width }`)
	k := box.W / remoteW
	return box.X + x*k, box.Y + y*k, err
}

func (p *phone) tapRemote(x, y float64) error {
	px, py, err := p.onPhone(x, y)
	if err != nil {
		return err
	}
	return p.tapAt(px, py)
}

// mapTap presses the sample page's map button and gives how long the picture took to show it.
func (p *phone) mapTap(dark bool) (time.Duration, error) {
	px, py, err := p.onPhone(250, 288)
	if err != nil {
		return 0, err
	}
	began := time.Now()
	if err := p.tapAt(px, py); err != nil {
		return 0, err
	}
	for time.Since(began) < 10*time.Second {
		var red float64
		if err := p.eval(&red, `const c = document.querySelector('#picture > div canvas')
			return c.getContext('2d').getImageData(900, (560 + 87) * 2 - 100, 1, 1).data[0]`); err != nil {
			return 0, err
		}
		if (red < 60) == dark {
			return time.Since(began), nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.picture("tap-failed")
	return 0, errors.New("a tap did not show in the picture")
}

// swipe drags the picture up, as a finger scrolling down the page does.
func (p *phone) swipe() error {
	x, y, err := p.onPhone(250, 600)
	if err != nil {
		return err
	}
	if err := p.touch("touchStart", map[string]float64{"x": x, "y": y}); err != nil {
		return err
	}
	for i := range 8 {
		if err := p.touch("touchMove", map[string]float64{"x": x, "y": y - float64(30*(i+1))}); err != nil {
			return err
		}
		time.Sleep(30 * time.Millisecond)
	}
	return p.touch("touchEnd")
}

// scrolled waits for the page to come to rest, then puts it back at its top.
func (p *phone) scrolled() error {
	if err := p.pause(1500 * time.Millisecond); err != nil {
		return err
	}
	x, y, err := p.onPhone(250, 200)
	if err != nil {
		return err
	}
	for range 3 {
		if err := p.touch("touchStart", map[string]float64{"x": x, "y": y}); err != nil {
			return err
		}
		for i := range 8 {
			if err := p.touch("touchMove", map[string]float64{"x": x, "y": y + float64(40*(i+1))}); err != nil {
				return err
			}
			time.Sleep(30 * time.Millisecond)
		}
		if err := p.touch("touchEnd"); err != nil {
			return err
		}
		if err := p.pause(1500 * time.Millisecond); err != nil {
			return err
		}
	}
	return eventually(p.ctx, "the page back at its top", 10*time.Second, func() (bool, error) {
		out, err := exec.CommandContext(p.ctx, "docker", "logs", sampleLogs).CombinedOutput()
		if err != nil {
			return false, err
		}
		lines := strings.Split(string(out), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if _, y, ok := strings.Cut(lines[i], " scrolled "); ok {
				n, err := strconv.Atoi(y)
				return err == nil && n == 0, nil
			}
		}
		return false, nil
	})
}

// picture saves what the phone's screen shows, when a folder was given.
func (p *phone) picture(name string) {
	if p.shots == "" {
		return
	}
	jpeg, err := p.s.CaptureJPEG(p.ctx, 85, nil)
	if err == nil {
		err = os.WriteFile(filepath.Join(p.shots, name+".jpg"), jpeg, 0o600)
	}
	if err != nil {
		fmt.Println("phone: no picture:", err)
	}
}
