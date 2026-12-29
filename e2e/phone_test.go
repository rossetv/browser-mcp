//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"browser-mcp/internal/cdp"
)

// The phone's screen, less its own bars.
const phoneWidth, phoneHeight = 390, 713

var phoneConn *cdp.Conn

// startPhone runs one headless Chrome, which every phone page of the tests is a tab of.
func startPhone() (func(), error) {
	bin := ""
	for _, name := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"google-chrome", "google-chrome-stable", "chromium",
	} {
		if path, err := exec.LookPath(name); err == nil {
			bin = path
			break
		}
	}
	if bin == "" {
		return nil, exec.ErrNotFound
	}
	dir, err := os.MkdirTemp("", "e2e-phone-")
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, "--headless=new", "--remote-debugging-port=0", "--user-data-dir="+dir,
		"--no-first-run", "--no-default-browser-check", "--use-mock-keychain", "--password-store=basic",
		"--disable-background-networking", "--disable-component-update", "--disable-sync",
		"--disable-features=MacAppCodeSignClone", "--ignore-certificate-errors",
		"--host-resolver-rules=MAP browser.localhost 127.0.0.1, MAP * ~NOTFOUND, EXCLUDE 127.0.0.1", "about:blank")
	stderr, err := cmd.StderrPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	found := make(chan string, 1)
	go func() {
		lines := bufio.NewScanner(stderr)
		for lines.Scan() {
			if u, ok := strings.CutPrefix(lines.Text(), "DevTools listening on "); ok {
				found <- u
			}
		}
		_, _ = io.Copy(io.Discard, stderr)
	}()
	// The end of the output is no sign that it has gone: what Chrome started, such
	// as its updater, holds that open for minutes.
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	stop := func() {
		// Asked to close, Chrome takes its own temporary folder with it; a signal leaves it behind.
		if phoneConn != nil {
			c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = phoneConn.Browser().Call(c, "Browser.close", nil, nil)
			cancel()
			phoneConn.Close()
		}
		kill := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
		<-exited
		kill.Stop()
		// A helper process may still be writing as the browser leaves.
		for range 50 {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	select {
	case url := <-found:
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if phoneConn, err = cdp.Dial(ctx, url, cdp.Options{}); err != nil {
			stop()
			return nil, err
		}
		return stop, nil
	case <-time.After(30 * time.Second):
		stop()
		return nil, context.DeadlineExceeded
	}
}

// phone is one tab on the person's phone, showing their page.
type phone struct {
	t *testing.T
	s *cdp.Session
	// id is the tab's target.
	id string
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return c
}

func openPhone(t *testing.T, address string) *phone {
	t.Helper()
	return openPhoneIn(t, "", address)
}

// openPhoneIn opens a tab in a browser context of its own cookies, or the usual one for "".
func openPhoneIn(t *testing.T, browserContext, address string) *phone {
	t.Helper()
	browser := phoneConn.Browser()
	// A context of its own needs a window of its own.
	id, err := browser.CreateTarget(ctx(t), "about:blank", browserContext, browserContext != "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := phoneConn.Session(ctx(t), id)
	if err != nil {
		t.Fatal(err)
	}
	p := &phone{t, s, id}
	t.Cleanup(p.close)
	p.check(s.PageEnable(ctx(t)))
	p.check(s.Call(ctx(t), "Emulation.setDeviceMetricsOverride",
		map[string]any{"width": phoneWidth, "height": phoneHeight, "deviceScaleFactor": 2, "mobile": true}, nil))
	grant := map[string]any{"permissions": []string{"clipboardReadWrite", "clipboardSanitizedWrite"}, "origin": site}
	if browserContext != "" {
		grant["browserContextId"] = browserContext
	}
	p.check(browser.Call(ctx(t), "Browser.grantPermissions", grant, nil))
	p.goTo(address)
	return p
}

func (p *phone) goTo(address string) {
	p.t.Helper()
	p.check(p.s.Navigate(ctx(p.t), address))
}

func (p *phone) close() { _ = phoneConn.Browser().CloseTarget(context.Background(), p.id) }

func (p *phone) check(err error) {
	p.t.Helper()
	if err != nil {
		p.t.Fatal(err)
	}
}

// run runs a function of ours with the document as this. It fails quietly while the page changes.
func (p *phone) run(function string, result any, arguments ...any) error {
	c := ctx(p.t)
	root, err := p.s.GetDocument(c)
	if err != nil {
		return err
	}
	object, err := p.s.ResolveNode(c, root.BackendNodeID)
	if err != nil {
		return err
	}
	return p.s.CallFunctionOn(c, object, function, result, arguments...)
}

// see waits for an expression over the document to be true.
func (p *phone) see(what, expression string, arguments ...any) {
	p.t.Helper()
	until(p.t, what, func() bool {
		var ok bool
		err := p.run("function(...a) { const d = this; return !!("+expression+") }", &ok, arguments...)
		return err == nil && ok
	})
}

// shows waits until the element is on screen and can be pressed.
func (p *phone) shows(selector string) {
	p.t.Helper()
	p.see(selector+" to show", "d.querySelector(a[0])?.checkVisibility() && !d.querySelector(a[0]).disabled", selector)
}

func (p *phone) press(x, y float64) {
	p.t.Helper()
	for _, kind := range []string{"mousePressed", "mouseReleased"} {
		p.check(p.s.DispatchMouseEvent(ctx(p.t), cdp.MouseEvent{Type: kind, X: x, Y: y, Button: "left", ClickCount: 1}))
	}
}

// click presses the middle of something of our page.
func (p *phone) click(selector string) {
	p.t.Helper()
	p.shows(selector)
	var at [2]float64
	p.check(p.run(`function(q) { const r = this.querySelector(q).getBoundingClientRect(); return [r.x + r.width / 2, r.y + r.height / 2] }`, &at, selector))
	p.press(at[0], at[1])
}

// tap presses something on the page in the picture, found where the site says it is.
func (p *phone) tap(host, id string) {
	p.t.Helper()
	var box [4]float64
	// Said again by whatever is on screen now, not by a page that is gone.
	forgetLayouts(p.t)
	until(p.t, "the page of "+host+" to hold "+id, func() bool {
		l := sampled(p.t, host).Layout
		b, ok := l.Boxes[id]
		box = b
		// A new window first has a size of its own, which the screen then changes.
		return ok && l.Width == 500
	})
	var stream [3]float64
	p.check(p.run(`function() { const s = this.getElementById('stream'), r = s.getBoundingClientRect(); return [r.x, r.y, s.clientWidth] }`, &stream))
	scale := stream[2] / 500
	p.press(stream[0]+(box[0]+box[2]/2)*scale, stream[1]+(box[1]+box[3]/2)*scale)
}

// typeIn taps a field of the page and types into it.
func (p *phone) typeIn(host, id, kind, value string) {
	p.t.Helper()
	p.tap(host, id)
	p.types(kind, value)
}

// types types into the field that has the focus, once the phone has a keyboard of its type.
func (p *phone) types(kind, value string) {
	p.t.Helper()
	p.see("a keyboard for "+kind, "d.activeElement.classList.contains('typing') && d.activeElement.type === a[0]", kind)
	p.check(p.s.InsertText(ctx(p.t), value))
}

func (p *phone) key(name string, code int) {
	p.t.Helper()
	for _, kind := range []string{"keyDown", "keyUp"} {
		p.check(p.s.DispatchKeyEvent(ctx(p.t), cdp.KeyEvent{Type: kind, Key: name, Code: name, KeyCode: code}))
	}
}

func (p *phone) enter() { p.t.Helper(); p.key("Enter", 13) }
func (p *phone) tab()   { p.t.Helper(); p.key("Tab", 9) }

// inControl waits until the touches of this page count.
func (p *phone) inControl() {
	p.t.Helper()
	p.shows("#give")
	p.see("the live page", "d.getElementById('who').textContent.includes(\"can't see this\")")
}

// address is what the bar says the browser is on.
func (p *phone) address(site string) {
	p.t.Helper()
	p.see("the bar to name "+site, "d.getElementById('address').textContent.endsWith(a[0])", site)
}

func (p *phone) give() {
	p.t.Helper()
	p.click("#give")
	p.see("the handed back screen", "!d.getElementById('back').hidden")
}

// onPage waits until the site of host shows a page with this thing on it.
func onPage(t *testing.T, host, path, id string) {
	t.Helper()
	until(t, host+path+" with "+id, func() bool {
		l := sampled(t, host).Layout
		_, ok := l.Boxes[id]
		return l.Path == path && (id == "" || ok)
	})
}
