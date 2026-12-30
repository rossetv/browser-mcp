package hand

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"browser-mcp/internal/wire"
)

func script(t *testing.T, path, text string) string {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+text), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// waitFor returns the file's text once it holds want.
func waitFor(t *testing.T, path, want string) string {
	for end := time.Now().Add(patience); ; time.Sleep(10 * time.Millisecond) {
		b, _ := os.ReadFile(path)
		if strings.Contains(string(b), want) {
			return string(b)
		}
		if time.Now().After(end) {
			t.Fatalf("%q never appeared in %q", want, b)
		}
	}
}

func getState(t *testing.T, addr string) wire.State {
	req, err := http.NewRequestWithContext(testContext(t), http.MethodGet, "http://"+addr+"/state", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = wire.HandHost
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var s wire.State
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Version folders are named as Debian names the package.
const v1, v2 = "159.0.8154.112-1", "159.0.8154.113-1"

// running is Run with a stand-in for each program, which writes to events what it does.
type running struct {
	o      Options
	at     string // where it listens
	events string
	log    *syncBuffer
	end    context.CancelFunc
	ran    chan error
	chrome *fakeChrome
}

// duringSave does something as Chrome is told to close, and before it does.
func (r running) duringSave(do func()) {
	r.chrome.mu.Lock()
	defer r.chrome.mu.Unlock()
	ends := r.chrome.close
	r.chrome.close = func() {
		do()
		ends()
	}
}

func startRun(t *testing.T) running {
	dir := shortDir(t)
	events := filepath.Join(dir, "events")
	chromeDir := filepath.Join(dir, "chrome")
	profile := filepath.Join(dir, "profile")
	pid, screenPid := filepath.Join(dir, "pid"), filepath.Join(dir, "screen-pid")

	// Each fake says when it is ready, and what it saw.
	xvnc := script(t, filepath.Join(dir, "xvnc"), `
sock=$(echo "$*" | sed 's/.*-rfbunixpath \([^ ]*\).*/\1/')
trap 'kill $!; if kill -0 $(cat `+pid+`); then echo screen-ended-first; else echo screen-ended-after; fi >>`+events+`; exit 0' TERM
sleep 1000 &
echo $$ >`+screenPid+`
touch "$sock"
wait
`)
	openbox := script(t, filepath.Join(dir, "openbox"), "echo openbox-$DISPLAY >>"+events+"\n")
	setxkbmap := script(t, filepath.Join(dir, "setxkbmap"), "sleep 0.2; echo keys-$* >>"+events+"\n")
	for _, v := range []string{v1, v2} {
		// Saving takes a while: a kill would leave no mark of it. At a SIGTERM Chrome saves nothing.
		script(t, filepath.Join(chromeDir, v, "chrome"), `
trap 'sleep 0.3; echo saved-`+v+` >>`+events+`; kill $!; exit 0' USR1
trap 'kill $!; exit 0' TERM
echo $$ >`+pid+`
echo https://secret.example/ ; echo https://secret.example/ >&2
ls `+profile+` | sed 's/^/left-/' >>`+events+`
sleep 1000 &
echo "started-`+v+` $*" >>`+events+`
wait
`)
	}
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	// Chrome's lock is a link to nowhere.
	if err := os.Symlink("elsewhere-1", filepath.Join(profile, "SingletonLock")); err != nil {
		t.Fatal(err)
	}

	chrome := newFakeChrome(t)
	chrome.close = func() {
		b, _ := os.ReadFile(pid)
		id, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			t.Error(err)
			return
		}
		if err := syscall.Kill(id, syscall.SIGUSR1); err != nil {
			t.Error(err)
		}
	}
	log := &syncBuffer{}
	addr := make(chan string, 1)
	o := Options{
		Addr: "127.0.0.1:0", Xvnc: xvnc, Openbox: openbox, Setxkbmap: setxkbmap, ChromeBin: "chrome",
		RFBSocket: filepath.Join(dir, "x", "r"), NativeSocket: filepath.Join(dir, "s", "n"),
		CDPAddr: chrome.addr, Profile: profile, ChromeDir: chromeDir,
		Log:       slog.New(slog.NewTextHandler(log, nil)),
		retry:     50 * time.Millisecond,
		tabsWait:  time.Millisecond,
		listening: func(a net.Addr) { addr <- a.String() },
	}
	ctx, end := context.WithCancel(context.Background())
	ran := make(chan error, 1)
	go func() {
		ran <- Run(ctx, o)
		close(ran)
	}()
	// A failed test must still wait for the fakes to be ended.
	t.Cleanup(func() {
		end()
		<-ran
	})
	var at string
	select {
	case at = <-addr:
	case err := <-ran:
		t.Fatal(err)
	}
	return running{o, at, events, log, end, ran, chrome}
}

// awaits returns once the state says so of Chrome.
func (r running) awaits(t *testing.T, want wire.Chrome) wire.State {
	t.Helper()
	for end := time.Now().Add(patience); ; time.Sleep(10 * time.Millisecond) {
		s := getState(t, r.at)
		if s.Chrome == want {
			return s
		}
		if time.Now().After(end) {
			t.Fatalf("never %s: %+v", want, s)
		}
	}
}

func (r running) orders(t *testing.T, path string) {
	t.Helper()
	if status := call(t, r.at, "POST", path, ""); status != http.StatusNoContent {
		t.Fatalf("%s = %d", path, status)
	}
}

func TestRunKeepsChromeAndEndsItCleanly(t *testing.T) {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		t.Fatal(err)
	}
	limit.Cur = 0
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		t.Fatal(err)
	}
	h := startRun(t)
	o, at, events, log, end, ran, chromeDir, profile := h.o, h.at, h.events, h.log, h.end, h.ran, h.o.ChromeDir, h.o.Profile

	if s := getState(t, at); s.Chrome != wire.ChromeAsleep {
		t.Fatalf("before anybody needs it: %+v", s)
	}
	h.orders(t, "/wake")
	// openbox exits at once here: what dies is started again.
	waitFor(t, events, "openbox-:1\nopenbox-:1\n")
	if s := getState(t, at); s.Chrome != wire.ChromeGetting || s.Newest != "" || !s.Checked.IsZero() {
		t.Fatalf("without a Chrome: %+v", s)
	}

	current := filepath.Join(chromeDir, "current")
	if err := os.Symlink(v1, current); err != nil {
		t.Fatal(err)
	}
	got := waitFor(t, events, "started-"+v1+" ")
	if keys := strings.Index(got, "keys--display :1 eu\n"); keys < 0 || keys > strings.Index(got, "openbox") {
		t.Errorf("something ran on a screen without its keyboard: %q", got)
	}
	if strings.Contains(got, "left-Singleton") {
		t.Error("a stale lock was there when Chrome started")
	}
	args := got[strings.Index(got, "started-"+v1+" "):]
	args, _, _ = strings.Cut(args, "\n")
	_, port, _ := net.SplitHostPort(o.CDPAddr)
	want := "started-" + v1 + " --remote-debugging-port=" + port + " --user-data-dir=" + profile +
		" --password-store=basic --force-device-scale-factor=2 --no-first-run --no-default-browser-check --hide-crash-restore-bubble --disable-gpu"
	// Any other flag, such as one that marks Chrome as automated, has to be argued for here.
	if args != want {
		t.Errorf("Chrome started with %q, want %q", args, want)
	}
	t.Run("with a limit that stops core dumps", func(t *testing.T) {
		if limit.Max == 0 {
			t.Skip("the hard limit on core dumps is 0 here, and only root may raise it to the 1 that is needed")
		}
		// What Chrome inherits: with any other, a crash may copy the person's pages to the machine's disk.
		if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil || limit.Cur != 1 {
			t.Errorf("the limit is %d, want 1: %v", limit.Cur, err)
		}
	})

	if err := os.Remove(current); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(v2, current); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chromeDir, "checked"), []byte("2026-03-01T02:03:04Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := getState(t, at)
	if s.Version != v1 || s.Newest != v2 || !s.Checked.Equal(time.Date(2026, 3, 1, 2, 3, 4, 0, time.UTC)) {
		t.Errorf("after an update: %+v", s)
	}
	h.orders(t, "/restart")
	if b, _ := os.ReadFile(events); !strings.Contains(string(b), "saved-"+v1) {
		t.Fatal("restart answered before the old Chrome had saved")
	}
	waitFor(t, events, "started-"+v2+" ")
	s = h.awaits(t, wire.ChromeUp)
	// Were the two ever to differ on the newest Chrome, it would be restarted for ever.
	if s.Version != s.Newest {
		t.Errorf("running the newest, yet version %q and newest %q", s.Version, s.Newest)
	}

	end()
	select {
	case err := <-ran:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(patience):
		t.Fatal("Run did not return")
	}
	if h.said(t, "saved-"+v2) != 1 || h.said(t, "screen-ended-after") != 1 {
		b, _ := os.ReadFile(events)
		t.Errorf("Chrome was not ended cleanly before the screen:\n%s", b)
	}
	if strings.Contains(log.String(), "secret.example") {
		t.Errorf("the log holds an address: %s", log)
	}
}

func TestAChromeThatDoesNotAnswerIsEndedAllTheSame(t *testing.T) {
	chrome := newFakeChrome(t)
	chrome.silent = true
	s := chrome.serve(Options{cutWait: 50 * time.Millisecond})
	events := filepath.Join(shortDir(t), "events")
	program := script(t, filepath.Join(shortDir(t), "chrome"), `
trap 'echo ended >>`+events+`; kill $!; exit 0' TERM
sleep 1000 &
echo started >>`+events+`
wait
`)
	p := s.chromeProcess()
	p.command = func(ctx context.Context) *exec.Cmd { return exec.CommandContext(ctx, program) }
	ctx, end := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.supervise(ctx, p)
	}()
	waitFor(t, events, "started")
	end()
	<-done
	waitFor(t, events, "ended")
}

func (r running) said(t *testing.T, what string) int {
	t.Helper()
	b, err := os.ReadFile(r.events)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), what)
}

func (r running) startedAgain(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(patience); r.said(t, "started-") != 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("Chrome was not started again")
		}
	}
}

// waitedForKeys says that Chrome's second start came after the second keyboard.
func (r running) waitedForKeys(t *testing.T) {
	t.Helper()
	r.startedAgain(t)
	b, _ := os.ReadFile(r.events)
	before := string(b[:strings.LastIndex(string(b), "started-")])
	if strings.Count(before, "keys-") != 2 {
		t.Errorf("Chrome started on a screen without its keyboard:\n%s", b)
	}
}

func TestAScreenThatCrashedIsWaitedFor(t *testing.T) {
	h := startRun(t)
	if err := os.Symlink(v1, filepath.Join(h.o.ChromeDir, "current")); err != nil {
		t.Fatal(err)
	}
	h.orders(t, "/wake")
	waitFor(t, h.events, "started-")
	h.awaits(t, wire.ChromeUp)

	ends := func(file string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(filepath.Dir(h.events), file))
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
	}
	ends("screen-pid")
	for end := time.Now().Add(patience); !strings.Contains(h.log.String(), "name=Xvnc"); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the crash was not seen")
		}
	}
	ends("pid") // a Chrome that loses its screen ends too
	h.waitedForKeys(t)
}

func TestASleepEndsChromeCleanlyAndItsScreenUntilAWake(t *testing.T) {
	h := startRun(t)
	if err := os.Symlink(v1, filepath.Join(h.o.ChromeDir, "current")); err != nil {
		t.Fatal(err)
	}
	h.orders(t, "/wake")
	h.orders(t, "/wake")
	waitFor(t, h.events, "started-")
	h.awaits(t, wire.ChromeUp)

	h.orders(t, "/sleep")
	if s := getState(t, h.at); s.Chrome != wire.ChromeAsleep || s.Version != "" {
		t.Errorf("asleep: %+v", s)
	}
	if h.said(t, "saved-") != 1 || h.said(t, "screen-ended-after") != 1 {
		t.Error("asleep before Chrome had saved and its screen had gone")
	}
	// What asks a sleeping Chrome to go is answered, and wakes nothing.
	h.orders(t, "/sleep")
	h.orders(t, "/restart")
	if s := getState(t, h.at); s.Chrome != wire.ChromeAsleep || h.said(t, "started-") != 1 {
		t.Errorf("woken by a restart: %+v", s)
	}

	h.orders(t, "/wake")
	h.awaits(t, wire.ChromeUp)
	h.waitedForKeys(t)
}

func TestAWakeWhileChromeEndsStartsItOnceItHasSaved(t *testing.T) {
	h := startRun(t)
	if err := os.Symlink(v1, filepath.Join(h.o.ChromeDir, "current")); err != nil {
		t.Fatal(err)
	}
	h.orders(t, "/wake")
	waitFor(t, h.events, "started-")
	h.awaits(t, wire.ChromeUp)

	h.duringSave(func() { h.orders(t, "/wake") })
	if status := call(t, h.at, "POST", "/sleep", ""); status != http.StatusConflict {
		t.Errorf("a sleep that was overtaken = %d", status)
	}
	h.startedAgain(t)
	if h.said(t, "saved-") != 1 || h.said(t, "screen-ended-after") != 1 {
		b, _ := os.ReadFile(h.events)
		t.Errorf("not one after the other:\n%s", b)
	}
}
