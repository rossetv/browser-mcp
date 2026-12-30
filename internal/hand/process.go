package hand

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/coder/websocket/wsjson"

	"browser-mcp/internal/wire"
)

// process is something hand keeps running.
type process struct {
	name string
	// command gives what to run now, or nil while it cannot run yet.
	command func(context.Context) *exec.Cmd
	// started and ended are called around each run; both may be nil.
	started func(context.Context)
	ended   func()
	// end asks a run to end. Where it is nil or fails, a SIGTERM does.
	end func() error
	// restart, when not nil, asks for a fresh start; the channel sent is closed
	// once the old run has gone.
	restart <-chan chan struct{}
}

// supervise keeps p running until ctx is done, restarting what dies, slower
// each time. It has a run end by itself, and kills only after stopWait.
func (h *hand) supervise(ctx context.Context, p process) {
	delay := h.retry
	for ctx.Err() == nil {
		run, end := context.WithCancel(ctx)
		cmd := p.command(run)
		if cmd == nil {
			end()
			select {
			case <-ctx.Done():
			case <-time.After(h.retry / 5):
			case r := <-p.restart:
				close(r)
			}
			continue
		}
		cmd.Cancel = func() error {
			if p.end != nil && p.end() == nil {
				return nil
			}
			return cmd.Process.Signal(syscall.SIGTERM)
		}
		cmd.WaitDelay = h.stopWait
		cmd.Env = append(os.Environ(), "DISPLAY="+h.Display)
		// Their output is left unset, and so discarded: Chrome writes addresses there.

		began := time.Now()
		exited := make(chan error, 1)
		if err := cmd.Start(); err != nil {
			exited <- err
		} else {
			go func() { exited <- cmd.Wait() }()
			if p.started != nil {
				go p.started(run)
			}
		}

		var asked chan struct{}
		var err error
		select {
		case err = <-exited:
		case asked = <-p.restart:
			end()
			err = <-exited
		case <-ctx.Done():
			err = <-exited
		}
		end()
		if p.ended != nil {
			p.ended()
		}
		if asked != nil {
			close(asked)
			delay = h.retry
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if time.Since(began) > time.Minute {
			delay = h.retry
		}
		h.Log.Warn("process ended", "name", p.name, "error", err, "again_in", delay)
		select {
		case <-ctx.Done():
		case <-time.After(delay):
			delay = min(2*delay, 30*h.retry)
		case r := <-p.restart:
			close(r)
			delay = h.retry
		}
	}
}

func (h *hand) xvnc() process {
	return process{name: "Xvnc", started: h.setKeys, ended: h.screenGone, command: func(ctx context.Context) *exec.Cmd {
		// A socket left behind would look like a screen that is there.
		_ = os.Remove(h.RFBSocket)
		return exec.CommandContext(ctx, h.Xvnc, h.Display,
			// The picture is for a finger: with a pointer on the screen, a viewer that is not moving it
			// is sent one drawn in.
			"-geometry", "1000x1800", "-depth", "24", "-nocursor",
			"-SecurityTypes", "None", "-rfbport", "-1", "-rfbunixpath", h.RFBSocket,
			"-nolisten", "tcp", "-AcceptCutText=0", "-SendCutText=0", "-AlwaysShared")
	}}
}

// setKeys gives the screen a keyboard that also has the accented letters of Western Europe,
// its other keys as on an American one. Only then is the screen ready.
func (h *hand) setKeys(ctx context.Context) {
	for ctx.Err() == nil {
		wait := h.retry / 5
		if _, err := os.Stat(h.RFBSocket); err == nil {
			err = exec.CommandContext(ctx, h.Setxkbmap, "-display", h.Display, "eu").Run()
			if err == nil {
				h.mu.Lock()
				defer h.mu.Unlock()
				// ctx ends before the screen is marked as gone.
				if ctx.Err() == nil {
					h.screen = true
				}
				return
			}
			h.Log.Warn("the keyboard is not set", "error", err)
			wait = h.retry
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

func (h *hand) screenGone() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.screen = false
}

func (h *hand) screenReady() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.screen
}

func (h *hand) openbox() process {
	return process{name: "openbox", command: func(ctx context.Context) *exec.Cmd {
		if !h.screenReady() {
			return nil
		}
		return exec.CommandContext(ctx, h.Openbox)
	}}
}

func (h *hand) chromeProcess() process {
	var version string
	return process{
		name:    "Chrome",
		restart: h.restart,
		end:     h.closeChrome,
		command: func(ctx context.Context) *exec.Cmd {
			dir, err := filepath.EvalSymlinks(filepath.Join(h.ChromeDir, "current"))
			if err != nil {
				h.setChrome(wire.ChromeGetting, "")
				return nil
			}
			version = filepath.Base(dir)
			h.setChrome(wire.ChromeStarting, version)
			if !h.screenReady() {
				return nil
			}
			// Left by a Chrome that was killed, or ran in another container; they stop a start.
			stale, _ := filepath.Glob(filepath.Join(h.Profile, "Singleton*"))
			for _, f := range stale {
				if err := os.Remove(f); err != nil {
					h.Log.Warn("a stale lock stays", "error", err)
				}
			}
			_, port, _ := net.SplitHostPort(h.CDPAddr)
			return exec.CommandContext(ctx, filepath.Join(dir, h.ChromeBin),
				"--remote-debugging-port="+port,
				"--user-data-dir="+h.Profile,
				"--password-store=basic",
				"--force-device-scale-factor=2",
				"--no-first-run",
				"--no-default-browser-check",
				"--hide-crash-restore-bubble",
				// With no graphics card there is nothing to gain, and only without its GPU
				// mode does the process that draws get a sandbox of its own.
				"--disable-gpu")
		},
		started: func(ctx context.Context) {
			for ctx.Err() == nil {
				if _, err := h.debuggerURL(ctx); err == nil {
					h.awaitPage(ctx)
					h.mu.Lock()
					defer h.mu.Unlock()
					// ctx ends before the run is marked as down.
					if ctx.Err() == nil {
						h.chrome = wire.ChromeUp
						h.changedLocked()
					}
					return
				}
				select {
				case <-ctx.Done():
				case <-time.After(h.retry / 5):
				}
			}
		},
		ended: func() {
			h.chromeGone()
			h.setChrome(wire.ChromeDown, "")
		},
	}
}

// awaitPage waits until the extension tells of a page. By then Chrome has brought its
// tabs back: one that comes while Claude connects would hold that up.
func (h *hand) awaitPage(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, h.tabsWait)
	defer cancel()
	changed, unwatch := h.watchState()
	defer unwatch()
	for {
		h.mu.Lock()
		there := h.page != nil
		h.mu.Unlock()
		if there {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

// closeChrome has Chrome close as at a person's hand, and no page can stop it. At a SIGTERM
// Chrome leaves at once, without the cookies and tabs of the last seconds.
func (h *hand) closeChrome() error {
	ctx, cancel := context.WithTimeout(context.Background(), h.cutWait)
	defer cancel()
	c, err := h.dialChrome(ctx, &relay{})
	if err != nil {
		return err
	}
	defer func() { _ = c.CloseNow() }()
	if err := wsjson.Write(ctx, c, map[string]any{"id": 1, "method": "Browser.close"}); err != nil {
		return err
	}
	// The connection may end before an answer, as Chrome is ending.
	_, _, _ = c.Read(ctx)
	return ctx.Err()
}
