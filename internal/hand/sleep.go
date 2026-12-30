package hand

import (
	"context"
	"net/http"
	"os"
	"sync"
	"time"

	"browser-mcp/internal/wire"
)

// keep runs the screen and Chrome for as long as they are wanted, until ctx is
// done. A wake while Chrome is ending is done once it has ended.
func (h *hand) keep(ctx context.Context) {
	for ctx.Err() == nil {
		if h.rests() {
			select {
			case <-ctx.Done():
			case <-h.wished:
			case r := <-h.restart:
				close(r)
			}
			continue
		}
		run, end := context.WithCancel(ctx)
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			h.run(run)
		}()
		for h.wanted() && ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-h.wished:
			}
		}
		end()
		<-ended
	}
}

// run keeps the screen and Chrome running until ctx is done. Chrome is ended
// first, and cleanly.
func (h *hand) run(ctx context.Context) {
	h.mu.Lock()
	h.unwell = false
	h.mu.Unlock()
	// The screen has a context of its own: it must outlive Chrome.
	screen, endScreen := context.WithCancel(context.Background())
	defer endScreen()
	var screens sync.WaitGroup
	screens.Go(func() { h.supervise(screen, h.xvnc()) })
	screens.Go(func() { h.supervise(screen, h.openbox()) })
	look := time.NewTicker(h.poll)
	defer look.Stop()
	go h.mind(ctx, look.C, os.DirFS("/proc"))

	h.supervise(ctx, h.chromeProcess())
	endScreen()
	screens.Wait()
	// What is left of it would pass for the next screen, which is not ready yet.
	_ = os.Remove(h.RFBSocket)
}

// rests says that Chrome is not wanted, and then calls it asleep.
func (h *hand) rests() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.awake {
		return false
	}
	if h.chrome != wire.ChromeAsleep {
		h.chrome, h.version = wire.ChromeAsleep, ""
		h.changedLocked()
	}
	return true
}

func (h *hand) wanted() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.awake
}

func (h *hand) want(awake bool) {
	h.mu.Lock()
	h.awake = awake
	if awake && h.chrome == wire.ChromeAsleep {
		h.chrome = wire.ChromeStarting
		h.changedLocked()
	}
	h.mu.Unlock()
	select {
	case h.wished <- struct{}{}:
	default:
	}
}

// postWake answers at once: the state tells when Chrome is up.
func (h *hand) postWake(w http.ResponseWriter, _ *http.Request) {
	h.want(true)
	w.WriteHeader(http.StatusNoContent)
}

// postSleep answers once Chrome and its screen have gone, or 409 when they were
// wanted again before that.
func (h *hand) postSleep(w http.ResponseWriter, r *http.Request) {
	changed, unwatch := h.watchState()
	defer unwatch()
	h.want(false)
	for {
		h.mu.Lock()
		awake, asleep := h.awake, h.chrome == wire.ChromeAsleep
		h.mu.Unlock()
		switch {
		case awake:
			http.Error(w, "wanted again", http.StatusConflict)
			return
		case asleep:
			w.WriteHeader(http.StatusNoContent)
			return
		}
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		}
	}
}
