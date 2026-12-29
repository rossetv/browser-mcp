package drive

import "time"

// SetFrameTimeout and SetMaxSize return what puts the old value back.
func SetFrameTimeout(d time.Duration) func() {
	old := frameTimeout
	frameTimeout = d
	return func() { frameTimeout = old }
}

func SetMaxSize(n int) func() {
	old := maxSize
	maxSize = n
	return func() { maxSize = old }
}
