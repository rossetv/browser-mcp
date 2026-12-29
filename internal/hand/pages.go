package hand

// A Chrome that has run into the limit on processes loses every page process
// and can start none again, while its main process stays and still answers its
// debugging port. Only a restart brings it back.

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"time"

	"browser-mcp/internal/wire"
)

const (
	pagesGoneWait = 30 * time.Second
	// pagesGoneMost is the longest wait before a restart that has not helped is tried again.
	pagesGoneMost = 30 * time.Minute
)

// pageWatch is what mind remembers from one look to the next.
type pageWatch struct {
	since    time.Time // when the pages were first seen to be lost, zero while they are not
	restarts int       // those since the extension was last there
}

// lost reports whether Chrome is now to be restarted: its extension has been
// gone for a while in which Chrome was up and had no page process. Then no page
// is left that a person could be typing in. Each restart that brings no
// extension doubles the wait before the next. procs is /proc.
func (h *hand) lost(w *pageWatch, now time.Time, procs fs.FS) bool {
	h.mu.Lock()
	up, extension := h.chrome == wire.ChromeUp, h.ext != nil
	if extension {
		w.restarts, h.unwell = 0, false
	}
	h.mu.Unlock()
	if !up || extension || hasPageProcess(procs) {
		w.since = time.Time{}
		return false
	}
	if w.since.IsZero() {
		w.since = now
	}
	gone := now.Sub(w.since)
	if w.restarts > 0 && gone >= pagesGoneWait {
		h.mu.Lock()
		h.unwell = true
		h.changedLocked()
		h.mu.Unlock()
	}
	if gone < min(pagesGoneWait<<min(w.restarts, 10), pagesGoneMost) {
		return false
	}
	w.since = time.Time{}
	w.restarts++
	return true
}

// mind restarts Chrome when lost says so, looking at each tick.
func (h *hand) mind(ctx context.Context, ticks <-chan time.Time, procs fs.FS) {
	var w pageWatch
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticks:
			if !h.lost(&w, now, procs) {
				continue
			}
		}
		h.Log.Warn("Chrome has lost its pages and its extension and is restarted")
		// Not during a cut, which must not find Chrome half gone.
		h.turn.Lock()
		ended := make(chan struct{})
		select {
		case h.restart <- ended:
			<-ended
			h.chromeGone()
		case <-ctx.Done():
		}
		h.turn.Unlock()
	}
}

// hasPageProcess is true also when the processes cannot be listed. A zombie has
// an empty command line, so it does not count.
func hasPageProcess(procs fs.FS) bool {
	lines, err := fs.Glob(procs, "[0-9]*/cmdline")
	// No process at all is a list that cannot be trusted: hand is one itself.
	if err != nil || len(lines) == 0 {
		return true
	}
	return slices.ContainsFunc(lines, func(name string) bool {
		b, _ := fs.ReadFile(procs, name)
		// Chrome rewrites its children's command lines with spaces in place of NULs.
		args := strings.FieldsFunc(string(b), func(r rune) bool { return r == 0 || r == ' ' })
		return slices.Contains(args, "--type=renderer")
	})
}
