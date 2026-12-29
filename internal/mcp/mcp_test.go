package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"browser-mcp/internal/access"
	"browser-mcp/internal/devaccess"
	"browser-mcp/internal/drive"
	"browser-mcp/internal/wheel"
	"browser-mcp/internal/wire"
)

const (
	owner   = "sam@example.com"
	team    = "example.cloudflareaccess.com"
	siteURL = "https://browser.example.com"
	// pageText is what the fake browser answers with: nothing may give it out while Claude is shut out.
	pageText = "Window: signed-in\nAddress: \"https://harbourstays.example/secret-page\""
)

var audiences = map[access.Part]string{access.Site: strings.Repeat("a", 64), access.MCP: strings.Repeat("b", 64)}

var pretend *devaccess.Access

func TestMain(m *testing.M) {
	var err error
	if pretend, err = devaccess.New(team, audiences); err != nil {
		panic(err)
	}
	http.DefaultTransport = pretend
	os.Exit(m.Run())
}

// browser is a fake of Claude's control that notes what it was asked to do.
type browser struct {
	mu    sync.Mutex
	did   []string
	clean bool
	// at is the address of Claude's page, when a test sets one.
	at   string
	kept string // the tabs that the end of a task leaves
	fail error
	// during runs inside each call that reads or acts, with that call's context.
	during func(context.Context)
}

func (b *browser) note(ctx context.Context, what string) (string, error) {
	b.mu.Lock()
	b.did = append(b.did, what)
	fail, during := b.fail, b.during
	b.mu.Unlock()
	if during != nil {
		during(ctx)
	}
	return pageText, fail
}

func (b *browser) calls() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.did)
}

func (b *browser) Open(ctx context.Context, a string) (string, error) {
	return b.note(ctx, "open "+a)
}
func (b *browser) Read(ctx context.Context, part int) (string, error) {
	return b.note(ctx, "read "+strconv.Itoa(part))
}
func (b *browser) Click(ctx context.Context, n int) (string, error) {
	return b.note(ctx, "click "+strconv.Itoa(n))
}
func (b *browser) Fill(ctx context.Context, f []drive.Field, submit bool) (string, error) {
	v, _ := json.Marshal(f)
	return b.note(ctx, "fill "+string(v)+" "+strconv.FormatBool(submit))
}
func (b *browser) Choose(ctx context.Context, n int, o string) (string, error) {
	return b.note(ctx, "choose "+strconv.Itoa(n)+" "+o)
}
func (b *browser) Press(ctx context.Context, k string) (string, error) {
	return b.note(ctx, "press "+k)
}
func (b *browser) Scroll(ctx context.Context, n int, d string) (string, error) {
	return b.note(ctx, "scroll "+strconv.Itoa(n)+" "+d)
}
func (b *browser) Back(ctx context.Context) (string, error) { return b.note(ctx, "back") }
func (b *browser) SwitchTab(ctx context.Context, n int) (string, error) {
	return b.note(ctx, "tab "+strconv.Itoa(n))
}
func (b *browser) CloseTab(ctx context.Context, n int) (string, error) {
	return b.note(ctx, "close tab "+strconv.Itoa(n))
}
func (b *browser) AnswerDialog(ctx context.Context, accept bool, text string) (string, error) {
	return b.note(ctx, "dialog "+strconv.FormatBool(accept)+" "+text)
}
func (b *browser) Picture(ctx context.Context) ([]byte, error) {
	_, err := b.note(ctx, "picture")
	return []byte("jpeg-of-the-page"), err
}
func (b *browser) Close(ctx context.Context) (string, error) {
	_, err := b.note(ctx, "close")
	return b.kept, err
}
func (b *browser) Where() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return cmp.Or(b.at, "https://harbourstays.example/sign-in"), b.clean
}
func (b *browser) Tab(context.Context) (string, string, error) {
	address, _ := b.Where()
	return address, "", nil
}
func (b *browser) goTo(address string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.at = address
}
func (b *browser) Attach(context.Context, string) error { return nil }
func (b *browser) DismissDialog(context.Context) error  { return nil }
func (b *browser) DisposeClean(context.Context) error   { return nil }

type hand struct{}

func (hand) Claude(context.Context, bool) error           { return nil }
func (hand) Restart(context.Context) error                { return nil }
func (hand) Up(context.Context) error                     { return nil }
func (hand) Open(context.Context, wire.OpenRequest) error { return nil }
func (hand) State(context.Context) (wire.State, error) {
	return wire.State{Page: &wire.Page{URL: "https://harbourstays.example/"}}, nil
}

type rig struct {
	t       *testing.T
	browser *browser
	wheel   *wheel.Wheel
	server  *server
	handler http.Handler
	log     *bytes.Buffer
}

func newRig(t *testing.T) *rig {
	t.Helper()
	b := &browser{}
	w := wheel.New(filepath.Join(t.TempDir(), "state.json"), hand{}, ForWheel(b), time.Now)
	log := &bytes.Buffer{}
	s := newServer(Options{URL: siteURL, Access: access.New(team, audiences, owner), Wheel: w, Browser: b,
		Log: slog.New(slog.NewTextHandler(log, nil))})
	s.waitFor = 0
	return &rig{t: t, browser: b, wheel: w, server: s, handler: s.handler(), log: log}
}

func proof(t *testing.T, email string, part access.Part) string {
	t.Helper()
	p, err := pretend.Proof(email, part)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// post sends one JSON-RPC message with the headers given.
func (r *rig) post(header http.Header, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range header {
		req.Header[k] = v
	}
	w := httptest.NewRecorder()
	r.handler.ServeHTTP(w, req)
	return w
}

// rpc is a request of the owner's, and its result.
func (r *rig) rpc(method string, params any, result any) {
	r.t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		r.t.Fatal(err)
	}
	w := r.post(http.Header{access.Header: {proof(r.t, owner, access.MCP)}}, string(body))
	var got struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Error != nil {
		r.t.Fatalf("%s: %d %s", method, w.Code, w.Body)
	}
	if err := json.Unmarshal(got.Result, result); err != nil {
		r.t.Fatal(err)
	}
}

// answered is what a tool call gave back.
type answered struct {
	text   string // every text block
	images int
	failed bool
}

func (r *rig) call(tool string, args map[string]any) answered {
	r.t.Helper()
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	r.rpc("tools/call", map[string]any{"name": tool, "arguments": args}, &res)
	if res.Structured != nil {
		r.t.Errorf("%s answered with structured content, which hides a picture", tool)
	}
	a := answered{failed: res.IsError}
	for _, c := range res.Content {
		a.text += c.Text + "\n"
		if c.Type == "image" {
			a.images++
		}
	}
	return a
}

// open starts a task and gives its word.
func (r *rig) open() string {
	r.t.Helper()
	a := r.call("open_page", map[string]any{"url": "https://harbourstays.example/"})
	_, rest, ok := strings.Cut(a.text, `task word is "`)
	word, _, _ := strings.Cut(rest, `"`)
	if !ok || word == "" || a.failed {
		r.t.Fatalf("no task word: %+v", a)
	}
	return word
}

// every is a call of each tool that needs a task, and of open_page both ways.
func every(task string) map[string]map[string]any {
	with := func(more map[string]any) map[string]any {
		if more == nil {
			more = map[string]any{}
		}
		more["task"] = task
		return more
	}
	return map[string]map[string]any{
		"open_page":       with(map[string]any{"url": "https://harbourstays.example/"}),
		"read_page":       with(nil),
		"click":           with(map[string]any{"ref": 1}),
		"fill":            with(map[string]any{"fields": []any{map[string]any{"ref": 1, "value": "x"}}}),
		"choose":          with(map[string]any{"ref": 1, "option": "x"}),
		"press_key":       with(map[string]any{"key": "Enter"}),
		"scroll":          with(map[string]any{"direction": "down"}),
		"go_back":         with(nil),
		"switch_tab":      with(map[string]any{"tab": 1}),
		"close_tab":       with(map[string]any{"tab": 1}),
		"answer_dialog":   with(map[string]any{"accept": true}),
		"screenshot":      with(nil),
		"ask_person":      with(nil),
		"wait_for_person": with(nil),
		"finish":          with(nil),
	}
}

func TestTheToolsAreExactlyTheseAndAllButOpenPageNeedTheTask(t *testing.T) {
	t.Parallel()
	var got struct {
		Tools []*sdk.Tool `json:"tools"`
	}
	newRig(t).rpc("tools/list", map[string]any{}, &got)
	readOnly := []string{"read_page", "screenshot", "wait_for_person"}
	harmless := []string{"open_page", "scroll", "go_back", "switch_tab", "ask_person"}
	var names []string
	for _, tool := range got.Tools {
		names = append(names, tool.Name)
		schema, _ := tool.InputSchema.(map[string]any)
		required, _ := schema["required"].([]any)
		if slices.Contains(required, any("task")) == (tool.Name == "open_page") {
			t.Errorf("%s requires %v", tool.Name, required)
		}
		a := tool.Annotations
		if a == nil || a.DestructiveHint == nil || a.OpenWorldHint == nil {
			t.Errorf("%s has no hints", tool.Name)
			continue
		}
		if a.ReadOnlyHint != slices.Contains(readOnly, tool.Name) {
			t.Errorf("%s: read only %v", tool.Name, a.ReadOnlyHint)
		}
		if !a.ReadOnlyHint && *a.DestructiveHint == slices.Contains(harmless, tool.Name) {
			t.Errorf("%s: destructive %v", tool.Name, *a.DestructiveHint)
		}
	}
	want := []string{"open_page", "read_page", "click", "fill", "choose", "press_key", "scroll", "go_back",
		"switch_tab", "close_tab", "answer_dialog", "screenshot", "ask_person", "wait_for_person", "finish"}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("the tools are %v", names)
	}
}

const listTools = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

func (r *rig) refusedAt(t *testing.T, name string, header http.Header) {
	t.Helper()
	if w := r.post(header, listTools); w.Code != http.StatusForbidden || w.Body.Len() != 0 {
		t.Errorf("%s: %d %s", name, w.Code, w.Body)
	}
}

func TestThePagesAccessProofIsRefusedOnMCP(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.refusedAt(t, "the page's proof", http.Header{access.Header: {proof(t, owner, access.Site)}})
}

func TestWhoeverIsNotTheOwnerAndAnyWebPageGetsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.refusedAt(t, "no proof", http.Header{})
	r.refusedAt(t, "a stranger", http.Header{access.Header: {proof(t, "alex@example.com", access.MCP)}})
	for _, origin := range []string{"https://evil.example", siteURL, "null", ""} {
		r.refusedAt(t, "origin "+origin,
			http.Header{access.Header: {proof(t, owner, access.MCP)}, "Origin": {origin}})
	}
}

func TestEveryToolSaysOnlyThatWhileClaudeIsShutOut(t *testing.T) {
	t.Parallel()
	for said, shut := range map[string]func(*wheel.Wheel) error{
		"The person has control": func(w *wheel.Wheel) error { return w.Take(context.Background(), "page", "") },
		"The browser is locked":  func(w *wheel.Wheel) error { return w.Lock(context.Background()) },
	} {
		r := newRig(t)
		task := r.open()
		if err := shut(r.wheel); err != nil {
			t.Fatal(err)
		}
		before := r.browser.calls()
		calls := every(task)
		calls["open_page without a task"] = map[string]any{"url": "https://harbourstays.example/"}
		for tool, args := range calls {
			name, _, _ := strings.Cut(tool, " ")
			// Waiting is what Claude is to do while the person has control, so that one is not a failure.
			waits := name == "wait_for_person" && said == "The person has control"
			a := r.call(name, args)
			switch {
			case waits:
				if a.failed || !strings.HasPrefix(a.text, "The person still has control.") {
					t.Errorf("%s: %+v", tool, a)
				}
			case !a.failed || !strings.HasPrefix(a.text, said):
				t.Errorf("%s: %+v", tool, a)
			}
			if strings.Contains(a.text, "secret-page") || strings.Contains(a.text, "ask=") || a.images != 0 {
				t.Errorf("%s gave something out: %+v", tool, a)
			}
		}
		if after := r.browser.calls(); !slices.Equal(after, before) {
			t.Errorf("%s: the browser was still used: %v", said, after[len(before):])
		}
	}
}

func TestAResultReadWhileControlWasTakenIsNotGivenOut(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"read_page", "click", "screenshot", "open_page"} {
		r := newRig(t)
		task := r.open()
		taken := make(chan error, 1)
		var once sync.Once
		// The call succeeds all the same: only the wheel says its result must not go out.
		r.browser.during = func(ctx context.Context) {
			once.Do(func() {
				go func() { taken <- r.wheel.Take(context.Background(), "page", "") }()
				<-ctx.Done()
			})
		}
		a := r.call(tool, every(task)[tool])
		if err := <-taken; err != nil {
			t.Fatal(err)
		}
		if !a.failed || !strings.Contains(a.text, "The person has control") ||
			strings.Contains(a.text, "secret-page") || a.images != 0 {
			t.Errorf("%s: %+v", tool, a)
		}
		// That it was done is no secret, and a second time could pay twice.
		if strings.Contains(a.text, "Do not do it again") != (tool == "click") {
			t.Errorf("%s: %+v", tool, a)
		}
	}
}

func TestOneConversationAtATimeAndAFailedOpenKeepsItsTaskWord(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.browser.fail = &drive.Blocked{Site: "other.example"}
	a := r.call("open_page", map[string]any{"url": "https://harbourstays.example/"})
	_, rest, _ := strings.Cut(a.text, `task word is "`)
	task, _, _ := strings.Cut(rest, `"`)
	if !a.failed || task == "" {
		t.Fatalf("a first page that failed left the browser held with no word for it: %+v", a)
	}
	r.browser.fail = nil

	second := r.call("open_page", map[string]any{"url": "https://other.example/"})
	if !second.failed || !strings.HasPrefix(second.text, "Another conversation") || !strings.Contains(second.text, "pass the task word") {
		t.Errorf("a second conversation: %+v", second)
	}
	if got := r.call("read_page", map[string]any{"task": "made-up"}); !strings.HasPrefix(got.text, "Another conversation") {
		t.Errorf("a wrong task word: %+v", got)
	}
	before := len(r.browser.calls())
	if again := r.call("open_page", every(task)["open_page"]); again.failed {
		t.Errorf("the same task opening again: %+v", again)
	}
	if did := r.browser.calls()[before:]; slices.Contains(did, "close") {
		t.Errorf("the task's own tabs were closed: %v", did)
	}

	r.browser.kept = "Tab 2, signed-in, the person's: \"Basket\"\n"
	if done := r.call("finish", map[string]any{"task": task}); done.failed || !strings.Contains(done.text, r.browser.kept) {
		t.Fatalf("finish: %+v", done)
	}
	if got := r.call("read_page", map[string]any{"task": task}); !strings.HasPrefix(got.text, "This task has ended") {
		t.Errorf("after finish: %+v", got)
	}
	// A word that has ended starts a new task.
	if next := r.call("open_page", every(task)["open_page"]); next.failed || strings.Contains(next.text, task) {
		t.Errorf("open_page with an ended word: %+v", next)
	}
}

func TestEachToolAsksTheBrowserForWhatClaudeAsked(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	task := r.open()
	for _, c := range []struct {
		tool string
		args map[string]any
		did  string
	}{
		{"read_page", map[string]any{"part": 2}, "read 2"},
		{"click", map[string]any{"ref": 7}, "click 7"},
		{"fill", map[string]any{"fields": []any{map[string]any{"ref": 3, "value": "Lisbon"}}, "submit": true},
			`fill [{"Ref":3,"Value":"Lisbon"}] true`},
		{"choose", map[string]any{"ref": 4, "option": "2 adults"}, "choose 4 2 adults"},
		{"press_key", map[string]any{"key": "Escape"}, "press Escape"},
		{"scroll", map[string]any{"direction": "up", "ref": 5}, "scroll 5 up"},
		{"go_back", nil, "back"},
		{"switch_tab", map[string]any{"tab": 2}, "tab 2"},
		{"close_tab", map[string]any{"tab": 3}, "close tab 3"},
		{"answer_dialog", map[string]any{"accept": false, "text": "no"}, "dialog false no"},
	} {
		if c.args == nil {
			c.args = map[string]any{}
		}
		c.args["task"] = task
		a := r.call(c.tool, c.args)
		if calls := r.browser.calls(); a.failed || calls[len(calls)-1] != c.did || !strings.Contains(a.text, "secret-page") {
			t.Errorf("%s: %+v, the browser did %q", c.tool, a, calls[len(calls)-1])
		}
	}
	if a := r.call("screenshot", map[string]any{"task": task}); a.failed || a.images != 1 {
		t.Errorf("screenshot: %+v", a)
	}
}

func TestACleanWindowSaysToAskBeforeFillingAnything(t *testing.T) {
	t.Parallel()
	for _, clean := range []bool{true, false} {
		r := newRig(t)
		r.browser.clean = clean
		a := r.call("open_page", map[string]any{"url": "https://harbourstays.example/"})
		if strings.Contains(a.text, "call ask_person first") != clean {
			t.Errorf("clean %v: %s", clean, a.text)
		}
	}
}

// link is the ask id in an answer of ask_person.
func link(t *testing.T, a answered) string {
	t.Helper()
	for line := range strings.Lines(a.text) {
		if u, err := url.Parse(strings.TrimSpace(line)); err == nil && u.Scheme == "https" {
			if u.Host != "browser.example.com" || u.Path != "/" {
				t.Fatalf("the link is %s", u)
			}
			return u.Query().Get("ask")
		}
	}
	t.Fatalf("no link: %+v", a)
	return ""
}

func TestTheLinkHandsOverAndTheWaitEndsWithThePageTheyLeft(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	task := r.open()
	args := map[string]any{"task": task}
	link(t, r.call("ask_person", args))

	// Three waits in vain, then Claude is told to leave it to the person.
	for i := range 3 {
		a := r.call("wait_for_person", args)
		if a.failed || strings.Contains(a.text, `write "done"`) != (i == 2) {
			t.Errorf("wait %d: %+v", i+1, a)
		}
	}
	link(t, r.call("ask_person", args))
	if a := r.call("wait_for_person", args); strings.Contains(a.text, `write "done"`) {
		t.Errorf("a new link starts the count again: %+v", a)
	}
	ask := link(t, r.call("ask_person", args))

	if err := r.wheel.Hello(context.Background(), "page", ask); err != nil || r.wheel.Holder() != wire.HolderPerson {
		t.Fatalf("the link did not hand over: %v %s", err, r.wheel.Holder())
	}
	if err := r.wheel.Give(context.Background(), "page"); err != nil {
		t.Fatal(err)
	}
	a := r.call("wait_for_person", args)
	if a.failed || !strings.Contains(a.text, "gave the browser back") || !strings.Contains(a.text, "secret-page") {
		t.Errorf("after the hand-back: %+v", a)
	}
}

func TestTheLogNamesTheToolAndNothingItWasGiven(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	task := r.open()
	r.call("fill", map[string]any{"task": task, "fields": []any{map[string]any{"ref": 1, "value": "typed-words"}}})
	// The SDK's own complaint repeats what it was given.
	r.call("click", map[string]any{"task": task, "ref": "argument-words"})
	r.browser.fail = context.Canceled
	r.call("open_page", map[string]any{"task": task, "url": "https://harbourstays.example/private-path"})
	r.call("read_page", map[string]any{"task": "word-words"})

	got := r.log.String()
	for _, secret := range []string{task, "typed-words", "argument-words", "private-path", "secret-page", "word-words", "harbourstays"} {
		if strings.Contains(got, secret) {
			t.Errorf("the log holds %q:\n%s", secret, got)
		}
	}
	for _, want := range []string{"tool=fill outcome=ok", "tool=click outcome=bad-arguments", "tool=open_page outcome=failed",
		"tool=read_page outcome=busy", "duration="} {
		if !strings.Contains(got, want) {
			t.Errorf("the log has no %q:\n%s", want, got)
		}
	}
}

// Claude must not get the account behind a sign-in provider it only went through.
func TestAProviderIsAddedOnlyWhenItWasTheSiteAskedFor(t *testing.T) {
	t.Parallel()
	const provider, shop = "https://accounts.google.com/o/auth", "https://harbourstays.example/"
	for name, x := range map[string]struct {
		way   []string // where the address opened leads before its page
		pages []string // where Claude is after each call that follows the opening
		adds  []string
	}{
		"opened, led through a shop":        {way: []string{shop}, adds: []string{"harbourstays.example"}},
		"opened, redirected to its sign-in": {adds: []string{"google.com"}},
		"left for a shop and come back to":  {pages: []string{shop, provider}, adds: []string{"harbourstays.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.browser.goTo(provider)
			r.browser.during = func(context.Context) {
				for _, at := range x.way {
					r.wheel.Passed(at)
				}
			}
			a := r.call("open_page", map[string]any{"url": "https://google.com/"})
			_, rest, _ := strings.Cut(a.text, `task word is "`)
			task, _, _ := strings.Cut(rest, `"`)
			for _, at := range x.pages {
				r.browser.goTo(at)
				r.call("click", map[string]any{"task": task, "ref": 1})
			}
			_, rest, _ = strings.Cut(r.call("ask_person", map[string]any{"task": task}).text, "?ask=")
			id, _, _ := strings.Cut(rest, "\n")
			if err := r.wheel.Hello(context.Background(), "page", id); err != nil || !r.wheel.Mine("page") {
				t.Fatalf("the link did not give control: %v", err)
			}
			if got := r.wheel.View("page", &wire.Page{URL: provider}).Adds; !slices.Equal(got, x.adds) {
				t.Errorf("Adds = %q, want %q", got, x.adds)
			}
		})
	}
}

func TestAShopsSignInThatClaudeIsStillOnOrGoesBackToAddsNoProvider(t *testing.T) {
	t.Parallel()
	const signIn = "https://accounts.google.com/o/oauth2/v2/auth?client_id=shop"
	for name, x := range map[string]struct {
		tool string
		args map[string]any
		at   string // where Claude is before
		fail error
	}{
		"an open that fails":         {"open_page", map[string]any{"url": "https://github.com/"}, signIn, errors.New("the page did not load")},
		"an open that is a download": {"open_page", map[string]any{"url": "https://github.com/harbour/stays.zip"}, signIn, nil},
		"back":                       {"go_back", nil, "https://github.com/", nil},
		"another tab":                {"switch_tab", map[string]any{"tab": 1}, "https://github.com/", nil},
		"the tab under a closed one": {"close_tab", map[string]any{"tab": 2}, "https://github.com/", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			task := r.open()
			r.browser.goTo(signIn)
			if x.at != signIn {
				r.browser.goTo(x.at)
				r.call("open_page", map[string]any{"task": task, "url": x.at})
			}
			args := map[string]any{"task": task}
			for k, v := range x.args {
				args[k] = v
			}
			r.browser.fail = x.fail
			r.browser.during = func(context.Context) { r.browser.goTo(signIn) }
			r.call(x.tool, args)
			r.browser.fail, r.browser.during = nil, nil
			ask := link(t, r.call("ask_person", map[string]any{"task": task}))
			if err := r.wheel.Hello(context.Background(), "page", ask); err != nil || !r.wheel.Mine("page") {
				t.Fatalf("the link did not give control: %v", err)
			}
			if got := r.wheel.View("page", nil).Adds; slices.Contains(got, "github.com") || slices.Contains(got, "google.com") {
				t.Errorf("Adds = %q", got)
			}
		})
	}
}
