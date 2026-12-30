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

func TestRunKeepsChromeAndEndsItCleanly(t *testing.T) {
	dir := shortDir(t)
	events := filepath.Join(dir, "events")
	chromeDir := filepath.Join(dir, "chrome")
	profile := filepath.Join(dir, "profile")
	pid := filepath.Join(dir, "pid")
	// Version folders are named as Debian names the package.
	const v1, v2 = "159.0.8154.112-1", "159.0.8154.113-1"

	// Each fake says when it is ready, and what it saw.
	xvnc := script(t, filepath.Join(dir, "xvnc"), `
sock=$(echo "$*" | sed 's/.*-rfbunixpath \([^ ]*\).*/\1/')
trap 'kill $!; if grep -q saved-`+v2+` `+events+`; then echo screen-ended-after; else echo screen-ended-first; fi >>`+events+`; exit 0' TERM
sleep 1000 &
touch "$sock"
wait
`)
	openbox := script(t, filepath.Join(dir, "openbox"), "echo openbox-$DISPLAY >>"+events+"\n")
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
		Addr: "127.0.0.1:0", Xvnc: xvnc, Openbox: openbox, ChromeBin: "chrome",
		RFBSocket: filepath.Join(dir, "x", "r"), NativeSocket: filepath.Join(dir, "s", "n"),
		CDPAddr: chrome.addr, Profile: profile, ChromeDir: chromeDir,
		Log:       slog.New(slog.NewTextHandler(log, nil)),
		retry:     50 * time.Millisecond,
		listening: func(a net.Addr) { addr <- a.String() },
	}
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		t.Fatal(err)
	}
	limit.Cur = 0
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		t.Fatal(err)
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
	if strings.Contains(got, "left-Singleton") {
		t.Error("a stale lock was there when Chrome started")
	}
	args := got[strings.Index(got, "started-"+v1+" "):]
	args, _, _ = strings.Cut(args, "\n")
	_, port, _ := net.SplitHostPort(o.CDPAddr)
	want := "started-" + v1 + " --remote-debugging-port=" + port + " --user-data-dir=" + profile +
		" --password-store=basic --force-device-scale-factor=2 --no-first-run --no-default-browser-check --hide-crash-restore-bubble"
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
	if status := call(t, at, "POST", "/restart", ""); status != http.StatusNoContent {
		t.Fatalf("restart = %d", status)
	}
	if b, _ := os.ReadFile(events); !strings.Contains(string(b), "saved-"+v1) {
		t.Fatal("restart answered before the old Chrome had saved")
	}
	waitFor(t, events, "started-"+v2+" ")
	for end := time.Now().Add(patience); s.Chrome != wire.ChromeUp || s.Version != v2; s = getState(t, at) {
		if time.Now().After(end) {
			t.Fatalf("never up: %+v", s)
		}
		time.Sleep(10 * time.Millisecond)
	}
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
	if b, _ := os.ReadFile(events); !strings.Contains(string(b), "saved-"+v2+"\nscreen-ended-after") {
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
