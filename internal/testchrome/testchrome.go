// Package testchrome lends tests a headless Chrome with a throwaway profile, which
// goes with the test process, however that ends.
package testchrome

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"browser-mcp/internal/nodump"
)

// ErrNone says there is no Chrome on this machine.
var ErrNone = errors.New("no Chrome")

// The guard is the parent of Chrome. It reads until the pipe from the test process
// closes, which a panic, a time limit and a kill all do, and then ends Chrome.
const guard = `
	dir=$0
	"$@" &
	chrome=$!
	cat >/dev/null
	# Chrome keeps its socket outside the profile, and leaves the folder of it.
	socket=$(readlink "$dir/SingletonSocket")
	kill "$chrome" 2>/dev/null
	( sleep 10; kill -9 "$chrome" ) >/dev/null 2>&1 &
	last=$!
	wait "$chrome"
	kill "$last" 2>/dev/null
	held=${socket%/*}
	case $held in */com.google.Chrome.*) rm -f "$held/SingletonSocket" "$held/SingletonCookie"; rmdir "$held" ;; esac 2>/dev/null
	for i in 1 2 3 4 5 6 7 8 9 10; do rm -rf "$dir" 2>/dev/null && break; sleep 0.5; done
`

func find() (string, error) {
	for _, name := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"google-chrome", "google-chrome-stable", "chromium",
	} {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	return "", ErrNone
}

// Start starts Chrome on a port of its own and gives its DevTools WebSocket. stop
// returns once nothing of it is left.
func Start(flags ...string) (url string, stop func(), err error) {
	bin, err := find()
	if err != nil {
		return "", nil, err
	}
	// Where that is not allowed, a page that crashes may only take longer to end.
	_ = nodump.Set()
	dir, err := os.MkdirTemp("", "test-chrome-")
	if err != nil {
		return "", nil, err
	}
	args := append([]string{"-c", guard, dir, bin, "--headless=new", "--remote-debugging-port=0", "--user-data-dir=" + dir,
		"--no-first-run", "--no-default-browser-check", "--use-mock-keychain", "--password-store=basic",
		"--disable-background-networking", "--disable-component-update", "--disable-sync",
		"--disable-features=MacAppCodeSignClone"}, flags...)
	cmd := exec.Command("/bin/sh", append(args, "about:blank")...)
	// An interrupt from the keyboard is for the tests: the guard ends after them.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	hold, err := cmd.StdinPipe()
	if err != nil {
		return "", nil, errors.Join(err, os.RemoveAll(dir))
	}
	said, err := cmd.StderrPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return "", nil, errors.Join(err, os.RemoveAll(dir))
	}
	found := make(chan string, 1)
	go func() {
		lines := bufio.NewScanner(said)
		for lines.Scan() {
			if u, ok := strings.CutPrefix(lines.Text(), "DevTools listening on "); ok {
				found <- u
			}
		}
		_, _ = io.Copy(io.Discard, said)
	}()
	stop = func() {
		_ = hold.Close()
		// Not cmd.Wait, which would close what is still read: only the guard is waited for.
		_, _ = cmd.Process.Wait()
	}
	select {
	case url = <-found:
		return url, stop, nil
	case <-time.After(60 * time.Second):
		stop()
		return "", nil, errors.New("chrome did not say where it listens")
	}
}
