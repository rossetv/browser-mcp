package drive

import (
	"context"
	"time"
)

func (d *Driver) SetFrameTimeout(to time.Duration) { d.frameTimeout = to }

func (d *Driver) SetMaxSize(n int) { d.maxSize = n }

// SetClock has the driver go by a clock of the test's, and run pass in place of a wait.
func (d *Driver) SetClock(now func() time.Time, pass func(time.Duration)) {
	d.now = now
	d.wait = func(_ context.Context, long time.Duration) error {
		pass(long)
		return nil
	}
}
