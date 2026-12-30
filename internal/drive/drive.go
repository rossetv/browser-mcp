// Package drive is Claude's hands in Chrome: it opens, reads and acts on pages,
// and keeps the signed-in window on the sites its owner added.
//
// Nothing given to it is ever run as a script, and no method reads cookies or
// storage, uploads or downloads.
package drive

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser-mcp/internal/cdp"
	"browser-mcp/internal/egress"
	"browser-mcp/internal/view"
	"browser-mcp/internal/wire"
)

// Options is what a Driver is made with.
type Options struct {
	// URL is the DevTools WebSocket of Chrome's browser endpoint.
	URL string
	// Added says whether the owner added a site, named by its registrable
	// domain. It is asked while pages load, so it must not wait for anything
	// that is waiting for the Driver.
	Added func(site string) bool
	// Passed is told each address that Claude's page goes to, those it only goes
	// through too. It may be nil, and must not wait for the Driver either.
	Passed func(address string)
}

var (
	// ErrStale is for a ref whose element is gone.
	ErrStale = errors.New("that is no longer there: read the page again")
	// ErrDialog is for an act while the page shows a dialog.
	ErrDialog = errors.New("the page shows a dialog: answer it first")
	errGone   = errors.New("that tab is closing")
	errStuck  = errors.New("that tab did not answer")
)

// Blocked is the refusal of a site the owner has not added, in the signed-in window.
type Blocked struct {
	Site string
	// Address is that of the link that Claude pressed, where a load of just that was
	// stopped. It is "" for any other, of which only the site is told.
	Address string
	by      cause
}

// cause is what of Claude's a load came of.
type cause int

const (
	itself    cause = iota // the page did it
	opening                // an address that Claude opened led there
	pressed                // Claude pressed, or sent, something
	elsewhere              // another tab than Claude's did it
)

func (b *Blocked) Error() string {
	if b.by == elsewhere {
		return "Another tab was going to " + quote(b.Site) + " by itself, which is not a site the person added, so that was stopped. " +
			"It has nothing to do with the page you are on."
	}
	said := quote(b.Site) + " is not a site the person added, so it is not shown in the signed-in window. "
	if b.by == opening {
		said = "The address you opened leads on to another: " + said + "The tab is as it was before. "
	}
	if atHome(b.Site) {
		return said + "It is an address inside a private network, which this browser opens in no window: go on without it, " +
			"or tell the person that it cannot be reached from here."
	}
	if b.by == pressed {
		said += "If it is a step of signing in or paying at the site you pressed it on, do not open it: call ask_person with " +
			"that site, and the person presses it again themselves. If not: "
	}
	if b.Address == "" {
		said += "Its address is not told, as it may hold a sign-in: to see that site, open a page of it that you know, " +
			"or look for one with a search, with open_page, which shows it in a clean window without any logins. "
	} else {
		said += openAgain(b.Address) + " with open_page to see it in a clean window without any logins. "
	}
	return said +
		"If the request needs the person's login at " + quote(b.Site) + ", call ask_person from its page with that as the site."
}

// atHome says a host is an address that the browser's way out never lets through.
func atHome(host string) bool {
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil && (!ip.Is4() || egress.NeverHome(ip))
}

func openAgain(address string) string {
	// Half an address leads elsewhere, so one that is too long is not given.
	if address == "" || len(address) > 2000 {
		return "Open its address again"
	}
	return "Open " + strconv.Quote(address)
}

// crashed is for a page that Chrome ended. It is not loaded again by itself, as
// that could send a form twice.
type crashed struct{ address string }

func (c *crashed) Error() string {
	return "the page crashed: it shows nothing, and what was filled in on it is gone. " + openAgain(c.address) +
		" with open_page. If something was sent from it, look what came of that before you send it again."
}

// Sent is for an act that reached the page, where what came of it is not known.
// To do it again could book or pay twice.
type Sent struct{ Err error }

func (s *Sent) Error() string { return "it was sent to the page, and then: " + s.Err.Error() }

// Unwrap gives what went wrong after it was sent.
func (s *Sent) Unwrap() error { return s.Err }

const (
	callTimeout = 30 * time.Second
	endTimeout  = 5 * time.Second
	// A navigation closes the dialog of a page even where no other call of this
	// connection can. It is stopped before it leaves, so the page stays.
	dismissal = "http://dismiss.invalid/"
	// maxTabs heavy pages are about what the browser's memory holds. With more,
	// Chrome ends pages as it sees fit.
	maxTabs = 8
)

// Driver drives the browser for one task at a time.
type Driver struct {
	o Options

	turn chan struct{} // full over one operation, never by the event handler

	mu      sync.Mutex
	link    *link
	stop    context.Context // cancelled by Stop
	cancel  context.CancelFunc
	clean   string // the task's clean browser context, "" if none
	current string // the target shown
	opened  string // a pop-up the current operation brought
	top     string // the target last brought to the front, or come there by itself
	doing   cause  // what a load in current comes of now
	// following is the address of the link that the last act pressed, which a tab it
	// opens is for, "" if it was another thing.
	following string
	grew      bool // a page opened a tab since makeRoom last looked
	lost      *lost
	went      map[string]tab // the tabs of a Chrome that is gone, by address
	refs      map[refKey]int
	byRef     map[int]ref // as last given to Claude
	lastRef   int         // never goes back, so that no number comes to mean another thing
	tabs      map[string]*tab
	lastTab   int      // nor does this
	closes    int      // how many times Close has run
	notes     []string // for the next Read

	// Variables for the tests alone.
	frameTimeout time.Duration // for one call to a frame inside the page
	maxSize      int           // for the trees of a page and its frames, in bytes
	now          func() time.Time
	wait         func(context.Context, time.Duration) error
}

// tab is what is remembered of a tab, by target id, for as long as it is there.
type tab struct {
	n int // 0 until it is listed
	// earlier says it is of before the task at hand: another task left it, or
	// Chrome brought it back with its window.
	earlier bool
	// theirs says the person had control while it was there.
	theirs bool
	// filled says Claude typed or chose something in it, and pressed that it
	// pressed more than a link there, or that such a press opened it.
	filled, pressed bool
	// typed is the document Claude last typed or chose something in, typedAt its
	// address then, and typedIn how many times Close had run.
	typed, typedAt string
	typedIn        int
	// unsure says these are of one of several at its address before Chrome was
	// started again, and maybe not of this one.
	unsure bool
	// opened says Claude opened an address in it.
	opened bool
	// unfinished is when an answer told Claude to read the page again, if the last did.
	unfinished time.Time
	// read is the document last read, and boxes are the dialog boxes of its own that it showed.
	read  string
	boxes []refKey
	known
}

// blank says a tab is empty, and nobody's work. One that something was pressed
// for, or that a page opened, may still get its page.
func (d *Driver) blank(t cdp.TargetInfo) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return isBlank(t.URL) && t.OpenerID == "" && !d.tabOf(t.TargetID).pressed
}

// free says closing the tab loses nothing that somebody did there.
func (t *tab) free() bool { return !t.theirs && !t.filled && !t.pressed }

// turn is when a tab is closed to make room, the lowest first: what earlier tasks
// left goes before what this one opened, and what somebody did there last. false
// is for one that is never closed by itself.
func (t *tab) turn() (int, bool) {
	switch {
	case !t.earlier:
		return 3, t.free()
	case t.theirs:
		return 2, true
	case t.filled:
		return 1, true
	}
	return 0, true
}

// tabOf is what is remembered of a tab. d.mu is held.
func (d *Driver) tabOf(id string) *tab {
	t := d.tabs[id]
	if t == nil {
		t = &tab{earlier: true, known: known{fields: map[secretKey]bool{}}}
		d.tabs[id] = t
	}
	return t
}

// use notes that something is about to be pressed, or filled in.
func (d *Driver) use(p *page, fills bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.tabOf(p.id)
	t.pressed, t.filled = true, t.filled || fills
	if fills {
		t.typed, t.typedAt, t.typedIn = t.loader, p.url, d.closes
	}
}

// link is one connection to Chrome.
type link struct {
	c     *cdp.Conn
	pages map[string]*page // by target id
}

// page is what is known of one page target. Driver.mu guards it.
type page struct {
	id, context string
	opener      string
	s           *cdp.Session
	url         string // of the committed document, "" until there is one
	failed      string // the address that Chrome shows an error page of its own for
	unkept      bool   // that page is for a sent form's answer, which Chrome did not keep
	loaded      bool   // the document was seen to load, and is no error page
	loading     bool
	dialog      *dialog
	opening     chan struct{} // closed while a dialog is open
	closing     bool          // shown to nobody, until Chrome says it is gone
	dead        bool          // it had crashed before this connection
	empty       bool          // it has no process, as one that Chrome brought back and did not load
	enabled     chan error    // what turning on its events came to
	refused     bool          // the first lock stopped a load since Open began
	calls       int
	idle        chan struct{} // closed when calls is 0 again
}

type dialog struct {
	kind, message, prompt string
	// unseen is a page that does not answer: a dialog that this connection was
	// not told of, and cannot close, most likely.
	unseen bool
}

// New makes a Driver. It connects at the first use.
func New(o Options) *Driver {
	d := &Driver{o: o, turn: make(chan struct{}, 1), refs: map[refKey]int{}, byRef: map[int]ref{}, tabs: map[string]*tab{},
		frameTimeout: 5 * time.Second, maxSize: 32 << 20, now: time.Now, wait: wait}
	d.stop, d.cancel = context.WithCancel(context.Background())
	return d
}

func wait(ctx context.Context, long time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(long):
		return nil
	}
}

// begin takes the turn for one operation, which Stop cancels. It waits for it no
// longer than ctx allows.
func (d *Driver) begin(ctx context.Context) (_ context.Context, done func(), err error) {
	d.mu.Lock()
	stop := d.stop
	d.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	unhook := context.AfterFunc(stop, cancel)
	select {
	case d.turn <- struct{}{}:
	case <-ctx.Done():
		unhook()
		cancel()
		return nil, nil, ctx.Err()
	}
	return ctx, func() {
		d.mu.Lock()
		d.doing = itself
		d.mu.Unlock()
		<-d.turn
		unhook()
		cancel()
	}, nil
}

// Stop cancels the operations under way and waiting.
func (d *Driver) Stop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cancel()
	d.stop, d.cancel = context.WithCancel(context.Background())
}

// Detach drops the connection to Chrome.
func (d *Driver) Detach() {
	d.mu.Lock()
	l := d.link
	d.link = nil
	d.mu.Unlock()
	if l != nil {
		l.c.Close()
	}
}

// live is the link to Chrome, nil when there is none that still stands. d.mu is held.
func (d *Driver) live() *link {
	if d.link == nil {
		return nil
	}
	select {
	case <-d.link.c.Done():
		return nil
	default:
		return d.link
	}
}

// connected gives the link to Chrome, dialling if there is none. The turn is held.
func (d *Driver) connected(ctx context.Context) (*link, error) {
	d.mu.Lock()
	was, l := d.link, d.live()
	d.mu.Unlock()
	if l != nil {
		return l, nil
	}
	l = &link{pages: map[string]*page{}}
	c, err := cdp.Dial(ctx, d.o.URL, cdp.Options{
		Setup:  func(ctx context.Context, s *cdp.Session) error { return d.setup(ctx, l, s) },
		Events: func(e cdp.Event) { d.event(l, e) },
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStarting, err)
	}
	d.mu.Lock()
	l.c = c
	d.mu.Unlock()
	err = d.losing(ctx, was, l)
	if err == nil {
		err = d.dropContexts(ctx, l)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	d.mu.Lock()
	d.link = l
	// The elements of the last connection cannot be acted on through this one.
	clear(d.refs)
	clear(d.byRef)
	d.mu.Unlock()
	return l, nil
}

// dropContexts disposes of every browser context that is not the task's own.
func (d *Driver) dropContexts(ctx context.Context, l *link) error {
	ids, err := l.c.Browser().GetBrowserContexts(ctx)
	if err != nil {
		return err
	}
	d.mu.Lock()
	clean := d.clean
	d.mu.Unlock()
	found := false
	for _, id := range ids {
		if id == clean {
			found = true
			continue
		}
		if err := l.c.Browser().DisposeBrowserContext(ctx, id); err != nil {
			return err
		}
	}
	if !found {
		d.mu.Lock()
		d.clean = ""
		d.mu.Unlock()
	}
	return nil
}

// setup holds a new page's loads before it runs.
func (d *Driver) setup(ctx context.Context, l *link, s *cdp.Session) error {
	t := s.Target
	if t.Type != "page" || ownPage(t.URL) {
		return nil
	}
	p := &page{id: t.TargetID, context: t.BrowserContextID, opener: t.OpenerID, s: s, opening: make(chan struct{}),
		empty: s.Empty, enabled: make(chan error, 1)}
	if t.URL != "about:blank" {
		p.url = t.URL
	}
	d.mu.Lock()
	l.pages[p.id] = p
	if p.opener != "" && s.Waiting {
		t := d.tabOf(p.id)
		t.earlier, t.pressed, d.grew = false, d.following == "", true
	}
	if p.opener != "" && p.opener == d.current {
		d.opened = p.id
	}
	// A page opens another in front of itself, but not in front of the other window.
	if top := l.pages[d.top]; p.opener != "" && s.Waiting && top != nil && top.context == p.context {
		d.top = p.id
	}
	d.mu.Unlock()
	if err := s.FetchEnable(ctx, cdp.FetchPattern{URLPattern: "*", ResourceType: "Document"}); err != nil {
		return err
	}
	go func() {
		err := s.PageEnable(context.Background())
		d.mu.Lock()
		p.empty = false
		d.mu.Unlock()
		p.enabled <- err
	}()
	if s.Empty {
		return nil // until Claude goes to it, as that would load it
	}
	return d.enable(ctx, p)
}

// load has Chrome load a page that it brought back, which showing it does.
func (d *Driver) load(ctx context.Context, l *link, p *page) error {
	d.mu.Lock()
	empty := p.empty
	p.empty = false
	d.mu.Unlock()
	if !empty {
		return nil
	}
	if err := d.raise(ctx, l, p.id); err != nil {
		return err
	}
	return d.enable(ctx, p)
}

// enable waits until a page's events are on, and clears a dialog that is in the way.
func (d *Driver) enable(ctx context.Context, p *page) error {
	s := p.s
	// answered gives what enabling said, if it does in time.
	answered := func(wait time.Duration) (bool, error) {
		select {
		case err := <-p.enabled:
			if errors.Is(err, cdp.ErrCrashed) {
				// It is there to be told of, but none of its events would be heard.
				d.mu.Lock()
				p.dead = true
				d.mu.Unlock()
				err = nil
			}
			return true, err
		case <-time.After(wait):
			return false, nil
		}
	}
	if s.Waiting {
		// A tab opened with no opener answers only once it runs, which is after
		// setup, so setup does not wait for long.
		_, err := answered(time.Second)
		return err
	}
	if ok, err := answered(2 * time.Second); ok {
		if err == nil {
			_, _ = d.document(ctx, p) // no event tells that it had failed before
		}
		return err
	}
	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_ = s.Navigate(short, dismissal) // it never loads
	if ok, err := answered(time.Second); ok {
		d.reviveEmpty(ctx, p)
		return err
	}
	d.unanswered(ctx, p)
	return nil
}

// unanswered keeps a page that does not answer, and shows it as one with a
// dialog until it does.
func (d *Driver) unanswered(ctx context.Context, p *page) {
	// Chrome itself knows where the page is, so this is answered.
	current, entries, err := p.s.GetNavigationHistory(ctx)
	stuck := &dialog{unseen: true}
	d.mu.Lock()
	if err == nil && current >= 0 && current < len(entries) {
		p.url = entries[current].URL
	}
	if p.dialog == nil {
		p.dialog = stuck
		close(p.opening)
	}
	d.mu.Unlock()
	go func() {
		if <-p.enabled != nil {
			return
		}
		d.mu.Lock()
		if p.dialog == stuck {
			p.dialog, p.opening = nil, make(chan struct{})
		}
		d.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		d.reviveEmpty(ctx, p)
	}()
}

// reviveEmpty loads a tab that Chrome had brought back and not loaded yet, which does not
// answer either and lost its load to the dismissal. From its history no form is sent again.
func (d *Driver) reviveEmpty(ctx context.Context, p *page) {
	if f, err := d.document(ctx, p); err != nil || f.URL != "" || f.Failed != "" {
		return
	}
	if at, entries, err := p.s.GetNavigationHistory(ctx); err == nil && at >= 0 && at < len(entries) {
		_ = p.s.NavigateToHistoryEntry(ctx, entries[at].ID)
	}
}

// ownPage says the target is one of Chrome's own, such as a list of suggestions.
func ownPage(u string) bool {
	if strings.HasPrefix(u, "chrome://new") {
		return false
	}
	return strings.HasPrefix(u, "chrome:") || strings.HasPrefix(u, "chrome-") && !strings.HasPrefix(u, "chrome-error:") ||
		strings.HasPrefix(u, "devtools:")
}

// event runs on the connection's one event goroutine, so it waits for nothing.
func (d *Driver) event(l *link, e cdp.Event) {
	id := e.Session.Target.TargetID
	d.mu.Lock()
	p := l.pages[id]
	d.mu.Unlock()
	if p == nil || p.s != e.Session {
		return
	}
	var m struct {
		RequestID string `json:"requestId"`
		Request   struct {
			URL string `json:"url"`
		} `json:"request"`
		FrameID string `json:"frameId"`
		Frame   struct {
			ID       string `json:"id"`
			ParentID string `json:"parentId"`
			Loader   string `json:"loaderId"`
			URL      string `json:"url"`
			Fragment string `json:"urlFragment"`
			Failed   string `json:"unreachableUrl"`
		} `json:"frame"`
		URL     string `json:"url"`
		Type    string `json:"type"`
		Message string `json:"message"`
		Default string `json:"defaultPrompt"`
		Result  bool   `json:"result"`
	}
	if json.Unmarshal(e.Params, &m) != nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch e.Method {
	case "Fetch.requestPaused":
		if m.Request.URL == dismissal {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
				defer cancel()
				_ = p.s.FailRequest(ctx, m.RequestID, "Aborted")
			}()
			return
		}
		d.paused(l, p, m.RequestID, m.FrameID, m.Request.URL)
	case "Page.frameNavigated":
		if m.Frame.ID == id && m.Frame.ParentID == "" {
			before := p.url
			p.url = m.Frame.URL + m.Frame.Fragment
			p.failed, p.unkept, p.loaded = m.Frame.Failed, false, m.Frame.Failed == ""
			d.left(id, m.Frame.Loader)
			d.passed(p, p.url) // the site's own worker may have answered it
			// A load that began before this connection is the person's.
			if p.loading || p.s.Waiting {
				d.arrived(l, p, before, p.url)
			}
			// The address has led to its page: what comes now the page does itself.
			if d.doing == opening && id == d.current {
				d.doing, d.tabOf(id).opened = itself, true
			}
		}
	case "Page.navigatedWithinDocument":
		if m.FrameID == id {
			p.url = m.URL
		}
	case "Page.frameStartedLoading", "Page.frameStoppedLoading":
		if m.FrameID == id {
			p.loading = e.Method == "Page.frameStartedLoading"
		}
	case "Page.javascriptDialogOpening":
		if p.dialog == nil {
			close(p.opening)
		}
		p.dialog = &dialog{kind: m.Type, message: m.Message, prompt: m.Default}
	case "Page.javascriptDialogClosed":
		// One that closes without having been told of was closed by attaching.
		if !m.Result && (p.dialog == nil || p.dialog.unseen) {
			d.noteLocked(dismissed)
		}
		if p.dialog != nil {
			p.dialog = nil
			p.opening = make(chan struct{})
		}
	}
}

// paused is the first lock: a top frame of the signed-in window loads only a
// site that was added. d.mu is held.
func (d *Driver) paused(l *link, p *page, requestID, frameID, address string) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	clean := d.isClean(p.context)
	top := frameID == p.id
	by := d.causeOf(l, p)
	// A new window has no document yet, and is closed with its load. The tab
	// that Claude opens an address in stays, or another would pass for its page.
	fresh := (p.url == "" || p.url == "about:blank") && (by != opening || p.id != d.current)
	closing := p.closing
	if top && !closing {
		d.passed(p, address)
	}
	go func() {
		defer cancel()
		if closing {
			_ = p.s.FailRequest(ctx, requestID, "Aborted")
			return
		}
		if !top || clean || d.added(address) {
			_ = p.s.ContinueRequest(ctx, requestID)
			return
		}
		d.note(d.blocked(address, by).Error())
		d.mu.Lock()
		p.refused = true
		d.mu.Unlock()
		if p.s.FailRequest(ctx, requestID, "Aborted") != nil || !fresh {
			return
		}
		if d.others(l, p.id) {
			d.closePage(ctx, l, p)
		}
	}()
}

// causeOf says what a load in a page comes of. A pop-up often sends on the tab that
// opened it, or the one that opened that, as a payment does. d.mu is held.
func (d *Driver) causeOf(l *link, p *page) cause {
	if d.current == "" || p.id == d.current || p.opener == d.current {
		return d.doing
	}
	q := l.pages[d.current]
	// No chain is longer than there are pages, whatever Chrome says of them.
	for range l.pages {
		if q == nil || q.opener == p.id {
			break
		}
		q = l.pages[q.opener]
	}
	switch {
	case q == nil || q.opener != p.id:
		return elsewhere
	case d.doing == opening:
		return itself // the address was opened in the pop-up
	}
	return d.doing
}

// passed tells of an address that Claude's page, or one just opened from it, goes to. d.mu is held.
func (d *Driver) passed(p *page, address string) {
	if d.o.Passed != nil && (p.id == d.current || p.id == d.opened) {
		d.o.Passed(address)
	}
}

// arrived takes the signed-in window off a site not added that no lock stopped,
// as when the site's own service worker answered the load. A page that was on
// such a site already is where the person left it, and stays. d.mu is held.
func (d *Driver) arrived(l *link, p *page, before, address string) {
	if !isWeb(address) || p.closing || d.isClean(p.context) {
		return
	}
	by := d.causeOf(l, p)
	fresh := (before == "" || before == "about:blank") && (by != opening || p.id != d.current)
	go func() {
		if d.added(address) || isWeb(before) && !d.added(before) {
			return
		}
		d.mu.Lock()
		still := p.url == address
		d.mu.Unlock()
		if !still {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		d.note(d.blocked(address, by).Error())
		if fresh && d.others(l, p.id) {
			d.closePage(ctx, l, p)
			return
		}
		_ = d.call(ctx, p, func(ctx context.Context) error { return p.s.Navigate(ctx, "about:blank") })
	}()
}

// others says there is another signed-in page, so that closing that one leaves Chrome one.
func (d *Driver) others(l *link, id string) bool {
	d.mu.Lock()
	c := l.c
	d.mu.Unlock()
	// There is nothing to ask with while the connection is still being made.
	if c == nil {
		return false
	}
	targets, err := c.Browser().GetTargets(context.Background())
	if err != nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range targets {
		p := l.pages[t.TargetID]
		closing := p != nil && p.closing
		if t.Type == "page" && t.TargetID != id && !closing && !ownPage(t.URL) && !d.isClean(t.BrowserContextID) {
			return true
		}
	}
	return false
}

// isClean says a browser context is the task's clean window. d.mu is held.
func (d *Driver) isClean(context string) bool { return d.clean != "" && context == d.clean }

// added says whether an address is one of an added site.
func (d *Driver) added(address string) bool {
	return isWeb(address) && d.o.Added(siteOf(address))
}

func isBlank(address string) bool {
	return address == "about:blank" || strings.HasPrefix(address, "chrome://new")
}

// isWeb says an address is one of http or https whose site can be told. What
// follows the host is not looked at, as Chrome takes paths that url.Parse does not.
func isWeb(address string) bool {
	scheme, _, _ := strings.Cut(address, ":")
	scheme = strings.ToLower(scheme)
	return (scheme == "http" || scheme == "https") && siteOf(address) != ""
}

func siteOf(address string) string {
	a := view.Address(address)
	if a == nil {
		return ""
	}
	return a.Site
}

const dismissed = "A dialog was open and was dismissed."

func (d *Driver) note(s string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.noteLocked(s)
}

func (d *Driver) noteLocked(s string) {
	for _, n := range d.notes {
		if n == s {
			return
		}
	}
	if len(d.notes) < 5 {
		d.notes = append(d.notes, s)
	}
}

// call runs one call on a page. The caller stops waiting when ctx ends or a
// dialog opens, but the call is left to be answered, and is counted until then,
// so that a tab is never closed under it.
func (d *Driver) call(ctx context.Context, p *page, f func(context.Context) error) error {
	_, err := d.start(ctx, p, f)
	return err
}

// send is call for what changes a page. Once it is on its way, any error but
// Chrome's refusal to take it leaves open whether it was done, and is a Sent.
func (d *Driver) send(ctx context.Context, p *page, f func(context.Context) error) error {
	const invalidParams = -32602
	started, err := d.start(ctx, p, f)
	var chrome *cdp.Error
	if err == nil || !started || errors.As(err, &chrome) && chrome.Code == invalidParams {
		return err
	}
	return &Sent{err}
}

func (d *Driver) start(ctx context.Context, p *page, f func(context.Context) error) (started bool, err error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	d.mu.Lock()
	switch {
	case p.closing:
		d.mu.Unlock()
		return false, errGone
	case p.dialog != nil:
		d.mu.Unlock()
		return false, ErrDialog
	}
	opening := p.opening
	if p.calls == 0 {
		p.idle = make(chan struct{})
	}
	p.calls++
	d.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		defer func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if p.calls--; p.calls == 0 {
				close(p.idle)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		done <- f(ctx)
	}()
	select {
	case err := <-done:
		return true, err
	case <-ctx.Done():
		return true, ctx.Err()
	case <-opening:
		return true, ErrDialog
	}
}

// end dismisses a page's dialog, never accepting it, and waits for the calls on
// the page to be answered.
func (d *Driver) end(ctx context.Context, p *page) error {
	ctx, cancel := context.WithTimeout(ctx, endTimeout)
	defer cancel()
	d.mu.Lock()
	open := p.dialog != nil
	busy := p.calls > 0
	answered := p.idle
	d.mu.Unlock()
	// A dialog may be open that Chrome has not told of yet.
	if open || busy {
		if p.s.HandleDialog(ctx, false, "") == nil {
			open = true
			d.note(dismissed)
		}
	}
	if !busy {
		return nil
	}
	if open {
		// What waited for the dialog goes on by itself, and may tell the site that
		// the answer was no: stopping the page would cut that off.
		select {
		case <-answered:
			return nil
		case <-time.After(endTimeout / 2):
		}
	}
	// A load that is still waiting for its server is answered only if stopped.
	_ = p.s.Call(ctx, "Page.stopLoading", nil, nil)
	select {
	case <-answered:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DismissDialog dismisses, never accepts, any open dialog, and waits for what
// waited for it. It is for before Claude is cut off.
func (d *Driver) DismissDialog(ctx context.Context) error {
	d.mu.Lock()
	var pages []*page
	if d.link != nil {
		for _, p := range d.link.pages {
			pages = append(pages, p)
		}
	}
	d.mu.Unlock()
	var errs []error
	for _, p := range pages {
		errs = append(errs, d.end(ctx, p))
	}
	return errors.Join(errs...)
}

func (d *Driver) closePage(ctx context.Context, l *link, p *page) {
	d.mu.Lock()
	p.closing = true
	d.mu.Unlock()
	_ = d.end(ctx, p)
	if l.c.Browser().CloseTarget(ctx, p.id) == nil {
		d.mu.Lock()
		delete(d.tabs, p.id)
		d.mu.Unlock()
	}
}

// closeTabs closes tabs without asking them, one that does not answer too.
func (d *Driver) closeTabs(ctx context.Context, l *link, tabs []cdp.TargetInfo) error {
	for _, t := range tabs {
		p, err := d.pageOf(ctx, l, t.TargetID)
		if errors.Is(err, errStuck) {
			continue
		}
		if err != nil {
			return err
		}
		d.closePage(ctx, l, p)
	}
	return nil
}

// newTab makes a blank tab of Claude's.
func (d *Driver) newTab(ctx context.Context, l *link, in string, window bool) (string, error) {
	id, err := l.c.Browser().CreateTarget(ctx, "about:blank", in, window)
	if err == nil {
		d.mu.Lock()
		d.tabOf(id).earlier = false
		d.mu.Unlock()
	}
	return id, err
}

// spare are the tabs that may be closed to make room, in turn, the blank ones
// first. One signed-in tab stays, or Chrome would end with the clean window.
func (d *Driver) spare(web []cdp.TargetInfo, not ...string) []cdp.TargetInfo {
	blank := map[string]bool{}
	for _, t := range web {
		blank[t.TargetID] = d.blank(t)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	turn := func(id string) (int, bool) {
		if blank[id] {
			return -1, true
		}
		return d.tabOf(id).turn()
	}
	signedIn := 0
	var may []cdp.TargetInfo
	for _, t := range web {
		if !d.isClean(t.BrowserContextID) {
			signedIn++
		}
		if _, ok := turn(t.TargetID); ok && !slices.Contains(not, t.TargetID) {
			may = append(may, t)
		}
	}
	slices.SortStableFunc(may, func(a, b cdp.TargetInfo) int {
		first, _ := turn(a.TargetID)
		second, _ := turn(b.TargetID)
		return first - second
	})
	return slices.DeleteFunc(may, func(t cdp.TargetInfo) bool {
		if d.isClean(t.BrowserContextID) {
			return false
		}
		if signedIn == 1 {
			return true
		}
		signedIn--
		return false
	})
}

// closeSpare closes tabs to make room, and says which.
func (d *Driver) closeSpare(ctx context.Context, l *link, tabs []cdp.TargetInfo) error {
	for _, t := range tabs {
		if d.blank(t) {
			continue
		}
		said := fmt.Sprintf("%s was closed to make room, as the browser has memory for %d tabs.", d.named(l, t, ""), maxTabs)
		d.mu.Lock()
		if k := d.tabOf(t.TargetID); k.theirs || k.filled {
			said += " Tell the person."
		}
		// Not one of those that a page can bring about, of which some are left out.
		d.notes = append(d.notes, said)
		d.mu.Unlock()
	}
	return d.closeTabs(ctx, l, tabs)
}

// roomForOne makes room for one more tab, or refuses and closes none.
func (d *Driver) roomForOne(ctx context.Context, l *link, web []cdp.TargetInfo) error {
	over := len(web) + 1 - maxTabs
	if over <= 0 {
		return nil
	}
	spare := d.spare(web)
	if over > len(spare) {
		first := ""
		d.mu.Lock()
		if d.lost != nil {
			first = "You are in no tab, so go to one with switch_tab first. "
		}
		d.mu.Unlock()
		return fmt.Errorf("%d tabs are open, and the browser has memory for %d. In this task the person had control of them, or you "+
			"filled in or pressed something there, or that may be so, and none was closed by itself. %sClose one with close_tab, where "+
			"it is the person's or filled in once they agree, and open the address again.\n%s",
			len(web), maxTabs, first, d.list(ctx, l, web, ""))
	}
	return d.closeSpare(ctx, l, spare[:over])
}

// makeRoom closes tabs after a page opened one more, which may be a payment and
// so stays, as does the tab that it came from.
func (d *Driver) makeRoom(ctx context.Context, l *link, p *page) error {
	d.mu.Lock()
	grew, opener := d.grew, p.opener
	d.grew = false
	d.mu.Unlock()
	if !grew {
		return nil
	}
	web, err := d.web(ctx, l)
	if err != nil {
		return err
	}
	over := len(web) - maxTabs
	if over <= 0 {
		return nil
	}
	spare := d.spare(web, p.id, opener)
	if over > len(spare) {
		d.note(fmt.Sprintf("Too many tabs are open: %d, where the browser has memory for %d, so Chrome may end a page at any "+
			"moment. Close one with close_tab: ask the person first where the tab is theirs or something is filled in.",
			len(web)-len(spare), maxTabs))
	}
	return d.closeSpare(ctx, l, spare[:min(over, len(spare))])
}

// web lists the pages there are, in both windows, by their numbers. It gives new
// ones a number, and forgets those that are gone.
func (d *Driver) web(ctx context.Context, l *link) ([]cdp.TargetInfo, error) {
	// Only what was there before Chrome is asked can be gone.
	gone := map[string]bool{}
	d.mu.Lock()
	for id := range l.pages {
		gone[id] = true
	}
	for id := range d.tabs {
		gone[id] = true
	}
	d.mu.Unlock()
	targets, err := l.c.Browser().GetTargets(ctx)
	if err != nil {
		return nil, err
	}
	l.c.Keep(targets)
	d.mu.Lock()
	defer d.mu.Unlock()
	// Chrome answers that it closes a page before the page is gone, so one that
	// is closing is known until it is no longer listed.
	for _, t := range targets {
		delete(gone, t.TargetID)
	}
	// Claude goes back from a tab that closed to the one that opened it.
	if p := l.pages[d.current]; p != nil && p.opener != "" && (p.closing || gone[p.id]) {
		d.current = p.opener
	}
	for id := range gone {
		delete(l.pages, id)
		delete(d.tabs, id)
	}
	var web []cdp.TargetInfo
	for _, t := range targets {
		p := l.pages[t.TargetID]
		if t.Type != "page" || ownPage(t.URL) || p != nil && p.closing {
			continue
		}
		// Chrome names a page that does not answer by where it was last sent.
		if p != nil && p.dialog != nil && p.dialog.unseen {
			t.URL = p.url
		}
		if known := d.tabOf(t.TargetID); known.n == 0 {
			d.lastTab++
			known.n = d.lastTab
			if was, ok := d.went[t.URL]; ok && known.earlier {
				known.earlier, known.theirs, known.filled, known.pressed = was.earlier, was.theirs, was.filled, was.pressed
				known.unsure = was.unsure
			}
		}
		web = append(web, t)
	}
	slices.SortFunc(web, func(a, b cdp.TargetInfo) int { return d.tabs[a.TargetID].n - d.tabs[b.TargetID].n })
	return web, nil
}

// pageOf is the set up page of a target.
func (d *Driver) pageOf(ctx context.Context, l *link, id string) (*page, error) {
	_, err := l.c.Session(ctx, id)
	if ctx.Err() != nil || errors.Is(err, cdp.ErrClosed) {
		return nil, cmp.Or(err, ctx.Err())
	}
	d.mu.Lock()
	p := l.pages[id]
	d.mu.Unlock()
	if err == nil && p != nil {
		return p, nil
	}
	// A tab that cannot be set up, as with a dialog left open, would jam every call.
	if !d.others(l, id) {
		if _, err := d.newTab(ctx, l, "", false); err != nil {
			return nil, err
		}
	}
	if err := l.c.Browser().CloseTarget(ctx, id); err != nil {
		return nil, err
	}
	d.mu.Lock()
	if p != nil {
		p.closing = true
	}
	d.mu.Unlock()
	d.note("A tab did not answer and was closed.")
	return nil, errStuck
}

// shown is the page Claude is on, or another where that one is gone.
func (d *Driver) shown(ctx context.Context, l *link) (p *page, err error) {
	for range 3 {
		if p, err = d.pick(ctx, l); !errors.Is(err, errStuck) {
			break
		}
	}
	if err == nil {
		err = d.load(ctx, l, p)
	}
	return p, err
}

func (d *Driver) pick(ctx context.Context, l *link) (*page, error) {
	web, err := d.web(ctx, l)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	current := d.current
	d.mu.Unlock()
	pick := ""
	for _, t := range web {
		d.mu.Lock()
		clean := d.isClean(t.BrowserContextID)
		d.mu.Unlock()
		switch {
		case t.TargetID == current:
			return d.pageOf(ctx, l, current)
		case pick == "" && !clean:
			pick = t.TargetID
		}
	}
	if pick == "" && len(web) > 0 {
		pick = web[0].TargetID
	}
	if len(web) > 1 {
		pick = cmp.Or(d.front(ctx, l, web), pick)
	}
	if pick == "" {
		if pick, err = d.newTab(ctx, l, "", false); err != nil {
			return nil, err
		}
	}
	d.mu.Lock()
	d.current = pick
	d.mu.Unlock()
	return d.pageOf(ctx, l, pick)
}

// front is the signed-in tab that is on the screen, "" where none says so.
func (d *Driver) front(ctx context.Context, l *link, web []cdp.TargetInfo) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for _, t := range web {
		d.mu.Lock()
		p, clean := l.pages[t.TargetID], d.isClean(t.BrowserContextID)
		skip := p == nil || clean || p.empty
		d.mu.Unlock()
		if skip {
			continue
		}
		var visible bool
		short, stop := context.WithTimeout(ctx, 500*time.Millisecond)
		err := d.onDocument(short, p, `function() { return this.visibilityState === 'visible' }`, &visible)
		stop()
		if err == nil && visible {
			return t.TargetID
		}
	}
	return ""
}

// raise brings a tab to the front of the screen.
func (d *Driver) raise(ctx context.Context, l *link, id string) error {
	err := l.c.Browser().ActivateTarget(ctx, id)
	if err == nil {
		d.mu.Lock()
		d.top = id
		d.mu.Unlock()
	}
	return err
}

// frame is a document of a session.
type frame struct {
	ID       string `json:"id"`
	Loader   string `json:"loaderId"`
	URL      string `json:"url"`
	Fragment string `json:"urlFragment"`
	Origin   string `json:"securityOrigin"`
	// Failed is the address that did not load, where another page is shown for it.
	Failed string `json:"unreachableUrl"`
	unkept bool   // as in page
}

type frameTree struct {
	Frame    frame       `json:"frame"`
	Children []frameTree `json:"childFrames"`
}

func (t frameTree) find(id string) *frame {
	if t.Frame.ID == id {
		return &t.Frame
	}
	for _, c := range t.Children {
		if f := c.find(id); f != nil {
			return f
		}
	}
	return nil
}

// around is the frame that holds another, "" for none.
func (t frameTree) around(id string) string {
	for _, c := range t.Children {
		if c.Frame.ID == id {
			return t.Frame.ID
		}
		if around := c.around(id); around != "" {
			return around
		}
	}
	return ""
}

func (d *Driver) frames(ctx context.Context, p *page, s *cdp.Session) (frameTree, error) {
	var r struct {
		FrameTree frameTree `json:"frameTree"`
	}
	err := d.call(ctx, p, func(ctx context.Context) error { return s.Call(ctx, "Page.getFrameTree", nil, &r) })
	if err != nil {
		// The call may still be filling r.
		return frameTree{}, err
	}
	return r.FrameTree, nil
}

// notLoaded is for a page of Chrome's own in place of the one asked for.
type notLoaded struct {
	address string
	unkept  bool
}

func (n *notLoaded) Error() string {
	if n.unkept {
		return "this page was the answer to a form, at " + quote(n.address) + ", and Chrome did not keep it: the form was sent, " +
			"and only its answer is gone. Before you send anything again, look what came of it, as in the site's own list " +
			"of orders, bookings or messages."
	}
	if n.address == "" {
		return "this page did not load"
	}
	return "this page did not load: " + quote(n.address) + " could not be reached, or gave no page. The address may be wrong, " +
		"its site may be down, or it is inside a private network, which this browser does not open."
}

// document is the top document of a page, and notes of one that did not load why.
func (d *Driver) document(ctx context.Context, p *page) (f frame, err error) {
	for range 3 { // it may leave while it is asked
		var t frameTree
		if t, err = d.frames(ctx, p, p.s); err != nil {
			return frame{}, err
		}
		f = t.Frame
		f.URL += f.Fragment
		if f.Failed == "" {
			return f, nil
		}
		if err = d.onDocument(ctx, p, isUnkept, &f.unkept); err == nil {
			break
		}
	}
	if err != nil {
		return frame{}, err
	}
	d.mu.Lock()
	p.failed, p.unkept, p.loaded = f.Failed, f.unkept, false
	d.mu.Unlock()
	return f, nil
}

// isUnkept looks for the error's code, which Chrome's page says in every language.
const isUnkept = `async function() {
	if (this.readyState !== 'complete') await new Promise(done => this.defaultView.addEventListener('load', done))
	return this.body.innerText.includes('ERR_CACHE_MISS')
}`

// check is the second lock: before anything of a signed-in page is given or
// touched, its top document must be of an added site. It returns that document.
func (d *Driver) check(ctx context.Context, p *page) (frame, error) {
	d.mu.Lock()
	clean := d.isClean(p.context)
	open := p.dialog != nil
	known, empty := p.url, p.empty
	d.mu.Unlock()
	var f frame
	if !open && !empty {
		var err error
		if f, err = d.document(ctx, p); err != nil && !errors.Is(err, cdp.ErrCrashed) {
			return f, err
		}
		if f.URL == "" && f.Failed == "" {
			f.URL = known // Chrome loads a tab that it brought back only once it is shown
		}
	}
	crash := p.s.Crashed()
	if open || empty || crash {
		// The page answers nothing then.
		f = frame{URL: known}
		if known == "" {
			f.URL = "about:blank"
		}
	}
	if err := d.allowed(f, clean); err != nil || !crash {
		return f, err
	}
	return f, &crashed{d.veil().whole(f.URL)}
}

// allowed says whether a document may be given or touched.
func (d *Driver) allowed(f frame, clean bool) error {
	switch {
	case f.Failed != "" || strings.HasPrefix(f.URL, "chrome-error:"):
		if clean || d.added(f.Failed) {
			return &notLoaded{d.veil().mask(f.Failed), f.unkept}
		}
		return &notLoaded{siteOf(f.Failed), f.unkept}
	case clean, strings.HasPrefix(f.URL, "chrome://new"):
		return nil
	case f.URL == "about:blank" || strings.HasPrefix(f.URL, "blob:"):
		// Such a page is of whoever made it.
		if (f.Origin == "" || f.Origin == "://" || f.Origin == "null") && f.URL == "about:blank" {
			return nil
		}
		if d.added(f.Origin) {
			return nil
		}
		return &Blocked{Site: siteOf(f.Origin)}
	case d.added(f.URL):
		return nil
	}
	return &Blocked{Site: siteOf(f.URL)}
}

// Where is the address of the page Claude is on, and whether it is in the clean
// window. It is "" when not known, as while no connection stands, and never waits.
func (d *Driver) Where() (address string, clean bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	l := d.live()
	if l == nil {
		return "", false
	}
	p := l.pages[d.current]
	if p == nil {
		return "", false
	}
	return p.url, d.isClean(p.context)
}

// Front is the page on the screen, which one that a page has opened may cover
// Claude's with, and whether it is in the clean window. Its address is "" when not
// known. It never waits.
func (d *Driver) Front() (page wire.Page, clean bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	l := d.live()
	if l == nil {
		return page, false
	}
	p := l.pages[d.top]
	// A blank page is of the one that opened it, and one that closes gives way to it.
	for p != nil && p.opener != "" && (p.over() || p.url == "" || isBlank(p.url)) {
		p = l.pages[p.opener]
	}
	if p == nil || p.over() {
		p = l.pages[d.current]
	}
	if p == nil {
		return page, false
	}
	return wire.Page{URL: cmp.Or(p.failed, p.url), Loaded: p.loaded}, d.isClean(p.context)
}

// over says a page is gone, or about to be.
func (p *page) over() bool {
	select {
	case <-p.s.Gone():
		return true
	default:
		return p.closing
	}
}

// Opened says Claude opened an address in the tab with this target id, so that it
// is no longer the page that another one opened. It never waits.
func (d *Driver) Opened(target string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.tabs[target]
	return t != nil && t.opened
}

// Tab is the address of the page Claude is on, and the target id of its tab,
// which is "" in the clean window: that is no tab for the person. After a new
// start of Chrome it is the address of the page that went with the clean window,
// or none: any other came back by itself. It waits only where the connection was
// cut since, and must be made again to know.
func (d *Driver) Tab(ctx context.Context) (address, target string, err error) {
	d.mu.Lock()
	cut := (d.current != "" || d.lost != nil) && d.live() == nil
	d.mu.Unlock()
	if cut {
		ctx, done, err := d.begin(ctx)
		if err != nil {
			return "", "", err
		}
		defer done()
		if _, err := d.connected(ctx); err != nil {
			return "", "", err
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	l := d.live()
	if l == nil {
		return "", "", nil
	}
	p := l.pages[d.current]
	switch {
	case p == nil && d.lost != nil:
		return d.lost.address, "", nil
	case p == nil:
		return "", "", nil
	case d.isClean(p.context):
		return p.url, "", nil
	}
	return p.url, p.id, nil
}

// Attach connects anew, after a hand-back: it goes to the tab with this target
// id, the one the person left, and closes the other signed-in tabs on sites not
// added. All that stay are the person's from then on, and that tab and those that
// came meanwhile are of the task at hand.
// An address would not do for an id: several tabs may be at one. Claude is told
// when the tab is not known.
func (d *Driver) Attach(ctx context.Context, target string) error {
	ctx, done, err := d.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	d.Detach()
	before := map[string]bool{}
	d.mu.Lock()
	d.lost = nil // the person saw what there is now
	for id, t := range d.tabs {
		before[id] = t.n > 0
	}
	d.mu.Unlock()
	l, err := d.connected(ctx)
	if err != nil {
		return err
	}
	web, err := d.web(ctx, l)
	if err != nil {
		return err
	}
	web = slices.DeleteFunc(web, func(t cdp.TargetInfo) bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.isClean(t.BrowserContextID)
	})
	// Where none is known, Chrome was started again, and brought most of them back.
	anew := len(before) > 0 && !slices.ContainsFunc(web, func(t cdp.TargetInfo) bool { return before[t.TargetID] })
	d.mu.Lock()
	for _, t := range web {
		// Whatever was there while they had control they may have used, and nothing tells.
		k := d.tabOf(t.TargetID)
		k.theirs, k.unsure = true, false
		if t.TargetID == target || !before[t.TargetID] || !k.earlier {
			k.earlier = anew && t.TargetID != target
		}
	}
	d.mu.Unlock()
	left := ""
	if slices.ContainsFunc(web, func(t cdp.TargetInfo) bool { return t.TargetID == target }) {
		left = target
		// A page may have opened another in front of it since.
		if err := d.raise(ctx, l, left); err != nil {
			return err
		}
	}
	other := slices.DeleteFunc(slices.Clone(web), func(t cdp.TargetInfo) bool {
		return t.TargetID == left || d.added(t.URL) || isBlank(t.URL)
	})
	if len(other) == len(web) {
		if left, err = d.newTab(ctx, l, "", false); err != nil {
			return err
		}
	}
	if left == "" && len(web)-len(other) > 1 {
		d.note("Which tab the person left could not be told, so this may be another one. Look at the list of tabs, " +
			"and ask the person if it is not clear, before you go on.")
	}
	d.mu.Lock()
	d.current = left
	d.mu.Unlock()
	if len(other) > 0 {
		// Not where they were: that is the person's own.
		d.note(fmt.Sprintf("When the person gave the browser back, %d tab(s) on sites they did not add were closed.", len(other)))
	}
	return d.closeTabs(ctx, l, other)
}

// DisposeClean ends the clean window, and all it remembers.
func (d *Driver) DisposeClean(ctx context.Context) error {
	ctx, done, err := d.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return d.disposeClean(ctx)
}

func (d *Driver) disposeClean(ctx context.Context) error {
	d.mu.Lock()
	open := d.clean != ""
	d.mu.Unlock()
	if open {
		if err := d.endClean(ctx); err != nil {
			return err
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	// Not before, as Claude goes on where the window could not be closed.
	if d.lost != nil {
		d.lost.address = ""
	}
	return nil
}

func (d *Driver) endClean(ctx context.Context) error {
	// Dialling disposes of every context but the task's own.
	l, err := d.connected(ctx)
	if err != nil {
		return err
	}
	d.mu.Lock()
	clean := d.clean
	var pages []*page
	for _, p := range l.pages {
		if d.isClean(p.context) {
			p.closing = true
			pages = append(pages, p)
		}
	}
	d.mu.Unlock()
	if clean == "" {
		return nil
	}
	for _, p := range pages {
		if err := d.end(ctx, p); err != nil {
			return err
		}
	}
	if err := l.c.Browser().DisposeBrowserContext(ctx, clean); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.clean = ""
	for _, p := range pages {
		delete(d.tabs, p.id)
		if d.current == p.id {
			d.current = ""
		}
	}
	return nil
}

// Close ends the task: the clean window goes, and every tab of the task that is
// free. It lists the tabs that stay. They are there for the person to go on with,
// until a later task needs the room.
func (d *Driver) Close(ctx context.Context) (kept string, err error) {
	ctx, done, err := d.begin(ctx)
	if err == nil {
		defer done()
	}
	defer func() {
		// Also where something above failed, or they would fill the browser for good.
		d.mu.Lock()
		defer d.mu.Unlock()
		d.closes++
		for _, t := range d.tabs {
			t.earlier = true
		}
		for address, t := range d.went {
			t.earlier = true
			d.went[address] = t
		}
		// The next task has lost nothing.
		d.lost = nil
		if err != nil {
			d.current = ""
		}
	}()
	if err != nil {
		return "", err
	}
	if err := d.disposeClean(ctx); err != nil {
		return "", err
	}
	l, err := d.connected(ctx)
	if err != nil {
		return "", err
	}
	web, err := d.web(ctx, l)
	if err != nil {
		return "", err
	}
	var free, stay []cdp.TargetInfo
	d.mu.Lock()
	for _, t := range web {
		if k := d.tabOf(t.TargetID); !k.earlier && k.free() {
			free = append(free, t)
		} else {
			stay = append(stay, t)
		}
	}
	d.mu.Unlock()
	last := ""
	if len(stay) == 0 {
		// Chrome ends with its last tab.
		shown, err := d.shown(ctx, l)
		if err != nil {
			return "", err
		}
		last = shown.id
		free = slices.DeleteFunc(free, func(t cdp.TargetInfo) bool { return t.TargetID == last })
	}
	d.mu.Lock()
	d.current = last
	d.mu.Unlock()
	kept = d.list(ctx, l, stay, "")
	if err := d.closeTabs(ctx, l, free); err != nil {
		return "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.notes = nil
	clear(d.refs)
	clear(d.byRef)
	return kept, nil
}

const longestQuote = 500 // characters

// quote makes a page's words one quoted string, which cannot pass for ours. It
// cuts a long one, so it is for names and titles.
func quote(s string) string {
	if p := pieces(s); len(p) > 1 {
		s = p[0] + "…"
	}
	return strconv.Quote(s)
}

// quoteLong is quote for words that must not be lost.
func quoteLong(s string) string {
	const most = 20
	p := pieces(s)
	quoted := make([]string, 0, min(len(p), most))
	for i, piece := range p {
		if i == most {
			quoted[i-1] += " (it goes on)"
			break
		}
		quoted = append(quoted, strconv.Quote(piece))
	}
	return strings.Join(quoted, " ")
}

// pieces cuts a text into what one quoted string may hold, between words where
// there are any.
func pieces(s string) []string {
	var list []string
	for {
		end, space, n := len(s), 0, 0
		for i, r := range s {
			if n == longestQuote {
				end = i
				break
			}
			if r == ' ' {
				space = i + 1
			}
			n++
		}
		if end == len(s) {
			return append(list, s)
		}
		if space > end/2 {
			end = space
		}
		list = append(list, s[:end])
		s = s[end:]
	}
}
