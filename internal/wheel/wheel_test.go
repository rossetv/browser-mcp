package wheel

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"browser-mcp/internal/wire"
)

const (
	c = wire.HolderClaude
	p = wire.HolderPerson
	l = wire.HolderLocked
)

var (
	ctx    = context.Background()
	noon   = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	errNot = errors.New("did not work")
)

func TestMain(m *testing.M) {
	syncFile = func(*os.File) error { return nil }
	m.Run()
}

// fake is hand and drive in one, so that the order of what they are asked shows.
type fake struct {
	mu     sync.Mutex
	relay  bool
	log    []string
	fails  map[string]error
	on     map[string]func()
	url    string // Claude's page
	target string // and its tab
	screen string // the page in front
	broken bool   // which did not load
	typed  bool   // whether a tab shows what Claude typed
}

func (f *fake) do(name, what string) error {
	f.mu.Lock()
	f.log = append(f.log, what)
	hook, err := f.on[name], f.fails[name]
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

func (f *fake) Claude(_ context.Context, in bool) error {
	name := "cut"
	if in {
		name = "letIn"
	}
	err := f.do(name, name)
	if err == nil {
		f.mu.Lock()
		f.relay = in
		f.mu.Unlock()
	}
	return err
}
func (f *fake) Restart(context.Context) error { return f.do("restart", "restart") }
func (f *fake) Wake(context.Context) error    { return f.do("wake", "wake") }
func (f *fake) Sleep(context.Context) error   { return f.do("sleep", "sleep") }
func (f *fake) Up(context.Context) error      { return f.do("up", "up") }
func (f *fake) Open(_ context.Context, o wire.OpenRequest) error {
	if o.Target != "" {
		return f.do("open", "open "+o.URL+" or "+o.Target+" on "+o.Site)
	}
	return f.do("open", "open "+o.URL)
}
func (f *fake) State(context.Context) (wire.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := wire.State{}
	if f.screen != "" {
		s.Page = &wire.Page{URL: f.screen, Target: "T1", Loaded: !f.broken}
	}
	return s, f.fails["state"]
}
func (f *fake) Page(context.Context) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.url, f.target, f.fails["url"]
}
func (f *fake) DismissDialog(context.Context) error { return f.do("dismiss", "dismiss") }
func (f *fake) CloseClean(context.Context) error    { return f.do("closeClean", "closeClean") }
func (f *fake) Rest(context.Context)                { _ = f.do("rest", "rest") }
func (f *fake) Holds(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.typed
}
func (f *fake) Attach(_ context.Context, target string) error {
	return f.do("attach", "attach "+target)
}

func (f *fake) in() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.relay
}

func (f *fake) took() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	log := f.log
	f.log = nil
	return log
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (k *clock) now() time.Time {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.t
}

func (k *clock) pass(d time.Duration) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.t = k.t.Add(d)
}

type rig struct {
	*Wheel
	t     *testing.T
	f     *fake
	k     *clock
	task  string
	asked string // the last link
}

func newRig(t *testing.T) *rig {
	t.Helper()
	f := &fake{fails: map[string]error{}, on: map[string]func(){}}
	k := &clock{t: noon}
	r := &rig{t: t, f: f, k: k, Wheel: New(filepath.Join(t.TempDir(), "state.json"), f, f, k.now)}
	r.must(r.Start(ctx))
	f.took()
	return r
}

// restart is the gate's own restart: the same file and browser, and no memory.
func (r *rig) restart() {
	r.t.Helper()
	r.Wheel = New(r.path, r.f, r.f, r.k.now)
	r.must(r.Start(ctx))
}

func (r *rig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) begin() {
	r.t.Helper()
	var err error
	r.task, err = r.Begin(ctx)
	r.must(err)
}

// ask has Claude ask for the site it is on, or for a shop it was on.
func (r *rig) ask() {
	r.t.Helper()
	r.Passed(shop)
	r.askFor(cmp.Or(r.f.url, shop))
}

func (r *rig) take(address string) {
	r.t.Helper()
	r.must(r.Hello(ctx, "p1", ""))
	r.must(r.Take(ctx, "p1", address))
}

func (r *rig) is(want wire.Holder) {
	r.t.Helper()
	if got := r.Holder(); got != want {
		r.t.Fatalf("holder = %s, want %s", got, want)
	}
	if r.f.in() != (want == c) {
		r.t.Fatalf("relay in = %v with holder %s", r.f.in(), want)
	}
	if got := load(r.path).Holder; got != want {
		r.t.Fatalf("saved holder = %s, want %s", got, want)
	}
}

// Every state against every event: who has control after, and who is refused.
func TestStatesAndEvents(t *testing.T) {
	states := []struct {
		name  string
		setup func(*rig)
	}{
		{"idle", func(*rig) {}},
		{"task", func(r *rig) { r.begin() }},
		{"asked", func(r *rig) { r.begin(); r.ask() }},
		{"taken", func(r *rig) { r.begin(); r.ask(); r.must(r.Hello(ctx, "p1", r.asked)) }},
		{"left", func(r *rig) { r.begin(); r.ask(); r.must(r.Hello(ctx, "p1", r.asked)); r.Gone("p1") }},
		{"locked", func(r *rig) { r.begin(); r.must(r.Lock(ctx)) }},
	}
	type want struct {
		holder wire.Holder
		err    error
		mine   string
	}
	use := func(r *rig, task string) error {
		_, done, err := r.Use(ctx, task)
		if err != nil {
			return err
		}
		return done()
	}
	// In the order of the states: idle, task, asked, taken, left, locked.
	events := []struct {
		name string
		do   func(*rig) error
		want [6]want
	}{
		{"begin", func(r *rig) error { _, err := r.Begin(ctx); return err }, [6]want{
			{c, nil, ""}, {c, ErrBusy, ""}, {c, ErrBusy, ""}, {p, ErrPerson, "p1"}, {p, ErrPerson, "p1"}, {l, ErrLocked, ""}}},
		{"use", func(r *rig) error { return use(r, r.task) }, [6]want{
			{c, ErrEnded, ""}, {c, nil, ""}, {c, nil, ""}, {p, ErrPerson, "p1"}, {p, ErrPerson, "p1"}, {l, ErrLocked, ""}}},
		{"use by another", func(r *rig) error { return use(r, "other") }, [6]want{
			{c, ErrEnded, ""}, {c, ErrBusy, ""}, {c, ErrBusy, ""}, {p, ErrPerson, "p1"}, {p, ErrPerson, "p1"}, {l, ErrLocked, ""}}},
		{"ask", func(r *rig) error { r.Passed(shop); _, err := r.Ask(ctx, r.task, shop); return err }, [6]want{
			{c, ErrEnded, ""}, {c, nil, ""}, {c, nil, ""}, {p, ErrPerson, "p1"}, {p, ErrPerson, "p1"}, {l, ErrLocked, ""}}},
		{"wait", func(r *rig) error { _, err := r.Wait(ctx, r.task, 0); return err }, [6]want{
			{c, ErrEnded, ""}, {c, nil, ""}, {c, nil, ""}, {p, nil, "p1"}, {p, nil, "p1"}, {l, ErrLocked, ""}}},
		{"finish", func(r *rig) error { return r.Finish(ctx, r.task) }, [6]want{
			{c, ErrEnded, ""}, {c, nil, ""}, {c, nil, ""}, {p, ErrPerson, "p1"}, {p, ErrPerson, "p1"}, {l, ErrLocked, ""}}},
		{"sweep after an hour", func(r *rig) error { r.k.pass(time.Hour); return r.Sweep(ctx) }, [6]want{
			{c, nil, ""}, {c, nil, ""}, {c, nil, ""}, {p, nil, "p1"}, {p, nil, "p1"}, {l, nil, ""}}},
		{"take on a second page", func(r *rig) error { return r.Take(ctx, "p2", "") }, [6]want{
			{p, nil, "p2"}, {p, nil, "p2"}, {p, nil, "p2"}, {p, nil, "p2"}, {p, nil, "p2"}, {l, ErrLocked, ""}}},
		{"hello with the link", func(r *rig) error { return r.Hello(ctx, "p2", r.asked) }, [6]want{
			{c, nil, ""}, {c, nil, ""}, {p, nil, "p2"}, {p, nil, "p1"}, {p, nil, "p2"}, {l, nil, ""}}},
		{"hello with no link", func(r *rig) error { return r.Hello(ctx, "p2", "") }, [6]want{
			{c, nil, ""}, {c, nil, ""}, {c, nil, ""}, {p, nil, "p1"}, {p, nil, "p2"}, {l, nil, ""}}},
		{"hello with a made-up link", func(r *rig) error { return r.Hello(ctx, "p2", "made-up") }, [6]want{
			{c, nil, ""}, {c, nil, ""}, {c, nil, ""}, {p, nil, "p1"}, {p, nil, "p2"}, {l, nil, ""}}},
		{"give", func(r *rig) error { return r.Give(ctx, "p1") }, [6]want{
			{c, ErrNotYours, ""}, {c, ErrNotYours, ""}, {c, ErrNotYours, ""}, {c, nil, ""}, {c, nil, ""}, {l, ErrNotYours, ""}}},
		{"give from another page", func(r *rig) error { return r.Give(ctx, "p2") }, [6]want{
			{c, ErrNotYours, ""}, {c, ErrNotYours, ""}, {c, ErrNotYours, ""}, {p, ErrNotYours, "p1"}, {p, ErrNotYours, "p1"}, {l, ErrNotYours, ""}}},
		{"lock", func(r *rig) error { return r.Lock(ctx) }, [6]want{
			{l, nil, ""}, {l, nil, ""}, {l, nil, ""}, {p, ErrPerson, "p1"}, {p, ErrPerson, "p1"}, {l, nil, ""}}},
		{"unlock", func(r *rig) error { return r.Unlock(ctx) }, [6]want{
			{c, ErrNotLocked, ""}, {c, ErrNotLocked, ""}, {c, ErrNotLocked, ""}, {p, ErrNotLocked, "p1"}, {p, ErrNotLocked, "p1"}, {c, nil, ""}}},
		{"page gone", func(r *rig) error { r.Gone("p1"); return nil }, [6]want{
			{c, nil, ""}, {c, nil, ""}, {c, nil, ""}, {p, nil, "p1"}, {p, nil, "p1"}, {l, nil, ""}}},
		{"gate restart", func(r *rig) error { r.restart(); return nil }, [6]want{
			{c, nil, ""}, {c, nil, ""}, {c, nil, ""}, {p, nil, ""}, {p, nil, ""}, {l, nil, ""}}},
	}
	for _, e := range events {
		for i, s := range states {
			t.Run(e.name+"/"+s.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				s.setup(r)
				w := e.want[i]
				if err := e.do(r); !errors.Is(err, w.err) {
					t.Fatalf("err = %v, want %v", err, w.err)
				}
				r.is(w.holder)
				for _, page := range []string{"p1", "p2"} {
					if r.Mine(page) != (page == w.mine) {
						t.Fatalf("Mine(%s) = %v, want the page in control %q", page, r.Mine(page), w.mine)
					}
				}
			})
		}
	}
}

func TestTakeStopsClaudeBeforeThePersonHasControl(t *testing.T) {
	r := newRig(t)
	r.begin()
	r.f.url = "https://harbourstays.example/sign-in"
	r.f.took()
	call, done, err := r.Use(ctx, r.task)
	r.must(err)
	stopped := make(chan error)
	go func() {
		<-call.Done()
		_ = r.f.do("call", "call stopped")
		stopped <- done()
	}()
	r.f.on["cut"] = func() {
		if _, _, err := r.Use(ctx, r.task); !errors.Is(err, ErrPerson) {
			t.Errorf("Use during the cut = %v", err)
		}
		if r.Holder() != c || r.Mine("p1") {
			t.Errorf("the person has control before the cut is answered")
		}
		if load(r.path).Holder != p {
			t.Errorf("not saved before the cut")
		}
	}
	r.take("")
	if err := <-stopped; !errors.Is(err, ErrPerson) {
		t.Errorf("the call in flight ended with %v", err)
	}
	want := []string{"call stopped", "dismiss", "closeClean", "cut", "wake", "up", "open https://harbourstays.example/sign-in"}
	if got := r.f.took(); !slices.Equal(got, want) {
		t.Errorf("steps = %q, want %q", got, want)
	}
}

func TestLockStopsClaude(t *testing.T) {
	r := newRig(t)
	r.begin()
	r.f.took()
	call, done, err := r.Use(ctx, r.task)
	r.must(err)
	r.settle = 0 // the call never ends by itself
	r.f.on["cut"] = func() {
		if _, _, err := r.Use(ctx, r.task); !errors.Is(err, ErrLocked) {
			t.Errorf("Use during the cut = %v", err)
		}
		if load(r.path).Holder != l {
			t.Errorf("not saved before the cut")
		}
	}
	r.must(r.Lock(ctx))
	if call.Err() == nil || !errors.Is(done(), ErrLocked) {
		t.Errorf("the call in flight was not stopped")
	}
	if got := r.f.took(); !slices.Equal(got, []string{"dismiss", "cut"}) {
		t.Errorf("steps = %q", got)
	}
}

func TestThePageTaken(t *testing.T) {
	for name, x := range map[string]struct {
		byLink       bool
		typed, opens string
	}{
		"the page that needs the person":       {byLink: true, opens: "https://asked.example/ or T1 on asked.example"},
		"the one they typed, without a scheme": {typed: "typed.example/in", opens: "https://typed.example/in"},
		"the one on screen":                    {opens: "https://later.example/ or T2 on later.example"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.begin()
			r.f.url, r.f.target = "https://asked.example/", "T1"
			r.ask()
			r.f.url, r.f.target = "https://later.example/", "T2"
			if x.byLink {
				r.must(r.Hello(ctx, "p1", r.asked))
			} else {
				r.take(x.typed)
			}
			if got := r.f.took(); !slices.Contains(got, "open "+x.opens) {
				t.Errorf("steps = %q, want %s opened", got, x.opens)
			}
		})
	}
}

func TestNobodyIsLedToThePageOfATaskThatEnded(t *testing.T) {
	r := newRig(t)
	r.begin()
	r.f.url = "https://asked.example/"
	r.k.pass(taskIdle)
	r.f.fails["sleep"] = errNot
	if err := r.Sweep(ctx); err == nil {
		t.Fatal("Chrome was put to sleep")
	}
	clear(r.f.fails)
	r.f.took()
	r.take("")
	r.is(p)
	if got := r.f.took(); slices.ContainsFunc(got, func(step string) bool { return step == "open "+r.f.url }) {
		t.Errorf("steps = %q, want nothing opened", got)
	}
}

func TestTypedAddressThatIsNotAWebPageTakesNothing(t *testing.T) {
	for _, typed := range []string{"file:///etc/passwd", "javascript:alert(1)", "chrome://settings", "https://"} {
		r := newRig(t)
		if err := r.Take(ctx, "p1", typed); err == nil {
			t.Errorf("Take(%q) worked", typed)
		}
		r.is(c)
	}
}

func TestAFailedStepLeavesControlWhereItWas(t *testing.T) {
	// A step that saves nothing: the file's folder is gone.
	unsaved := func(r *rig) { r.path = filepath.Join(r.path, "gone", "state.json") }
	fails := func(step string) func(*rig) {
		return func(r *rig) { r.f.fails[step] = errNot }
	}
	take := func(r *rig) error { return r.Take(ctx, "p1", "") }
	lock := func(r *rig) error { return r.Lock(ctx) }
	give := func(r *rig) error { return r.Give(ctx, "p1") }
	unlock := func(r *rig) error { return r.Unlock(ctx) }
	toPerson := func(r *rig) { r.take("") }
	toLocked := func(r *rig) { r.must(r.Lock(ctx)) }
	for name, x := range map[string]struct {
		setup, spoil func(*rig)
		do           func(*rig) error
		holder       wire.Holder
		failed       bool
	}{
		"take, the clean window stays": {spoil: func(r *rig) { fails("closeClean")(r); fails("restart")(r) },
			do: take, holder: c, failed: true},
		"take, the cut fails":          {spoil: fails("cut"), do: take, holder: c, failed: true},
		"take, nothing is saved":       {spoil: unsaved, do: take, holder: c, failed: true},
		"lock, the cut fails":          {spoil: fails("cut"), do: lock, holder: c, failed: true},
		"lock, nothing is saved":       {spoil: unsaved, do: lock, holder: c, failed: true},
		"give, Claude is not let in":   {setup: toPerson, spoil: fails("letIn"), do: give, holder: p, failed: true},
		"give, the tab is not found":   {setup: toPerson, spoil: fails("attach"), do: give, holder: p, failed: true},
		"give, nothing is saved":       {setup: toPerson, spoil: unsaved, do: give, holder: p, failed: true},
		"unlock, Claude is not let in": {setup: toLocked, spoil: fails("letIn"), do: unlock, holder: l, failed: true},
		"unlock, nothing is saved":     {setup: toLocked, spoil: unsaved, do: unlock, holder: l, failed: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.begin()
			r.must(r.Hello(ctx, "p1", ""))
			if x.setup != nil {
				x.setup(r)
			}
			path, in := r.path, r.f.in()
			x.spoil(r)
			r.f.took()
			// A cut that fails leaves the relay as it was; the fake does too.
			if err := x.do(r); err == nil {
				t.Fatal("no error")
			}
			if r.Holder() != x.holder || r.f.in() != in {
				t.Errorf("holder = %s, relay in = %v; want %s, %v", r.Holder(), r.f.in(), x.holder, in)
			}
			if got := load(path).Holder; got != x.holder {
				t.Errorf("saved holder = %s, want %s", got, x.holder)
			}
			if got := r.View("p1", nil).Failed; got != x.failed {
				t.Errorf("failed = %v", got)
			}
			steps := r.f.took()
			if slices.Contains(steps, "letIn") && x.holder != c {
				if i := slices.Index(steps, "letIn"); !slices.Contains(steps[i:], "cut") {
					t.Errorf("Claude was not cut again: %q", steps)
				}
			}
			if name == "take, the clean window stays" && !slices.Contains(steps, "restart") {
				t.Errorf("Chrome was not restarted: %q", steps)
			}
		})
	}
}

// The file is in place and the disk then refuses: what was before goes back.
// Not parallel, as it changes how the whole package syncs.
func TestAHandBackThatMayHaveBeenSavedIsUndone(t *testing.T) {
	r := newRig(t)
	r.take("")
	var folders int
	syncFile = func(f *os.File) error {
		if info, err := f.Stat(); err == nil && info.IsDir() {
			if folders++; folders == 1 {
				return errNot
			}
		}
		return nil
	}
	defer func() { syncFile = func(*os.File) error { return nil } }()
	if err := r.Give(ctx, "p1"); !errors.Is(err, errNot) {
		t.Fatalf("Give = %v", err)
	}
	r.is(p)
}

func TestThePersonKeepsControlWhenThePageDoesNotOpen(t *testing.T) {
	for _, step := range []string{"up", "open"} {
		r := newRig(t)
		r.f.fails[step] = errNot
		if err := r.Take(ctx, "p1", "harbourstays.example"); !errors.Is(err, errNot) {
			t.Fatalf("%s: err = %v", step, err)
		}
		r.is(p)
	}
}

func TestWhatCannotBeReadIsLocked(t *testing.T) {
	for name, content := range map[string]string{
		"half written": `{"holder":"cla`, "empty": "", "no holder": `{}`, "a holder unknown": `{"holder":"robot"}`,
		"a directory": "",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.json")
			if name == "a directory" {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			f := &fake{}
			w := New(path, f, f, time.Now)
			if err := w.Start(ctx); err != nil || w.Holder() != l || f.in() {
				t.Fatalf("holder = %s, relay in = %v, err = %v", w.Holder(), f.in(), err)
			}
		})
	}
}

func TestStartCutsBeforeItLetsIn(t *testing.T) {
	r := newRig(t)
	r.restart()
	if got := r.f.took(); !slices.Equal(got, []string{"cut", "letIn"}) {
		t.Errorf("steps = %q", got)
	}
}

func TestALinkTakesControlOnlyOnceAndOnlyWhileNew(t *testing.T) {
	for name, spoil := range map[string]func(*rig){
		"an hour old": func(r *rig) { r.k.pass(time.Hour) },
		"replaced":    func(r *rig) { old := r.asked; r.ask(); r.asked = old },
		"used, then handed back": func(r *rig) {
			r.must(r.Hello(ctx, "p1", r.asked))
			r.must(r.Give(ctx, "p1"))
		},
		"taken without it, then handed back": func(r *rig) {
			r.take("")
			r.must(r.Give(ctx, "p1"))
		},
		"locked and unlocked": func(r *rig) { r.must(r.Lock(ctx)); r.must(r.Unlock(ctx)) },
		"the task finished":   func(r *rig) { r.must(r.Finish(ctx, r.task)) },
		"a new task":          func(r *rig) { r.k.pass(time.Hour); r.begin() },
		"the gate restarted":  func(r *rig) { r.restart() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.begin()
			r.ask()
			spoil(r)
			r.must(r.Hello(ctx, "p2", r.asked))
			r.is(c)
		})
	}
}

// The second page asks while the first one's take is half way through.
func TestTwoPagesWithOneLinkGiveOneControl(t *testing.T) {
	r := newRig(t)
	r.begin()
	r.ask()
	r.f.took()
	second := make(chan error, 1)
	var once sync.Once
	r.f.on["cut"] = func() {
		once.Do(func() {
			go func() { second <- r.Hello(ctx, "p2", r.asked) }()
			for arrived := 0; arrived == 0; runtime.Gosched() {
				r.mu.Lock()
				arrived = r.connected["p2"]
				r.mu.Unlock()
			}
		})
	}
	r.must(r.Hello(ctx, "p1", r.asked))
	r.must(<-second)
	if !r.Mine("p1") || r.Mine("p2") {
		t.Errorf("Mine = %v and %v", r.Mine("p1"), r.Mine("p2"))
	}
	if got := r.f.took(); !slices.Equal(got, []string{"dismiss", "closeClean", "cut"}) {
		t.Errorf("steps = %q, want one take", got)
	}
}

func TestSitesAddedByAHandBack(t *testing.T) {
	const google, air = "https://accounts.google.com/o/auth", "https://www.airbnb.com/login"
	for name, x := range map[string]struct {
		claude, typed, screen string
		byLink                bool
		adds                  []string
	}{
		"asked about and on screen": {claude: air, byLink: true, screen: "https://www.airbnb.ie/", adds: []string{"airbnb.com", "airbnb.ie"}},
		"one site once":             {claude: air, byLink: true, screen: air, adds: []string{"airbnb.com"}},
		"typed and left": {typed: "harbourstays.example", screen: "https://other.example/",
			adds: []string{"harbourstays.example", "other.example"}},
		"a provider on screen at the hand-back":    {claude: air, byLink: true, screen: google, adds: []string{"airbnb.com"}},
		"a provider on screen when they took over": {claude: google, screen: google, adds: []string{}},
		"a provider Claude asked for":              {claude: google, byLink: true, screen: google, adds: []string{"google.com"}},
		"a provider they typed":                    {typed: "accounts.google.com", screen: google, adds: []string{"google.com"}},
		"the screen not known":                     {claude: air, byLink: true, adds: []string{"airbnb.com"}},
		"nothing that is a web page":               {claude: "about:blank", screen: "chrome://newtab/", adds: []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.begin()
			r.f.url, r.f.screen = x.claude, x.screen
			if x.byLink {
				r.ask()
				r.must(r.Hello(ctx, "p1", r.asked))
			} else {
				r.take(x.typed)
			}
			var page *wire.Page
			if x.screen != "" {
				page = &wire.Page{URL: x.screen, Loaded: true}
			}
			if got := r.View("p1", page).Adds; got == nil || !slices.Equal(got, x.adds) {
				t.Errorf("Adds = %#v, want %q", got, x.adds)
			}
			r.restart()
			r.must(r.Hello(ctx, "p1", ""))
			r.must(r.Give(ctx, "p1"))
			r.restart()
			if !slices.Equal(r.sites, x.adds) && len(r.sites)+len(x.adds) > 0 {
				t.Errorf("sites saved = %q, want %q", r.sites, x.adds)
			}
			for _, site := range x.adds {
				if !r.Added(site) {
					t.Errorf("Added(%s) = false", site)
				}
			}
			if r.Added("never.example") {
				t.Error("Added(never.example)")
			}
		})
	}
}

func TestGiveAttachesToTheTabLeftOnceTheSitesCount(t *testing.T) {
	r := newRig(t)
	r.take("harbourstays.example")
	r.f.screen = "https://harbourstays.example/trips"
	r.f.took()
	r.f.on["letIn"] = func() {
		if r.Mine("p1") {
			t.Error("the page still has control as Claude is let in")
		}
	}
	r.f.on["attach"] = func() {
		if !r.Added("harbourstays.example") {
			t.Error("the site does not count at Attach")
		}
	}
	r.must(r.Give(ctx, "p1"))
	want := []string{"letIn", "attach T1"}
	if got := r.f.took(); !slices.Equal(got, want) {
		t.Errorf("steps = %q, want %q", got, want)
	}
}

func TestATaskEndsWhenLeftAlone(t *testing.T) {
	r := newRig(t)
	r.begin()
	use := func() error {
		_, done, err := r.Use(ctx, r.task)
		if err == nil {
			err = done()
		}
		return err
	}
	r.k.pass(19 * time.Minute)
	r.must(use())
	r.k.pass(19 * time.Minute)
	r.must(use())
	r.f.took()
	r.k.pass(20 * time.Minute)
	if err := use(); !errors.Is(err, ErrEnded) {
		t.Fatalf("Use after 20 minutes = %v", err)
	}
	r.must(r.Sweep(ctx))
	if got := r.f.took(); !slices.Equal(got, []string{"rest", "sleep"}) {
		t.Errorf("steps = %q, want Chrome put to sleep", got)
	}

	// Under the eyes of the person Chrome stays, and the clean window goes.
	r.begin()
	r.must(r.Hello(ctx, "p1", ""))
	r.f.took()
	r.k.pass(20 * time.Minute)
	r.must(r.Sweep(ctx))
	if got := r.f.took(); !slices.Equal(got, []string{"closeClean"}) {
		t.Errorf("steps = %q, want the clean window closed", got)
	}
}

func TestACleanWindowEndsAtTheUnlockWhereItsTaskEndedUnderTheLock(t *testing.T) {
	for locked, want := range map[time.Duration][]string{19 * time.Minute: {"letIn", "wake"}, 21 * time.Minute: {"letIn", "closeClean", "wake"}} {
		r := newRig(t)
		r.begin()
		r.must(r.Lock(ctx))
		r.k.pass(locked)
		r.must(r.Sweep(ctx))
		r.f.took()
		r.must(r.Unlock(ctx))
		if got := r.f.took(); !slices.Equal(got, want) {
			t.Errorf("unlocked after %v: steps = %q, want %q", locked, got, want)
		}
		r.is(c)
	}

	// With the window there still, it stays locked.
	r := newRig(t)
	r.must(r.Lock(ctx))
	r.f.fails["closeClean"], r.f.fails["restart"] = errNot, errNot
	if err := r.Unlock(ctx); !errors.Is(err, errNot) {
		t.Errorf("Unlock = %v", err)
	}
	r.is(l)
}

func TestALinkAndThePersonKeepATaskAlive(t *testing.T) {
	r := newRig(t)
	r.begin()
	r.ask()
	r.k.pass(59 * time.Minute)
	if _, err := r.Begin(ctx); !errors.Is(err, ErrBusy) {
		t.Fatalf("Begin while a link is open = %v", err)
	}
	r.must(r.Hello(ctx, "p1", r.asked))
	r.k.pass(5 * time.Hour)
	r.must(r.Sweep(ctx))
	r.must(r.Give(ctx, "p1"))
	r.k.pass(19 * time.Minute)
	_, done, err := r.Use(ctx, r.task)
	r.must(err)
	r.must(done())
}

func TestANewTaskWaitsForTheOldCleanWindowToGo(t *testing.T) {
	r := newRig(t)
	r.f.fails["closeClean"] = errNot
	r.begin() // the restart of Chrome ends the window
	if got := r.f.took(); !slices.Contains(got, "restart") {
		t.Errorf("steps = %q", got)
	}
	r.k.pass(20 * time.Minute)
	r.f.fails["restart"] = errNot
	if _, err := r.Begin(ctx); !errors.Is(err, errNot) {
		t.Fatalf("Begin = %v", err)
	}
}

func TestWait(t *testing.T) {
	r := newRig(t)
	r.begin()
	r.ask()
	wait := func(d time.Duration) Waited {
		got, err := r.Wait(ctx, r.task, d)
		r.must(err)
		return got
	}
	if got := wait(0); got != NotYet {
		t.Errorf("before the link is opened: %s", got)
	}
	r.must(r.Hello(ctx, "p1", r.asked))
	if got := wait(0); got != Theirs {
		t.Errorf("while the person has it: %s", got)
	}
	ended := make(chan Waited)
	go func() { ended <- wait(time.Hour) }()
	r.must(r.Give(ctx, "p1"))
	if got := <-ended; got != Given || !r.f.in() {
		t.Errorf("after the hand-back: %s, relay in %v", got, r.f.in())
	}
	r.ask()
	if got := wait(0); got != NotYet {
		t.Errorf("after a new link: %s", got)
	}
	go func() {
		_, err := r.Wait(ctx, r.task, time.Hour)
		if !errors.Is(err, ErrLocked) {
			t.Errorf("Wait through a lock = %v", err)
		}
		ended <- ""
	}()
	r.must(r.Lock(ctx))
	<-ended
	r.must(r.Unlock(ctx))
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.Wait(gone, r.task, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("Wait of a call that dropped = %v", err)
	}
}

func TestFree(t *testing.T) {
	r := newRig(t)
	free := func(want bool, when string) {
		t.Helper()
		if r.Free() != want {
			t.Errorf("Free %s = %v", when, !want)
		}
	}
	free(true, "at the start")
	r.f.on["cut"] = func() { free(false, "half way through a lock") }
	r.must(r.Lock(ctx))
	delete(r.f.on, "cut")
	r.must(r.Unlock(ctx))
	r.k.pass(time.Hour)
	r.begin()
	free(false, "with a task")
	r.k.pass(20 * time.Minute)
	free(true, "once the task has ended")
	r.Touch()
	r.k.pass(59 * time.Minute)
	free(false, "59 minutes after a touch")
	r.k.pass(time.Minute)
	free(true, "an hour after a touch")
	r.begin()
	r.take("")
	free(false, "as the person takes over")
	r.k.pass(time.Hour)
	free(true, "an hour after they walked away")
	r.restart()
	free(false, "after a restart with the person in control")
}

// Calls of Claude's against the person taking over: whatever got in is stopped.
func TestTakeAgainstCallsInFlight(t *testing.T) {
	r := newRig(t)
	r.begin()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			call, done, err := r.Use(ctx, r.task)
			if errors.Is(err, ErrPerson) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			<-call.Done()
			if err := done(); !errors.Is(err, ErrPerson) {
				t.Errorf("done = %v", err)
			}
		}()
	}
	close(start)
	r.must(r.Take(ctx, "p1", ""))
	wg.Wait()
	r.is(p)
}

func TestChangesAtOnce(t *testing.T) {
	r := newRig(t)
	r.begin()
	for _, page := range []string{"p1", "p2"} {
		r.must(r.Hello(ctx, page, ""))
	}
	var wg sync.WaitGroup
	for range 20 {
		for _, do := range []func(){
			func() { _ = r.Take(ctx, "p1", "") },
			func() { _ = r.Take(ctx, "p2", "") },
			func() { _ = r.Give(ctx, "p1") },
			func() { _ = r.Give(ctx, "p2") },
			func() { _ = r.Lock(ctx) },
			func() { _ = r.Unlock(ctx) },
			func() { r.View("p1", nil); r.Touch(); r.Free() },
		} {
			wg.Add(1)
			go func() { defer wg.Done(); do() }()
		}
	}
	wg.Wait()
	r.is(r.Holder())
}

func TestWhatPreparesTheBrowserForClaudeRunsBeforeClaudeCan(t *testing.T) {
	r := newRig(t)
	var ran []wire.Holder
	r.Returning = func(context.Context) {
		if !r.f.in() {
			t.Error("before Claude was let in")
		}
		ran = append(ran, r.Holder())
	}
	r.take("")
	r.must(r.Give(ctx, "p1"))
	r.must(r.Lock(ctx))
	r.must(r.Unlock(ctx))
	if want := []wire.Holder{wire.HolderPerson, wire.HolderLocked}; !slices.Equal(ran, want) {
		t.Errorf("ran while control was %v, want %v", ran, want)
	}
}
