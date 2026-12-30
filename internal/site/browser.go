package site

import (
	"context"
	"sync"
	"time"

	"browser-mcp/internal/wire"
)

// Run follows the browser, and once a minute restarts Chrome for a newer one if
// nobody is using it. It returns when ctx is done.
func (s *Site) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { s.follow(ctx) })
	tick, stop := s.every(time.Minute)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			s.update(ctx)
		}
	}
}

func (s *Site) follow(ctx context.Context) {
	for ctx.Err() == nil {
		_ = s.Hand.Events(ctx, func(state wire.State) { s.saw(ctx, state) })
		// hand is gone, and with it what it last said and its screen's size.
		s.saw(ctx, wire.State{Chrome: wire.ChromeDown})
		s.lose()
		wait, stop := s.timer(time.Second)
		select {
		case <-wait:
		case <-ctx.Done():
		}
		stop()
	}
}

// lose is for a screen that is gone, with its size: the next one is shaped again.
func (s *Site) lose() {
	s.ctl.Lock()
	defer s.ctl.Unlock()
	s.drop()
	s.unsized = s.box != [2]int{}
}

func (s *Site) saw(ctx context.Context, state wire.State) {
	s.mu.Lock()
	s.browser = state
	close(s.moved)
	s.moved = make(chan struct{})
	s.mu.Unlock()
	if state.Chrome == wire.ChromeAsleep {
		s.lose()
	}
	if state.Page == nil {
		return
	}
	s.ctl.Lock()
	defer s.ctl.Unlock()
	if s.unsized {
		s.size(ctx)
	}
}

// watch is closed at the next state of the browser.
func (s *Site) watch() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.moved
}

func (s *Site) update(ctx context.Context) {
	s.mu.Lock()
	b := s.browser
	s.mu.Unlock()
	newer := b.Chrome == wire.ChromeUp && b.Version != "" && b.Newest != "" && b.Newest != b.Version
	if !newer {
		return
	}
	if err := s.Wheel.Renew(ctx); err != nil {
		s.Log.Warn("Chrome could not be restarted for its update")
	}
}
