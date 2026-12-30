// Package wheel decides who has control of the browser: Claude, the person, or
// nobody while it is locked.
package wheel

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"browser-mcp/internal/view"
	"browser-mcp/internal/wire"
)

// Hand is what the wheel needs of the browser's container.
type Hand interface {
	// Claude lets Claude's relay in, or cuts it and returns once nothing of
	// Claude's can still land.
	Claude(ctx context.Context, in bool) error
	Restart(ctx context.Context) error
	// Wake has Chrome started if it sleeps, and Sleep ends it until then.
	Wake(ctx context.Context) error
	Sleep(ctx context.Context) error
	// Up returns when Chrome is up.
	Up(ctx context.Context) error
	// Open opens an address in the signed-in window, or shows the tab named.
	Open(ctx context.Context, o wire.OpenRequest) error
	State(ctx context.Context) (wire.State, error)
}

// Drive is what the wheel needs of Claude's control.
type Drive interface {
	// Page is the address of the page Claude is on, and DevTools' name for its
	// tab. Each is empty when there is none, the tab in the clean window too.
	Page(ctx context.Context) (address, target string, err error)
	// DismissDialog dismisses a page's open dialog, never accepting it.
	DismissDialog(ctx context.Context) error
	// CloseClean disposes of the clean window, and does nothing when there is none.
	CloseClean(ctx context.Context) error
	// Attach picks up the tab the person left, after a hand-back. target is
	// DevTools' name for it, "" when not known.
	Attach(ctx context.Context, target string) error
	// Rest lets go of Chrome, which is about to sleep.
	Rest(ctx context.Context)
	// Holds says that a tab shows what Claude typed in it, which a sleep loses.
	Holds(ctx context.Context) bool
}

// Why a call is refused.
var (
	ErrBusy      = errors.New("another conversation is using the browser")
	ErrPerson    = errors.New("the person has control")
	ErrLocked    = errors.New("the browser is locked")
	ErrEnded     = errors.New("the task has ended")
	ErrNotYours  = errors.New("this page does not have control")
	ErrNotLocked = errors.New("the browser is not locked")
	// ErrSite is for a site asked for that the task was not led to, or that is none.
	ErrSite    = errors.New("the task was not led to such a site")
	errAddress = errors.New("not a web address")
)

// Waited is how a wait for the person ended.
type Waited string

// The ends of a wait.
const (
	Given  Waited = "given"
	Theirs Waited = "theirs"
	NotYet Waited = "not yet"
)

const (
	taskIdle   = 20 * time.Minute
	linkLife   = time.Hour
	personIdle = time.Hour
	// restAfter is how long after its last use Chrome is put to sleep.
	restAfter = 5 * time.Minute
	// upLimit is how long a new task waits for Chrome, within what its first call may take.
	upLimit     = 30 * time.Second
	changeLimit = 40 * time.Second
	// settleLimit bounds the wait for Claude's calls to end and for what is
	// tidied before a cut, which goes ahead without them.
	settleLimit = 5 * time.Second
	// cutLimit is how long hand may take to cut Claude off.
	cutLimit = 25 * time.Second
)

type call struct {
	cancel context.CancelCauseFunc
	done   chan struct{}
	why    error // set when the wheel ended it
}

type link struct {
	id, url, target string
	asked           []string
	at              time.Time
}

// Wheel is who has control. Its methods are safe to use at once.
type Wheel struct {
	path   string
	hand   Hand
	drive  Drive
	now    func() time.Time
	settle time.Duration

	// Returning, when set, runs once Claude is let in again and before any call of
	// its own gets through. Set it before Start. It cannot fail the change.
	Returning func(context.Context)

	// act is held through every change of control, so that there is one at a time.
	act sync.Mutex

	// mu guards what follows, and is never held over a call out.
	mu     sync.Mutex
	holder wire.Holder
	// moving is where control is going while a change is under way.
	moving wire.Holder
	sites  []string
	asked  []string // the sites a hand-back adds besides the one on screen
	failed bool
	// loads says, by loadsAs, whether a page was seen to load since the person took
	// over, or only to fail. It is nil after a restart, when nobody can tell.
	loads map[string]bool

	page      string // the person's page in control
	connected map[string]int
	touched   time.Time // the person's last touch
	before    time.Time // the last use of the browser before this start
	marked    time.Time // when a use was last noted for the next start
	left      time.Time // when a page of the person's last disconnected
	woken     time.Time
	kept      time.Time // when a task ended and left something typed for the person
	asleep    bool      // Chrome was put to sleep and not woken since

	task   string
	called time.Time
	passed []string // the sites the task was led to
	link   link
	handed bool // handed back since the last link or take
	calls  map[*call]struct{}

	changed chan struct{}
}

// New reads what was saved at path. Call Start before serving.
func New(path string, hand Hand, drive Drive, now func() time.Time) *Wheel {
	s := load(path)
	w := &Wheel{
		path: path, hand: hand, drive: drive, now: now, settle: settleLimit,
		holder: s.Holder, asked: s.Asked, sites: s.Sites, before: lastUse(path),
		connected: map[string]int{}, calls: map[*call]struct{}{}, changed: make(chan struct{}),
	}
	if w.holder == wire.HolderPerson {
		w.touched = now()
	}
	return w
}

// Start cuts whatever an earlier run let in, and lets Claude in if it has
// control. It may be called again when hand has restarted.
func (w *Wheel) Start(ctx context.Context) error {
	w.act.Lock()
	defer w.act.Unlock()
	if err := w.hand.Claude(ctx, false); err != nil {
		return err
	}
	if w.Holder() == wire.HolderClaude {
		if err := w.hand.Claude(ctx, true); err != nil {
			return err
		}
	}
	w.mu.Lock()
	w.asleep = false // for all that is known
	needed := w.holder != wire.HolderLocked && len(w.connected) > 0 || w.holder == wire.HolderClaude && w.alive()
	w.mu.Unlock()
	if !needed {
		return nil
	}
	return w.wake(ctx) // a hand that has restarted sleeps
}

// Wake has Chrome started for a page of the person's, unless the browser is locked.
func (w *Wheel) Wake(ctx context.Context) error {
	w.act.Lock()
	defer w.act.Unlock()
	if w.Holder() == wire.HolderLocked {
		return nil
	}
	ctx, cancel := whole(ctx)
	defer cancel()
	return w.wake(ctx)
}

// wake starts Chrome if it sleeps, and does not wait until it is up. act is held.
func (w *Wheel) wake(ctx context.Context) error {
	w.mu.Lock()
	w.asleep, w.woken = false, w.now()
	w.mu.Unlock()
	return w.hand.Wake(ctx)
}

// up is wake, and waits. act is held.
func (w *Wheel) up(ctx context.Context) error {
	if err := w.wake(ctx); err != nil {
		return err
	}
	return w.hand.Up(ctx)
}

// Holder is who has control.
func (w *Wheel) Holder() wire.Holder {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.holder
}

// Changed is closed at the next change of anything View shows.
func (w *Wheel) Changed() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.changed
}

func (w *Wheel) signal() {
	close(w.changed)
	w.changed = make(chan struct{})
}

// View is what one of the person's pages is told.
type View struct {
	Holder wire.Holder
	Mine   bool
	Failed bool
	// Adds are the sites, not added yet, that a hand-back would add now.
	Adds []string
}

// View is for the page with this id, with screen the page in front, nil when not known.
func (w *Wheel) View(page string, screen *wire.Page) View {
	w.mu.Lock()
	defer w.mu.Unlock()
	v := View{Holder: w.holder, Mine: w.inControl(page), Failed: w.failed, Adds: []string{}}
	if w.holder == wire.HolderPerson {
		v.Adds = w.adds(screen)
	}
	return v
}

// Mine says the page has control, so that its touches count.
func (w *Wheel) Mine(page string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.mine(page)
}

// Touches stop counting as soon as control starts to move, before the page stops being named.
func (w *Wheel) mine(page string) bool { return w.moving == "" && w.inControl(page) }

func (w *Wheel) inControl(page string) bool {
	return w.holder == wire.HolderPerson && page != "" && w.page == page
}

// Added says the site, a registrable domain, is one Claude may use signed in.
func (w *Wheel) Added(site string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Contains(w.sites, strings.TrimSuffix(strings.ToLower(site), "."))
}

func (w *Wheel) adds(screen *wire.Page) []string {
	if screen != nil && w.loads != nil {
		of := loadsAs(siteOf(screen.URL))
		w.loads[of] = w.loads[of] || screen.Loaded
	}
	adds := []string{}
	add := func(site string) {
		loaded, known := w.loads[loadsAs(site)]
		if site != "" && (loaded || !known) && !slices.Contains(w.sites, site) && !slices.Contains(adds, site) {
			adds = append(adds, site)
		}
	}
	for _, site := range w.asked {
		add(site)
	}
	// A pop-up window is mostly a sign-in or a payment of the page behind it.
	if screen != nil && !screen.Window {
		add(onScreen(screen.URL, w.asked))
	}
	return adds
}

// siteOf is the registrable domain of a web address, empty for anything else.
func siteOf(raw string) string {
	lower := strings.ToLower(raw)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return ""
	}
	a := view.Address(raw)
	if a == nil {
		return ""
	}
	return strings.TrimSuffix(a.Site, ".")
}

// typedAddress is what the person typed, as an address to open.
func typedAddress(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", errAddress
	}
	return u.String(), nil
}

// alive says the task still holds the browser.
func (w *Wheel) alive() bool {
	return w.task != "" &&
		(w.holder == wire.HolderPerson || w.linkLive() || w.now().Sub(w.called) < taskIdle)
}

func (w *Wheel) linkLive() bool { return w.link.id != "" && w.now().Sub(w.link.at) < linkLife }

// refusal is why nothing of Claude's is let through now, or nil.
func (w *Wheel) refusal() error {
	switch {
	case w.holder == wire.HolderLocked || w.moving == wire.HolderLocked:
		return ErrLocked
	case w.holder == wire.HolderPerson || w.moving == wire.HolderPerson:
		return ErrPerson
	}
	return nil
}

func (w *Wheel) whose(task string) error {
	switch {
	case w.alive() && task == w.task:
		return nil
	case w.alive():
		return ErrBusy
	}
	return ErrEnded
}

// Begin starts a task and gives its word.
func (w *Wheel) Begin(ctx context.Context) (string, error) {
	w.act.Lock()
	defer w.act.Unlock()
	ctx, cancel := whole(ctx)
	defer cancel()
	w.mu.Lock()
	err := w.refusal()
	if err == nil && w.alive() {
		err = ErrBusy
	}
	if err == nil {
		w.endTask()
	}
	w.mu.Unlock()
	if err != nil {
		return "", err
	}
	up, stop := context.WithTimeout(ctx, upLimit)
	defer stop()
	if err := w.up(up); err != nil {
		return "", err
	}
	if err := w.closeClean(ctx); err != nil {
		return "", err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.task, w.called = rand.Text(), w.now()
	return w.task, nil
}

// Use guards a call of Claude's. The call runs under the context given, which
// ends when control is taken. done must be called when it is over, and says why
// it was stopped, if it was: its result is then not to be given out.
func (w *Wheel) Use(ctx context.Context, task string) (context.Context, func() error, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	err := w.refusal()
	if err == nil {
		err = w.whose(task)
	}
	if err != nil {
		return nil, nil, err
	}
	w.called = w.now()
	w.mark()
	ctx, cancel := context.WithCancelCause(ctx)
	c := &call{cancel: cancel, done: make(chan struct{})}
	w.calls[c] = struct{}{}
	return ctx, func() error {
		w.mu.Lock()
		defer w.mu.Unlock()
		if _, ok := w.calls[c]; ok {
			delete(w.calls, c)
			close(c.done)
			cancel(nil)
			if task == w.task {
				w.called = w.now()
			}
		}
		return c.why
	}, nil
}

// Passed notes an address that Claude's page goes to, or tries to.
func (w *Wheel) Passed(address string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pass(address)
}

func (w *Wheel) pass(address string) {
	if site := siteOf(address); site != "" && !slices.Contains(w.passed, site) {
		w.passed = append(w.passed, site)
	}
}

// stopCalls ends every call of Claude's and returns those still to finish.
func (w *Wheel) stopCalls(why error) []chan struct{} {
	var running []chan struct{}
	for c := range w.calls {
		c.why = why
		c.cancel(why)
		running = append(running, c.done)
	}
	return running
}

func (w *Wheel) endTask() {
	w.stopCalls(ErrEnded)
	w.task, w.passed, w.link, w.handed = "", nil, link{}, false
	if w.now().Sub(w.touched) >= taskIdle {
		// Nobody has used it lately but the task.
		_ = os.Remove(w.path + markSuffix)
		w.marked = time.Time{}
	}
}

// closeClean restarts Chrome when the clean window will not go, which ends it.
func (w *Wheel) closeClean(ctx context.Context) error {
	tidy, cancel := context.WithTimeout(ctx, w.settle)
	defer cancel()
	if err := w.drive.CloseClean(tidy); err != nil {
		return w.hand.Restart(ctx)
	}
	return nil
}

// Finish ends the task and forgets its clean window.
func (w *Wheel) Finish(ctx context.Context, task string) error {
	w.act.Lock()
	defer w.act.Unlock()
	w.mu.Lock()
	err := w.refusal()
	if err == nil {
		err = w.whose(task)
	}
	if err == nil {
		w.endTask()
		w.signal()
	}
	w.mu.Unlock()
	if err != nil {
		return err
	}
	ctx, cancel := whole(ctx)
	defer cancel()
	w.keepTyped(ctx)
	return w.closeClean(ctx)
}

// keepTyped notes whether the task that ended left something typed for the person. act is held.
func (w *Wheel) keepTyped(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, w.settle)
	defer cancel()
	if w.drive.Holds(ctx) {
		w.mu.Lock()
		w.kept = w.now()
		w.mu.Unlock()
	}
}

// Sweep ends a task left alone too long, and puts Chrome to sleep once nobody has
// used it for a while. The gate calls it every minute.
func (w *Wheel) Sweep(ctx context.Context) error {
	w.act.Lock()
	defer w.act.Unlock()
	w.mu.Lock()
	ended := w.task != "" && !w.alive()
	if ended {
		w.endTask()
		w.signal()
	}
	w.mu.Unlock()
	ctx, cancel := whole(ctx)
	defer cancel()
	if ended {
		w.keepTyped(ctx)
	}
	w.mu.Lock()
	// While locked Claude cannot reach Chrome. Unlock closes the window.
	ended = ended && w.holder == wire.HolderClaude
	quiet := !w.asleep && w.quiet()
	w.mu.Unlock()
	switch {
	case quiet:
		return w.rest(ctx)
	case ended:
		return w.closeClean(ctx)
	}
	return nil
}

// quiet says that nobody uses the browser, nor did a while ago. A sleep keeps
// logins and tabs, but not what was typed on a page: what Claude left there for the
// person has the hour that they have in control. w.mu is held.
func (w *Wheel) quiet() bool {
	watched := len(w.connected) > 0 && w.holder != wire.HolderLocked
	held := w.alive()
	if w.holder == wire.HolderPerson {
		held = w.now().Sub(w.touched) < personIdle
	}
	if w.moving != "" || watched || held || w.now().Sub(w.kept) < personIdle {
		return false
	}
	for _, used := range []time.Time{w.called, w.touched, w.before, w.left, w.woken} {
		if w.now().Sub(used) < restAfter {
			return false
		}
	}
	return true
}

// rest puts Chrome to sleep. Whoever wants it meanwhile waits for act. act is held.
func (w *Wheel) rest(ctx context.Context) error {
	tidy, cancel := context.WithTimeout(ctx, w.settle)
	defer cancel()
	w.drive.Rest(tidy)
	if err := w.hand.Sleep(ctx); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asleep = true
	return nil
}

// Ask makes the id of a link for the person, whom the task needs on a site, given
// by its host or an address. Claude keeps control until their page sends it.
func (w *Wheel) Ask(ctx context.Context, task, site string) (string, error) {
	ctx, done, err := w.Use(ctx, task)
	if err != nil {
		return "", err
	}
	address, target := w.claudes(ctx) // with none, the link opens the page on what is there
	if err := done(); err != nil {
		return "", err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.refusal(); err != nil {
		return "", err
	}
	if err := w.whose(task); err != nil {
		return "", err
	}
	w.pass(address)
	asked, err := w.asks(site)
	if err != nil {
		return "", err
	}
	w.link, w.handed = link{id: rand.Text(), url: address, target: target, asked: asked, at: w.now()}, false
	return w.link.id, nil
}

// asks are the sites that a hand-back adds when Claude asks for one.
func (w *Wheel) asks(named string) ([]string, error) {
	address, err := typedAddress(named)
	if err != nil {
		return nil, ErrSite
	}
	site := siteOf(address)
	// An ending alone and a bare address of a machine have no name of their own.
	if _, err := publicsuffix.EffectiveTLDPlusOne(site); err != nil {
		return nil, ErrSite
	}
	if of, _ := provider(site); !ofProvider(w.passed, of) {
		return nil, ErrSite
	}
	return asking(site, w.passed), nil
}

// Wait waits, for d at most, for the person to hand back.
func (w *Wheel) Wait(ctx context.Context, task string, d time.Duration) (Waited, error) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for over := false; ; {
		w.mu.Lock()
		err := w.refusal()
		switch {
		case errors.Is(err, ErrPerson) && task != "" && task == w.task:
			err = nil
		case err == nil:
			err = w.whose(task)
		}
		if err != nil {
			w.mu.Unlock()
			return "", err
		}
		w.called = w.now()
		w.mark()
		theirs, given, changed := w.refusal() != nil, w.handed, w.changed
		w.mu.Unlock()
		switch {
		case !theirs && given:
			return Given, nil
		case over && theirs:
			return Theirs, nil
		case over:
			return NotYet, nil
		}
		select {
		case <-changed:
		case <-timer.C:
			over = true
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// Hello is a page of the person's connecting, with the id from Claude's link if
// it came by one. Gone must follow when it disconnects.
func (w *Wheel) Hello(ctx context.Context, page, ask string) error {
	w.mu.Lock()
	w.connected[page]++
	if w.failed {
		w.failed = false
		w.signal()
	}
	if w.holder == wire.HolderPerson && w.connected[w.page] == 0 {
		w.page, w.touched = page, w.now()
		w.signal()
	}
	byLink := w.holder == wire.HolderClaude && w.linked(ask)
	w.mu.Unlock()
	if !byLink {
		return nil
	}
	return w.take(ctx, page, "", ask)
}

func (w *Wheel) linked(id string) bool {
	return w.linkLive() && subtle.ConstantTimeCompare([]byte(id), []byte(w.link.id)) == 1
}

// Gone is a page disconnecting. It changes nothing about who has control.
func (w *Wheel) Gone(page string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.connected[page]--; w.connected[page] <= 0 {
		delete(w.connected, page)
		w.left = w.now()
	}
}

// Touch notes that the person is at the browser.
func (w *Wheel) Touch() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.touched = w.now()
	w.mark()
}

// Take gives the person control, on this page, at the address they typed or,
// with none, on the page Claude is on. In control already, it opens the address.
func (w *Wheel) Take(ctx context.Context, page, address string) error {
	return w.take(ctx, page, address, "")
}

func (w *Wheel) take(ctx context.Context, page, typed, ask string) error {
	w.act.Lock()
	defer w.act.Unlock()
	ctx, cancel := whole(ctx)
	defer cancel()

	w.mu.Lock()
	byLink := ask != ""
	switch {
	case byLink && (w.holder != wire.HolderClaude || !w.linked(ask)):
		// The link was used or replaced while this one waited.
		w.mu.Unlock()
		return nil
	case w.holder == wire.HolderLocked:
		w.mu.Unlock()
		return ErrLocked
	case w.holder == wire.HolderPerson && typed != "" && w.inControl(page):
		w.mu.Unlock()
		return w.goTo(ctx, typed)
	case w.holder == wire.HolderPerson:
		w.page, w.failed, w.touched = page, false, w.now()
		w.signal()
		w.mu.Unlock()
		return nil
	}
	address, target, asked, ended := w.link.url, w.link.target, w.link.asked, w.task == ""
	w.mu.Unlock()

	if typed != "" {
		var err error
		if address, err = typedAddress(typed); err != nil {
			return w.fail(err)
		}
		target, asked = "", asking(siteOf(address), nil)
	}
	w.tidy(ctx, w.leave(wire.HolderPerson))
	if typed == "" && !byLink {
		if !ended {
			address, target = w.claudes(ctx)
		}
		w.mu.Lock()
		if !w.linkLive() { // so no request of Claude's says what it needs
			asked = asking(onScreen(address, nil), w.passed)
		}
		w.mu.Unlock()
	}
	if err := w.closeClean(ctx); err != nil {
		return w.fail(err)
	}

	loads := map[string]bool{}
	if s, err := w.hand.State(ctx); err == nil && s.Page != nil && s.Page.Loaded {
		loads[loadsAs(siteOf(s.Page.URL))] = true
	}
	if err := w.cut(ctx, wire.HolderPerson, asked); err != nil {
		return w.fail(err)
	}
	w.mu.Lock()
	w.holder, w.moving, w.failed = wire.HolderPerson, "", false
	w.asked, w.page, w.touched, w.loads = asked, page, w.now(), loads
	w.link, w.handed = link{}, false
	w.signal()
	w.mu.Unlock()

	// The person has control from here, whether or not the page opens.
	site := siteOf(address)
	if site == "" {
		return nil
	}
	o := wire.OpenRequest{URL: address}
	if target != "" {
		o.Target, o.Site = target, site
	}
	return w.open(ctx, o)
}

func (w *Wheel) open(ctx context.Context, o wire.OpenRequest) error {
	if err := w.up(ctx); err != nil {
		return err
	}
	return w.hand.Open(ctx, o)
}

// goTo opens what the person typed while they have control, which is then the
// site they asked for.
func (w *Wheel) goTo(ctx context.Context, typed string) error {
	address, err := typedAddress(typed)
	if err != nil {
		return w.fail(err)
	}
	asked := asking(siteOf(address), nil)
	w.mu.Lock()
	next := saved{Holder: w.holder, Asked: asked, Sites: w.sites}
	w.mu.Unlock()
	if err := store(w.path, next); err != nil {
		return w.fail(err)
	}
	w.mu.Lock()
	w.asked, w.failed, w.touched = asked, false, w.now()
	w.mark()
	w.signal()
	w.mu.Unlock()
	return w.open(ctx, wire.OpenRequest{URL: address})
}

// leave starts taking control from Claude: no new call gets in, and those
// running are told to stop.
func (w *Wheel) leave(to wire.Holder) []chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.moving = to
	why := ErrPerson
	if to == wire.HolderLocked {
		why = ErrLocked
	}
	return w.stopCalls(why)
}

// tidy lets Claude's calls end and dismisses an open dialog, which would
// otherwise cost a restart of Chrome at the cut.
func (w *Wheel) tidy(ctx context.Context, running []chan struct{}) {
	ctx, cancel := context.WithTimeout(ctx, w.settle)
	defer cancel()
	for _, done := range running {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	_ = w.drive.DismissDialog(ctx) // the cut ends the dialog either way
}

// claudes is the page Claude is on, empty when it cannot be had.
func (w *Wheel) claudes(ctx context.Context) (address, target string) {
	ctx, cancel := context.WithTimeout(ctx, w.settle)
	defer cancel()
	address, target, err := w.drive.Page(ctx)
	if err != nil {
		return "", ""
	}
	return address, target
}

// whole is for a change that a page or a call that drops half way must not
// leave half made.
func whole(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), changeLimit)
}

// cut saves the new holder, then cuts Claude off and waits for that to be so.
// On a failure Claude keeps control.
func (w *Wheel) cut(ctx context.Context, to wire.Holder, asked []string) error {
	w.mu.Lock()
	before := saved{Holder: w.holder, Asked: w.asked, Sites: w.sites}
	next := saved{Holder: to, Asked: asked, Sites: w.sites}
	w.mu.Unlock()
	if err := store(w.path, next); err != nil {
		return err
	}
	if err := w.hand.Claude(ctx, false); err != nil {
		// The cut may have happened all the same, and Claude has control still.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cutLimit)
		defer cancel()
		return errors.Join(err, store(w.path, before), w.hand.Claude(ctx, true))
	}
	return nil
}

// fail leaves control where it was and has the page say so.
func (w *Wheel) fail(err error) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.moving, w.failed = "", true
	w.signal()
	return err
}

// Lock cuts Claude off until Unlock.
func (w *Wheel) Lock(ctx context.Context) error {
	w.act.Lock()
	defer w.act.Unlock()
	ctx, cancel := whole(ctx)
	defer cancel()
	switch w.Holder() {
	case wire.HolderLocked:
		return nil
	case wire.HolderPerson:
		return ErrPerson
	}
	w.tidy(ctx, w.leave(wire.HolderLocked))
	if err := w.cut(ctx, wire.HolderLocked, nil); err != nil {
		return w.fail(err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.holder, w.moving, w.failed = wire.HolderLocked, "", false
	w.asked, w.link, w.handed, w.touched = nil, link{}, false, w.now()
	w.signal()
	return nil
}

// Unlock gives a locked browser to Claude.
func (w *Wheel) Unlock(ctx context.Context) error {
	w.act.Lock()
	defer w.act.Unlock()
	if w.Holder() != wire.HolderLocked {
		return ErrNotLocked
	}
	ctx, cancel := whole(ctx)
	defer cancel()
	w.mu.Lock()
	before := saved{Holder: wire.HolderLocked, Sites: w.sites}
	var then func() error
	if !w.alive() {
		then = func() error { return w.closeClean(ctx) }
	}
	w.mu.Unlock()
	if err := w.letIn(ctx, before, before.Sites, then); err != nil {
		return w.fail(err)
	}
	w.mu.Lock()
	w.holder, w.moving, w.failed, w.touched = wire.HolderClaude, "", false, w.now()
	w.signal()
	w.mu.Unlock()
	return w.wake(ctx) // the page that unlocked it is open
}

// Give hands control back to Claude, adding the sites View would name now.
func (w *Wheel) Give(ctx context.Context, page string) error {
	return w.give(ctx, page, func(string) bool { return true })
}

// GiveShown is Give, adding no site that is not among those the page was told of.
func (w *Wheel) GiveShown(ctx context.Context, page string, shown []string) error {
	return w.give(ctx, page, func(site string) bool { return slices.Contains(shown, site) })
}

func (w *Wheel) give(ctx context.Context, page string, shown func(string) bool) error {
	w.act.Lock()
	defer w.act.Unlock()
	if !w.Mine(page) {
		return ErrNotYours
	}
	ctx, cancel := whole(ctx)
	defer cancel()
	var screen *wire.Page
	if s, err := w.hand.State(ctx); err == nil {
		screen = s.Page
	}
	w.mu.Lock()
	w.moving = wire.HolderClaude
	before := saved{Holder: wire.HolderPerson, Asked: w.asked, Sites: w.sites}
	adds := slices.DeleteFunc(w.adds(screen), func(site string) bool { return !shown(site) })
	sites := append(slices.Clone(w.sites), adds...)
	w.mu.Unlock()

	var front string
	if screen != nil {
		front = screen.Target
	}
	if err := w.letIn(ctx, before, sites, func() error { return w.drive.Attach(ctx, front) }); err != nil {
		return w.fail(err)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	w.holder, w.moving, w.asked, w.page, w.failed = wire.HolderClaude, "", nil, "", false
	w.handed = true
	w.called, w.touched = w.now(), w.now()
	w.signal()
	return nil
}

// letIn saves that Claude has control, then connects it. If that fails, it is
// cut again and what was before is saved back.
func (w *Wheel) letIn(ctx context.Context, before saved, sites []string, then func() error) error {
	if err := store(w.path, saved{Holder: wire.HolderClaude, Sites: sites}); err != nil {
		// The file may have been replaced all the same.
		return errors.Join(err, store(w.path, before))
	}
	w.mu.Lock()
	w.sites = sites // Attach asks Added
	w.mu.Unlock()
	err := w.hand.Claude(ctx, true)
	if err == nil && then != nil {
		err = then()
	}
	if err == nil {
		if w.Returning != nil {
			w.Returning(ctx)
		}
		return nil
	}
	w.mu.Lock()
	w.sites = before.Sites
	w.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cutLimit)
	defer cancel()
	return errors.Join(err, w.hand.Claude(ctx, false), store(w.path, before))
}

// Renew restarts Chrome for a newer one, if nobody is using it. Nobody can take
// it, or begin a task, before that is done.
func (w *Wheel) Renew(ctx context.Context) error {
	w.act.Lock()
	defer w.act.Unlock()
	if !w.Free() {
		return nil
	}
	return w.hand.Restart(ctx)
}

// Free says nobody is using the browser, so that Chrome may be restarted.
func (w *Wheel) Free() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	// A task or a touch from before a restart of the gate is known by its time alone.
	if w.moving != "" {
		return false
	}
	if w.asleep {
		return true // a restart loses nothing
	}
	if w.now().Sub(w.touched) < personIdle || w.now().Sub(w.kept) < personIdle || w.now().Sub(w.before) < taskIdle {
		return false
	}
	// A page left open holds off no longer than the person's last touch does.
	return w.holder == wire.HolderPerson || !w.alive()
}
