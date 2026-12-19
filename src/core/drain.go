package core

import "time"

// RunWithTimeout runs fn in its own goroutine and waits at most d for it to
// return, reporting whether it finished in time.
//
// Shutdown paths use it so a socket close blocked by traffic in flight cannot
// stall a service restart: the process must be gone before the new binary binds
// the same port, otherwise the upgrade fails.
func RunWithTimeout(d time.Duration, fn func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}
