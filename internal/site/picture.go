package site

import (
	"net/http"

	"github.com/coder/websocket"

	"browser-mcp/internal/view"
	"browser-mcp/internal/wire"
)

// picture copies the screen to the page for as long as the proof holds and the
// browser is not locked.
func (s *Site) picture(w http.ResponseWriter, r *http.Request) {
	if s.locked() {
		refuse(w)
		return
	}
	ws, ctx, cancel, _, ok := s.socket(w, r)
	if !ok {
		return
	}
	defer cancel()
	go func() {
		for {
			// Taken before the look, so that no lock can slip between.
			changed := s.Wheel.Changed()
			if s.locked() {
				cancel()
				return
			}
			select {
			case <-changed:
			case <-ctx.Done():
				return
			}
		}
	}()
	screen, err := s.Hand.Screen(ctx)
	if err != nil {
		s.Log.Warn("the screen could not be reached")
		return
	}
	defer func() { _ = screen.Close() }()
	if s.locked() {
		return
	}
	_ = view.Picture(websocket.NetConn(ctx, ws, websocket.MessageBinary), screen)
}

func (s *Site) locked() bool { return s.Wheel.Holder() == wire.HolderLocked }
