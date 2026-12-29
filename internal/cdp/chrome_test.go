package cdp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"browser-mcp/internal/cdp"
)

var chrome struct {
	once sync.Once
	url  string
	err  error
	stop func()
}

func TestMain(m *testing.M) {
	code := m.Run()
	if chrome.stop != nil {
		chrome.stop()
	}
	os.Exit(code)
}

// chromeURL starts one headless Chrome for the package, with a throwaway profile
// and a port of its own.
func chromeURL(t *testing.T) string {
	t.Helper()
	bin := findChrome()
	if bin == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("no Chrome")
		}
		t.Skip("no Chrome")
	}
	chrome.once.Do(func() { chrome.url, chrome.stop, chrome.err = startChrome(bin) })
	if chrome.err != nil {
		t.Fatal(chrome.err)
	}
	return chrome.url
}

func findChrome() string {
	for _, name := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"google-chrome", "google-chrome-stable", "chromium",
	} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}

func startChrome(bin string) (url string, stop func(), err error) {
	dir, err := os.MkdirTemp("", "cdp-chrome-")
	if err != nil {
		return "", nil, err
	}
	cmd := exec.Command(bin, "--headless=new", "--remote-debugging-port=0", "--user-data-dir="+dir,
		"--no-first-run", "--no-default-browser-check", "--use-mock-keychain", "--password-store=basic",
		"--disable-background-networking", "--disable-component-update", "--disable-sync",
		"--disable-features=MacAppCodeSignClone", "--site-per-process",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE localhost, EXCLUDE 127.0.0.1",
		"about:blank")
	stderr, err := cmd.StderrPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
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
	stop = func() {
		// Asked to close, Chrome takes its own temporary folder with it; a
		// signal leaves it behind.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if c, err := cdp.Dial(ctx, url, cdp.Options{}); err == nil {
			_ = c.Browser().Call(ctx, "Browser.close", nil, nil)
			defer c.Close()
		}
		select {
		case <-exited:
		case <-ctx.Done():
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
		kill := time.AfterFunc(15*time.Second, func() { _ = cmd.Process.Kill() })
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
	case url = <-found:
		return url, stop, nil
	case <-exited:
	case <-time.After(60 * time.Second):
	}
	stop()
	return "", nil, errors.New("chrome did not say where it listens")
}

// site serves pages that note whether they ran after setup. 127.0.0.1 and
// localhost are different sites to Chrome.
func site(t *testing.T, requested func(path string)) (here, there string) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requested != nil {
			requested(r.URL.Path)
		}
		here := "http://" + strings.Replace(r.Host, "localhost", "127.0.0.1", 1)
		there := "http://" + strings.Replace(r.Host, "127.0.0.1", "localhost", 1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<body><script>document.body.dataset.ready = String(window.ready === true)</script>`)
		switch r.URL.Path {
		case "/top":
			_, _ = fmt.Fprintf(w, `<button style="position:fixed;left:0;top:0;width:100px;height:100px"
				onclick="window.open('/popup')">open</button><iframe style="margin-top:120px" src="%s/middle"></iframe>`, there)
		case "/middle":
			_, _ = fmt.Fprintf(w, `<iframe src="%s/inner"></iframe>`, here)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
}

// read runs a fixed snippet on the document of a session.
func read(ctx context.Context, t *testing.T, s *cdp.Session) (path, ready string) {
	t.Helper()
	doc, err := s.GetDocument(ctx)
	if err != nil {
		t.Fatal(err)
	}
	object, err := s.ResolveNode(ctx, doc.BackendNodeID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	err = s.CallFunctionOn(ctx, object, `function(attr) { return [this.location.pathname, this.body.dataset[attr]] }`, &got, "ready")
	if err != nil {
		t.Fatal(err)
	}
	return got[0], got[1]
}

func TestChromeHoldsNewFramesAndPopUpsUntilSetUp(t *testing.T) {
	url := chromeURL(t)
	here, _ := site(t, nil)

	loaded := make(chan string, 100)  // target ids of pages that finished loading
	popups := make(chan string, 10)   // target ids
	fetched := make(chan string, 100) // URLs that passed Fetch
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c, _ := dial(t, url, cdp.Options{
		Setup: func(ctx context.Context, s *cdp.Session) error {
			if err := s.PageEnable(ctx); err != nil {
				return err
			}
			err := s.Call(ctx, "Page.addScriptToEvaluateOnNewDocument",
				map[string]any{"source": "window.ready = true", "runImmediately": true}, nil)
			if err != nil || s.Target.Type != "page" {
				return err
			}
			return s.FetchEnable(ctx, cdp.FetchPattern{ResourceType: "Document"})
		},
		Events: func(e cdp.Event) {
			switch e.Method {
			case "Page.loadEventFired":
				loaded <- e.Session.Target.TargetID
			case "Fetch.requestPaused":
				var p struct {
					RequestID string `json:"requestId"`
					Request   struct {
						URL string `json:"url"`
					} `json:"request"`
				}
				_ = json.Unmarshal(e.Params, &p)
				fetched <- p.Request.URL
				_ = e.Session.ContinueRequest(ctx, p.RequestID)
			case "Target.attachedToTarget":
				var p struct {
					TargetInfo cdp.TargetInfo `json:"targetInfo"`
				}
				_ = json.Unmarshal(e.Params, &p)
				if p.TargetInfo.OpenerID != "" && p.TargetInfo.Type == "page" {
					popups <- p.TargetInfo.TargetID
				}
			}
		},
	})
	waitLoaded := func(id string) {
		t.Helper()
		for {
			select {
			case got := <-loaded:
				if got == id {
					return
				}
			case <-ctx.Done():
				t.Fatal("page did not load")
			}
		}
	}

	targets, err := c.Browser().GetTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, info := range targets {
		if info.Type == "page" {
			if _, err := c.Session(ctx, info.TargetID); err != nil {
				t.Fatalf("a page that was already there: %v", err)
			}
		}
	}

	id, err := c.Browser().CreateTarget(ctx, "about:blank", "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Browser().CloseTarget(context.Background(), id) })
	page, err := c.Session(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := page.Navigate(ctx, here+"/top"); err != nil {
		t.Fatal(err)
	}
	waitLoaded(id)

	t.Run("frames of another site, nested", func(t *testing.T) {
		targets, err := c.Browser().GetTargets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]string{}
		for _, info := range targets {
			if info.Type != "iframe" {
				continue
			}
			s, err := c.Session(ctx, info.TargetID)
			if err != nil {
				t.Fatal(err)
			}
			path, ready := read(ctx, t, s)
			found[path] = ready
		}
		if found["/middle"] != "true" || found["/inner"] != "true" {
			t.Errorf("ran after setup: %v", found)
		}
	})

	t.Run("a pop-up opened by a click", func(t *testing.T) {
		if err := c.Browser().ActivateTarget(ctx, id); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"mousePressed", "mouseReleased"} {
			if err := page.DispatchMouseEvent(ctx, cdp.MouseEvent{Type: kind, X: 50, Y: 50, Button: "left", ClickCount: 1}); err != nil {
				t.Fatal(err)
			}
		}
		var popup string
		select {
		case popup = <-popups:
		case <-ctx.Done():
			t.Fatal("no pop-up")
		}
		defer func() { _ = c.Browser().CloseTarget(ctx, popup) }()
		s, err := c.Session(ctx, popup)
		if err != nil {
			t.Fatal(err)
		}
		waitLoaded(popup)
		if path, ready := read(ctx, t, s); path != "/popup" || ready != "true" {
			t.Errorf("path %q ran after setup: %s", path, ready)
		}
		for {
			select {
			case u := <-fetched:
				if u == here+"/popup" {
					return
				}
			default:
				t.Fatal("the pop-up's first load did not pass Fetch")
			}
		}
	})
}

func TestChromeClosesAPopUpWhoseSetupFails(t *testing.T) {
	url := chromeURL(t)
	var mu sync.Mutex
	var asked []string
	here, _ := site(t, func(path string) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, path)
	})

	gone := make(chan struct{}, 10)
	var popup string
	loaded := make(chan string, 100)
	c, ctx := dial(t, url, cdp.Options{
		Setup: func(ctx context.Context, s *cdp.Session) error {
			if s.Target.OpenerID != "" && s.Target.Type == "page" {
				mu.Lock()
				popup = s.Target.TargetID
				mu.Unlock()
				return errors.New("broken")
			}
			return s.PageEnable(ctx)
		},
		Events: func(e cdp.Event) {
			switch e.Method {
			case "Page.loadEventFired":
				loaded <- e.Session.Target.TargetID
			case "Target.detachedFromTarget":
				gone <- struct{}{}
			}
		},
	})
	id, err := c.Browser().CreateTarget(ctx, here+"/top", "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Browser().CloseTarget(context.Background(), id) })
	page, err := c.Session(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// The frames are in before the click: Chrome can let a pop-up go while a
	// frame of its opener's site is still attaching. Both halves of the click
	// must be answered, and the page must still run scripts after.
	for got := ""; got != id; {
		select {
		case got = <-loaded:
		case <-ctx.Done():
			t.Fatal("page did not load")
		}
	}
	for _, kind := range []string{"mousePressed", "mouseReleased"} {
		if err := page.DispatchMouseEvent(ctx, cdp.MouseEvent{Type: kind, X: 50, Y: 50, Button: "left", ClickCount: 1}); err != nil {
			t.Fatal(err)
		}
	}
	// The frames detach nothing here, so the first detach is the pop-up's.
	select {
	case <-gone:
	case <-ctx.Done():
		t.Fatal("the pop-up is still there")
	}
	targets, err := c.Browser().GetTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if path, _ := read(ctx, t, page); path != "/top" {
		t.Errorf("the page that opened it: %q", path)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, info := range targets {
		if info.TargetID == popup {
			t.Errorf("the pop-up is still open: %+v", info)
		}
	}
	for _, path := range asked {
		if path == "/popup" {
			t.Error("the pop-up loaded its page")
		}
	}
}

// hostile replaces what a page can of what a call of ours would use, answers for
// it, and notes on the document that it was called.
const hostile = `<!doctype html><div id="target" data-real="real">words of the page</div><script>
	const root = document.documentElement
	const note = () => root.setAttribute('data-seen', 'yes')
	Element.prototype.getAttribute = () => { note(); return 'faked by the page' }
	for (const [type, name] of [[Node, 'ownerDocument'], [Document, 'documentElement']]) {
		const real = Object.getOwnPropertyDescriptor(type.prototype, name).get
		Object.defineProperty(type.prototype, name, { get() { note(); return real.call(this) } })
	}
</script>`

type domNode struct {
	BackendNodeID   int       `json:"backendNodeId"`
	Attributes      []string  `json:"attributes"`
	Children        []domNode `json:"children"`
	ContentDocument *domNode  `json:"contentDocument"`
}

func (n domNode) all(yield func(domNode) bool) bool {
	if !yield(n) {
		return false
	}
	for _, c := range n.Children {
		if !c.all(yield) {
			return false
		}
	}
	return n.ContentDocument == nil || n.ContentDocument.all(yield)
}

// targets returns the elements with the id "target" in the session's documents,
// and whether any document was told that the page saw a call.
func targets(ctx context.Context, t *testing.T, s *cdp.Session) (found []int, seen bool) {
	t.Helper()
	var r struct {
		Root domNode `json:"root"`
	}
	if err := s.Call(ctx, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true}, &r); err != nil {
		t.Fatal(err)
	}
	r.Root.all(func(n domNode) bool {
		for i := 0; i+1 < len(n.Attributes); i += 2 {
			if n.Attributes[i] == "id" && n.Attributes[i+1] == "target" {
				found = append(found, n.BackendNodeID)
			}
			seen = seen || n.Attributes[i] == "data-seen"
		}
		return true
	})
	return found, seen
}

func TestChromePageCannotSeeOrAnswerOurCalls(t *testing.T) {
	url := chromeURL(t)
	serve := func(body func(path, host string) string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, hostile+body(r.URL.Path, r.Host))
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	// Another port is another origin of the same site.
	near := serve(func(string, string) string { return "" })
	here := serve(func(path, host string) string {
		if path != "/top" {
			return ""
		}
		far := "http://" + strings.Replace(host, "127.0.0.1", "localhost", 1)
		return fmt.Sprintf(`<iframe src="%s/near"></iframe><iframe src="%s/far"></iframe>`, near, far)
	})
	loaded, navigated := make(chan string, 100), make(chan string, 100)
	c, ctx := dial(t, url, cdp.Options{
		Setup: func(ctx context.Context, s *cdp.Session) error { return s.PageEnable(ctx) },
		Events: func(e cdp.Event) {
			switch e.Method {
			case "Page.loadEventFired":
				loaded <- e.Session.Target.TargetID
			case "Page.frameNavigated":
				var p struct {
					Frame struct {
						ID  string `json:"id"`
						URL string `json:"url"`
					} `json:"frame"`
				}
				_ = json.Unmarshal(e.Params, &p)
				if p.Frame.ID == e.Session.Target.TargetID || strings.HasSuffix(p.Frame.URL, "/top") {
					navigated <- p.Frame.URL
				}
			}
		},
	})
	id, err := c.Browser().CreateTarget(ctx, "about:blank", "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Browser().CloseTarget(context.Background(), id) })
	page, err := c.Session(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	load := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case got := <-loaded:
				if got == id {
					return
				}
			case <-ctx.Done():
				t.Fatal("page did not load")
			}
		}
	}
	// ask checks every target of a session and returns the frames' paths.
	ask := func(s *cdp.Session) (paths []string) {
		t.Helper()
		nodes, _ := targets(ctx, t, s)
		for _, node := range nodes {
			object, err := s.ResolveNode(ctx, node)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			err = s.CallFunctionOn(ctx, object, `function() { return [this.getAttribute('data-real'), location.pathname] }`, &got)
			if err != nil {
				t.Fatal(err)
			}
			if got[0] != "real" {
				t.Errorf("%s: the page answered %q", got[1], got[0])
			}
			paths = append(paths, got[1])

			err = s.CallFunctionOn(ctx, object, `function() { return JSON.parse(this.textContent) }`, nil)
			if err == nil || strings.Contains(err.Error(), "words") {
				t.Errorf("error of a script: %v", err)
			}
		}
		if _, seen := targets(ctx, t, s); seen {
			t.Errorf("the page saw a call, in %v", paths)
		}
		return paths
	}

	load(page.Navigate(ctx, here+"/top"))
	if got := ask(page); !slices.Equal(got, []string{"/top", "/near"}) {
		t.Errorf("the page and its frame of the same site: %v", got)
	}
	all, err := c.Browser().GetTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var other []string
	for _, info := range all {
		if info.Type == "iframe" && strings.HasSuffix(info.URL, "/far") {
			s, err := c.Session(ctx, info.TargetID)
			if err != nil {
				t.Fatal(err)
			}
			other = append(other, ask(s)...)
		}
	}
	if !slices.Equal(other, []string{"/far"}) {
		t.Errorf("the frame of another site: %v", other)
	}

	// Each document gets a world of its own, one come back to as well.
	load(page.Navigate(ctx, here+"/next"))
	if got := ask(page); !slices.Equal(got, []string{"/next"}) {
		t.Errorf("after a navigation: %v", got)
	}
	current, history, err := page.GetNavigationHistory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A page restored from Chrome's cache fires no load event.
	for len(navigated) > 0 {
		<-navigated
	}
	if err := page.NavigateToHistoryEntry(ctx, history[current-1].ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-navigated:
	case <-ctx.Done():
		t.Fatal("did not go back")
	}
	if got := ask(page); !slices.Equal(got, []string{"/top", "/near"}) {
		t.Errorf("after going back: %v", got)
	}
}

func TestChromeDialingIsNotHeldUpByAPageWithADialogOpen(t *testing.T) {
	url := chromeURL(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<script>addEventListener('load', () => setTimeout(() => alert('stays')))</script>`)
	}))
	t.Cleanup(srv.Close)

	opened := make(chan struct{}, 1)
	first, ctx := dial(t, url, cdp.Options{
		Setup: func(ctx context.Context, s *cdp.Session) error { return s.PageEnable(ctx) },
		Events: func(e cdp.Event) {
			if e.Method == "Page.javascriptDialogOpening" {
				opened <- struct{}{}
			}
		},
	})
	id, err := first.Browser().CreateTarget(ctx, "about:blank", "", false)
	if err != nil {
		t.Fatal(err)
	}
	page, err := first.Session(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := page.Navigate(ctx, srv.URL); err != nil {
		t.Fatal(err)
	}
	select {
	case <-opened:
	case <-ctx.Done():
		t.Fatal("no dialog")
	}
	first.Close()

	// Far less than a call may take, far more than the dial does.
	short, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := cdp.Dial(short, url, cdp.Options{
		Setup: func(ctx context.Context, s *cdp.Session) error {
			return s.FetchEnable(ctx, cdp.FetchPattern{ResourceType: "Document"})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Browser().CloseTarget(context.Background(), id)
		c.Close()
	})
	if _, err := c.Session(short, id); err != nil {
		t.Fatal(err)
	}
}
