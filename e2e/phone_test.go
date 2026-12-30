//go:build e2e

package e2e

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser-mcp/internal/cdp"
	"browser-mcp/internal/testchrome"
)

// The phone's screen, less its own bars.
const phoneWidth, phoneHeight = 390, 713

var phoneConn *cdp.Conn

// startPhone runs one headless Chrome, which every phone page of the tests is a tab of.
func startPhone() (func(), error) {
	url, stop, err := testchrome.Start("--ignore-certificate-errors",
		"--host-resolver-rules=MAP browser.localhost 127.0.0.1, MAP * ~NOTFOUND, EXCLUDE 127.0.0.1")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if phoneConn, err = cdp.Dial(ctx, url, cdp.Options{}); err != nil {
		stop()
		return nil, err
	}
	return stop, nil
}

// phone is one tab on the person's phone, showing their page.
type phone struct {
	t *testing.T
	s *cdp.Session
	// id is the tab's target.
	id string
	// hold is how long a finger or a key stays down.
	hold time.Duration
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
	p := &phone{t: t, s: s, id: id}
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

// networkAtRest waits until every address of this machine's interfaces counts. A container's start gives
// Linux a new one, which counts only a second or two later, and Chrome then drops every connection it has.
func networkAtRest(t *testing.T) {
	t.Helper()
	until(t, "a network at rest", func() bool {
		// Of Linux alone: elsewhere containers get no interface on this machine.
		table, _ := os.ReadFile("/proc/net/if_inet6")
		for line := range strings.Lines(string(table)) {
			const tentative, failed = 0x40, 0x08
			flags, err := strconv.ParseUint(strings.Fields(line)[4], 16, 32)
			if err != nil {
				t.Fatal(err)
			}
			if flags&(tentative|failed) == tentative {
				return false
			}
		}
		return true
	})
}

func (p *phone) goTo(address string) {
	p.t.Helper()
	networkAtRest(p.t)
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
	for i, kind := range []string{"mousePressed", "mouseReleased"} {
		if i > 0 {
			time.Sleep(p.hold)
		}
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
	for i, kind := range []string{"keyDown", "keyUp"} {
		if i > 0 {
			time.Sleep(p.hold)
		}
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
