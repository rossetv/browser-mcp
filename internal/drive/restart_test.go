package drive_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"browser-mcp/internal/drive"
)

// door stands between the Driver and Chrome, and can be shut.
type door struct {
	mu   sync.Mutex
	ctx  context.Context // of what goes through; nil while it is shut
	shut context.CancelFunc
}

func (d *door) open() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ctx, d.shut = context.WithCancel(context.Background())
}

func (d *door) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.shut()
	d.ctx = nil
}

// throughDoor has the Driver reach Chrome through a door. Nothing in it waits for a clock.
func (r *rig) throughDoor() *door {
	r.t.Helper()
	to, err := url.Parse(r.url)
	if err != nil {
		r.t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.URL.Scheme, p.Out.URL.Host, p.Out.URL.Path, p.Out.Host = "http", to.Host, to.Path, to.Host
	}}
	d := &door{}
	d.open()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		d.mu.Lock()
		ctx := d.ctx
		d.mu.Unlock()
		if ctx == nil {
			http.Error(w, "chrome is not there", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, req.WithContext(ctx))
	}))
	r.t.Cleanup(srv.Close)
	real := r.url
	r.url = "ws" + srv.URL[len("http"):]
	r.Driver = r.another()
	r.url = real
	r.SetClock(time.Now, func(time.Duration) {})
	return d
}

// restart is a new start of Chrome: every tab and the clean window go, and those
// at these addresses come back as other tabs, the last one in front.
func (r *rig) restart(d *door, addresses ...string) {
	r.t.Helper()
	d.close()
	empty(r.t, r.url)
	r.brings(addresses...)
	d.open()
}

// gone waits until the Driver has seen that its connection is no more.
func (r *rig) gone() {
	r.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if address, clean := r.Where(); address == "" && !clean {
			return
		}
	}
	address, _ := r.Where()
	r.t.Fatalf("a page is named that is not shown: %s", address)
}

func TestNoPageIsNamedOnceChromeIsGone(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	r.allow()
	r.ok(r.Open(r.ctx, r.here+"/next"))
	d.close()
	r.gone()
	if _, err := r.Read(r.ctx, 1); !errors.Is(err, drive.ErrStarting) {
		t.Errorf("a call while Chrome starts: %v", err)
	}
	d.open()
	// A cut that ended nothing leaves the clean window, and so the page.
	if address, _, err := r.Tab(r.ctx); address != r.here+"/next" || err != nil {
		t.Errorf("Tab = %q, %v", address, err)
	}
	r.has(r.ok(r.Read(r.ctx, 1)), "Window: clean", "The next page")
}

func TestACleanWindowThatWentWithChromeIsSaidOnce(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	for _, act := range []struct {
		name string
		run  func(ref int) (string, error)
	}{
		{"read", func(int) (string, error) { return r.Read(r.ctx, 1) }},
		{"click", func(ref int) (string, error) { return r.Click(r.ctx, ref) }},
		{"picture", func(int) (string, error) { _, err := r.Picture(r.ctx); return "", err }},
	} {
		t.Run(act.name, func(t *testing.T) {
			r.t = t
			r.allow()
			page := r.ok(r.Open(r.ctx, r.here+"/form?password=hunter3"))
			r.restart(d, r.here+"/opens", r.here+"/next")
			r.allow("127.0.0.1")
			got, err := act.run(r.ref(page, `button "Send"`))
			if err == nil {
				t.Fatalf("not a word of it:\n%s", got)
			}
			// An address without its secret would lead elsewhere.
			r.has(err.Error(), "started again", "clean window is gone", "Open its address again with open_page")
			r.lacks(err.Error(), "hunter3", "[hidden]", "Opens")
			if address, _ := r.Where(); address != "" {
				t.Errorf("Where = %q", address)
			}
			// What is read after it is what the person sees.
			got = r.ok(r.Read(r.ctx, 1))
			r.lacks(got, "started again")
			r.shows(got, "Next")
		})
	}
	r.t = t

	r.allow()
	r.ok(r.Open(r.ctx, r.here+"/form"))
	r.restart(d)
	got := r.ok(r.Open(r.ctx, r.here+"/next"))
	r.has(got, "started again", "clean window is gone", "The next page")
	r.lacks(got, "Nothing was done")
}

func TestATabThatCameBackIsGoneOnIn(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	form := r.here + "/form"
	page := r.ok(r.Open(r.ctx, form))
	fields := []drive.Field{{Ref: r.ref(page, `textbox "Name"`), Value: "Sam"}}
	r.ok(r.Fill(r.ctx, fields, false))
	r.restart(d, r.here+"/opens", form, r.here+"/next")
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "started again", "came back", "may be gone", "look what came of that", "Address: "+strconv.Quote(form), "(shown), signed-in, filled in")
	r.lacks(got, "clean window")
	var seen string
	r.onPage(r.tab(form), `function() { return this.visibilityState }`, &seen)
	if address, _ := r.Where(); address != form || seen != "visible" {
		t.Errorf("Where = %q, and the tab is %s", address, seen)
	}
	r.lacks(r.ok(r.Read(r.ctx, 1)), "started again")

	// An act waits until the page was read again.
	r.restart(d, form)
	_, err := r.Fill(r.ctx, fields, false)
	if err == nil {
		t.Fatal("a field of the page that is gone was filled")
	}
	r.has(err.Error(), "started again", "came back", "look what came of that", "read_page")

	r.restart(d, r.here+"/next")
	if _, err = r.Read(r.ctx, 1); err == nil {
		t.Fatal("another tab was given as the page")
	}
	r.has(err.Error(), "started again", "did not come back", "look what came of that", form)
}

func TestANewTaskLostNothing(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	r.allow()
	r.ok(r.Open(r.ctx, r.here+"/next"))
	d.close()
	r.gone()
	if _, err := r.Close(r.ctx); err == nil {
		t.Error("a task was ended in a Chrome that is not there")
	}
	d.open()
	r.restart(d)
	r.ends()
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/next")), "started again")

	// As where Claude sees of it only when it ends.
	r.restart(d)
	r.ends()
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/next")), "started again")

	// Nor did one that goes on where the person left.
	r.restart(d, r.here+"/opens")
	if err := r.DisposeClean(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.attach(r.tab(r.here + "/opens"))
	r.allow("127.0.0.1")
	r.lacks(r.ok(r.Read(r.ctx, 1)), "started again")
}

func TestATaskThatCouldNotBeEndedIsNotTheNextOnes(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	r.allow()
	r.ok(r.Open(r.ctx, r.here+"/form"))
	d.close()
	r.gone()
	if _, err := r.Close(r.ctx); err == nil {
		t.Fatal("a task was ended in a Chrome that is not there")
	}
	d.open()
	r.restart(d)
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/next")), "started again")

	// Nor where the loss was seen before.
	r.restart(d)
	if address, _, err := r.Tab(r.ctx); address != r.here+"/next" || err != nil {
		t.Fatalf("Tab = %q, %v", address, err)
	}
	d.close()
	if _, err := r.Close(r.ctx); err == nil {
		t.Fatal("a task was ended in a Chrome that is not there")
	}
	d.open()
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/next")), "started again")
}

func TestThePageOfACleanWindowIsForgottenWithItAndNoOther(t *testing.T) {
	for name, x := range map[string]struct {
		added   []string
		restart func(*rig, *door)
		kept    bool
	}{
		"clean":                         {},
		"clean, then a new start":       {restart: func(r *rig, d *door) { r.restart(d) }},
		"clean, a new start, then seen": {restart: func(r *rig, d *door) { r.restart(d); _ = r.Resume(r.ctx) }},
		"signed in":                     {added: []string{"127.0.0.1"}, kept: true},
		"signed in, then a new start":   {added: []string{"127.0.0.1"}, restart: func(r *rig, d *door) { r.restart(d) }, kept: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			d := r.throughDoor()
			r.allow(x.added...)
			r.ok(r.Open(r.ctx, r.here+"/next"))
			if x.restart != nil {
				x.restart(r, d)
			}
			if err := r.DisposeClean(r.ctx); err != nil {
				t.Fatal(err)
			}
			want := ""
			if x.kept {
				want = r.here + "/next"
			}
			if got, _, err := r.Tab(r.ctx); got != want || err != nil {
				t.Errorf("Tab = %q, %v, want %q", got, err, want)
			}
		})
	}

	// Nor is it known where the window could not be ended.
	r := newRig(t)
	d := r.throughDoor()
	r.allow()
	r.ok(r.Open(r.ctx, r.here+"/next"))
	d.close()
	if err := r.DisposeClean(r.ctx); err == nil {
		t.Fatal("a window was ended in a Chrome that is not there")
	}
	d.open()
	r.restart(d)
	if got, _, err := r.Tab(r.ctx); got != "" || err != nil {
		t.Errorf("Tab = %q, %v", got, err)
	}
}

func TestALinkAfterANewStartLeadsToThePageClaudeWasOn(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	r.allow()
	form := r.here + "/form?password=hunter3"
	r.ok(r.Open(r.ctx, form))
	r.restart(d, r.here+"/next")
	leads := func(address, target string) {
		t.Helper()
		if got, id, err := r.Tab(r.ctx); got != address || id != target || err != nil {
			t.Errorf("Tab = %q, %q, %v, want %q, %q", got, id, err, address, target)
		}
	}
	leads(form, "") // the person may take control before anything is told
	var restarted *drive.Restarted
	if err := r.Resume(r.ctx); !errors.As(err, &restarted) {
		t.Fatalf("Resume: %v", err)
	}
	r.has(restarted.ForLink(), "clean window is gone", "look what came of that", "The link opens the page you were on")
	r.lacks(restarted.ForLink(), "Nothing was done", "hunter3")
	if err := r.Resume(r.ctx); err != nil {
		t.Errorf("said again: %v", err)
	}
	leads(form, "")
	r.allow("127.0.0.1")
	r.has(r.ok(r.Read(r.ctx, 1)), "The next page")
	leads(r.here+"/next", r.tab(r.here+"/next"))

	r.restart(d, r.here+"/opens", r.here+"/next")
	if err := r.Resume(r.ctx); !errors.As(err, &restarted) {
		t.Fatalf("Resume: %v", err)
	}
	r.has(restarted.ForLink(), "came back", "look what came of that")
	leads(r.here+"/next", r.tab(r.here+"/next"))
}

func TestATabLikeTheOneOfTheCleanWindowIsNotIt(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	r.allow()
	r.ok(r.Open(r.ctx, r.here+"/next"))
	r.restart(d, r.here+"/next")
	r.allow("127.0.0.1")
	_, err := r.Read(r.ctx, 1)
	if err == nil {
		t.Fatal("not a word of it")
	}
	r.has(err.Error(), "clean window is gone")
	r.lacks(err.Error(), "came back", "come back")
}

func TestATabThatComesBackLateIsWaitedFor(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	r.ok(r.Open(r.ctx, r.here+"/form"))
	r.restart(d)
	var late sync.Once
	r.SetClock(time.Now, func(time.Duration) { late.Do(func() { r.brings(r.here + "/form") }) })
	r.has(r.ok(r.Read(r.ctx, 1)), "came back", "Address: "+strconv.Quote(r.here+"/form"))
}

func TestOfTabsAtOneAddressTheOneInFrontIsGoneOnIn(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	next := r.here + "/next"
	for i := range 2 {
		r.ok(r.Open(r.ctx, next))
		d.close()
		empty(t, r.url)
		ids := r.brings(next, next)
		p := r.person()
		if err := p.Browser().ActivateTarget(r.ctx, ids[i]); err != nil {
			t.Fatal(err)
		}
		p.Close()
		d.open()
		r.has(r.ok(r.Read(r.ctx, 1)), "came back")
		if _, target, err := r.Tab(r.ctx); target != ids[i] || err != nil {
			t.Errorf("gone on in %q, %v, want %q", target, err, ids[i])
		}
	}
}

func TestATabOfThePersonStaysTheirsWhenChromeIsStartedAgain(t *testing.T) {
	r := newRig(t)
	d := r.throughDoor()
	next, opens := r.here+"/next", r.here+"/opens"
	r.ok(r.Open(r.ctx, r.here+"/form"))
	r.theirs(next, opens, next)
	r.restart(d, opens, r.here+"/home", next)
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, `the person's: "Opens"`, `the person's: "Next"`, `left from before: "Home"`)
}

func TestTheTabThatIsReadIsInFront(t *testing.T) {
	r := newRig(t)
	form := r.here + "/form"
	r.ok(r.Open(r.ctx, form))
	p := r.person()
	if _, err := p.Browser().CreateTarget(r.ctx, r.here+"/next", "", false); err != nil {
		t.Fatal(err)
	}
	p.Close()
	r.has(r.ok(r.Read(r.ctx, 1)), "Address: "+strconv.Quote(form))
	var seen string
	r.onPage(r.tab(form), `function() { return this.visibilityState }`, &seen)
	if seen != "visible" {
		t.Errorf("the page that was read is %s", seen)
	}
}
