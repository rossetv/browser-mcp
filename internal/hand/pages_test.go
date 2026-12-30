package hand

import (
	"io/fs"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"browser-mcp/internal/wire"
)

func processes(cmdlines ...string) fs.FS {
	list := fstest.MapFS{}
	for i, c := range cmdlines {
		list[strconv.Itoa(i+1)+"/cmdline"] = &fstest.MapFile{Data: []byte(c)}
	}
	return list
}

// noPages is a Chrome that has lost its pages: its main process, a zygote and a
// zombie that was a page process.
var noPages = processes("chrome\x00--user-data-dir=/profile/p", "chrome --type=zygote", "")

var noon = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func at(seconds int) time.Time { return noon.Add(time.Duration(seconds) * time.Second) }

// minded is hand with Chrome up and no extension, and a look at a moved clock.
func minded(t *testing.T) (served, func(seconds int, procs fs.FS) bool) {
	s := newFakeChrome(t).serve(Options{})
	s.setChrome(wire.ChromeUp, "1")
	w := &pageWatch{}
	return s, func(seconds int, procs fs.FS) bool { return s.lost(w, at(seconds), procs) }
}

func TestAChromeWithoutPagesOrExtensionIsRestartedAfterAWhile(t *testing.T) {
	_, look := minded(t)
	if look(0, noPages) || look(29, noPages) {
		t.Fatal("restarted before 30 s")
	}
	if !look(30, noPages) {
		t.Fatal("not restarted after 30 s")
	}
}

func TestAChromeThatIsOnlySlowIsLeftAlone(t *testing.T) {
	for name, c := range map[string]struct {
		chrome wire.Chrome
		procs  fs.FS
	}{
		"starting":                {wire.ChromeStarting, noPages},
		"being downloaded":        {wire.ChromeGetting, noPages},
		"down":                    {wire.ChromeDown, noPages},
		"with a page process":     {wire.ChromeUp, processes("chrome", "chrome\x00--type=renderer\x00--lang=en")},
		"with a retitled process": {wire.ChromeUp, processes("chrome", "/opt/chrome --type=renderer --lang=en")},
		"processes not listed":    {wire.ChromeUp, fstest.MapFS{}},
	} {
		t.Run(name, func(t *testing.T) {
			s, look := minded(t)
			s.setChrome(c.chrome, "1")
			if look(0, c.procs) || look(3600, c.procs) {
				t.Fatal("restarted")
			}
		})
	}
}

func TestAPageProcessSeenInBetweenStartsTheWaitAgain(t *testing.T) {
	_, look := minded(t)
	look(0, noPages)
	look(20, processes("chrome --type=renderer"))
	if look(30, noPages) || look(59, noPages) {
		t.Fatal("restarted though there was a page process 30 s before")
	}
}

// connect stands in for the extension's native host.
func (s served) connect() net.Conn {
	s.t.Helper()
	c, err := net.Dial("unix", s.NativeSocket)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = c.Close() })
	for end := time.Now().Add(patience); ; time.Sleep(time.Millisecond) {
		s.mu.Lock()
		there := s.ext != nil
		s.mu.Unlock()
		if there {
			return c
		}
		if time.Now().After(end) {
			s.t.Fatal("the extension never connected")
		}
	}
}

func TestAChromeWithItsExtensionIsLeftAlone(t *testing.T) {
	s, look := minded(t)
	s.connect()
	if look(0, noPages) || look(3600, noPages) {
		t.Fatal("restarted")
	}
}

func TestARestartThatDoesNotHelpIsTriedEverMoreSeldomAndShows(t *testing.T) {
	s, look := minded(t)
	look(0, noPages)
	if !look(30, noPages) {
		t.Fatal("no first restart")
	}
	if got := getState(t, s.addr).Chrome; got != wire.ChromeUp {
		t.Fatalf("after one restart, not yet known to be in vain, Chrome is %q", got)
	}
	// The new Chrome is no better: the wait is now a minute, then two.
	look(40, noPages)
	if look(70, noPages) {
		t.Fatal("restarted again after 30 s")
	}
	if got := getState(t, s.addr).Chrome; got != wire.ChromeDown {
		t.Fatalf("after a restart in vain Chrome is %q", got)
	}
	if !look(100, noPages) {
		t.Fatal("no second restart")
	}
	look(110, noPages)
	if look(229, noPages) || !look(230, noPages) {
		t.Fatal("the third restart is not two minutes after")
	}
	if got := getState(t, s.addr).Chrome; got != wire.ChromeDown {
		t.Fatalf("between restarts in vain Chrome is %q", got)
	}

	c := s.connect()
	if got := getState(t, s.addr).Chrome; got != wire.ChromeUp {
		t.Fatalf("with its extension back Chrome is %q", got)
	}
	look(240, noPages)
	_ = c.Close()
	for getState(t, s.addr); ; time.Sleep(time.Millisecond) {
		s.mu.Lock()
		gone := s.ext == nil
		s.mu.Unlock()
		if gone {
			break
		}
	}
	look(250, noPages)
	if !look(280, noPages) {
		t.Fatal("the wait is not 30 s again after Chrome was well")
	}
}

func TestTheRestartKeepsClaudeOut(t *testing.T) {
	s := newFakeChrome(t).serve(Options{})
	log := &syncBuffer{}
	s.Log = slog.New(slog.NewTextHandler(log, nil))
	s.setChrome(wire.ChromeUp, "1")
	ctx := testContext(t)
	ticks := make(chan time.Time)
	go s.mind(ctx, ticks, noPages)
	ticks <- at(0)
	ticks <- at(30)
	select {
	case ended := <-s.restart:
		close(ended)
	case <-ctx.Done():
		t.Fatal("no restart")
	}
	ticks <- at(31) // taken only once the restart is through
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.in {
		t.Error("Claude was let in")
	}
	if n := strings.Count(log.String(), "\n"); n != 1 {
		t.Errorf("%d lines logged:\n%s", n, log)
	}
}

func TestANewChromeIsWaitedForUntilItShowsAPage(t *testing.T) {
	const wait = 50 * time.Millisecond
	s := newFakeChrome(t).serve(Options{tabsWait: wait})
	events, _, err := s.dial("/events")
	if err != nil {
		t.Fatal(err)
	}
	e := connectExtension(t, s.NativeSocket)
	e.send(`{"t":"state","page":null,"bars":5,"focused":null}`)
	watch(t, events, func(st wire.State) bool { return st.Bars == 5 })
	began := time.Now()
	s.awaitPage(testContext(t))
	if took := time.Since(began); took < wait {
		t.Errorf("without a page it waited %v", took)
	}

	s.tabsWait = time.Hour
	e.send(`{"t":"state","page":{"url":"https://harbourstays.example/"},"bars":87,"focused":null}`)
	ctx := testContext(t)
	s.awaitPage(ctx)
	if ctx.Err() != nil {
		t.Error("it went on waiting with a page there")
	}
}
