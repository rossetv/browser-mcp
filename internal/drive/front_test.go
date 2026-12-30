package drive_test

import (
	"testing"
	"time"

	"browser-mcp/internal/wire"
)

// front waits until this page is the one on the screen.
func (r *rig) front(want wire.Page) {
	r.t.Helper()
	var got wire.Page
	for r.ctx.Err() == nil {
		page, clean := r.Front()
		if got = page; got == want && clean {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.t.Fatalf("in front: %+v, want %+v of the clean window", got, want)
}

func TestInTheCleanWindowTheTabThatAPageOpenedIsTheOneInFront(t *testing.T) {
	r := newRig(t)
	r.allow()
	opener, next := wire.Page{URL: r.here + "/opener", Loaded: true}, wire.Page{URL: r.here + "/next", Loaded: true}
	r.ok(r.Open(r.ctx, opener.URL))
	r.when <- struct{}{}
	r.front(opener) // what it opened is blank, and so its own
	r.when <- struct{}{}
	r.front(next)
	if address, _ := r.Where(); address != opener.URL {
		t.Errorf("Claude was moved to %s", address)
	}
	// One that it opened in turn gives way to it, and it to the first.
	var opened bool
	r.onPage(r.tab(next.URL), `function() { return !!this.defaultView.open('/form') }`, &opened)
	form := wire.Page{URL: r.here + "/form", Loaded: true}
	r.front(form)
	p := r.person()
	defer p.Close()
	for _, x := range [][2]wire.Page{{form, next}, {next, opener}} {
		if err := p.Browser().CloseTarget(r.ctx, r.tab(x[0].URL)); err != nil {
			t.Fatal(err)
		}
		r.front(x[1])
	}
}

func TestAPageThatDidNotLoadIsNamedByItsAddress(t *testing.T) {
	r := newRig(t)
	r.allow()
	const address = "https://nowhere.example/rooms"
	if _, err := r.Open(r.ctx, address); err == nil {
		t.Fatal("it loaded")
	}
	r.front(wire.Page{URL: address})
}

func TestATabThatClaudeOpensAnAddressInIsItsOwn(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/opens"))
	r.ok(r.Click(r.ctx, r.ref(page, `link "Result"`)))
	id := r.tab(r.here + "/next")
	if r.Opened(id) {
		t.Error("so is one that a page opened")
	}
	r.ok(r.Open(r.ctx, r.here+"/form"))
	r.Detach() // and stays so while the person has control
	if !r.Opened(id) {
		t.Error("it is not")
	}
}
