//go:build unix

package agent

import (
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

// lockWait is how long a starting agent keeps trying to take the instance lock.
// A restart (or the root copy started by an elevation) begins while the old
// process is still exiting, and failing instantly there would leave the card
// with no agent at all.
const lockWait = 10 * time.Second

// LockAgentInstance makes sure only one agent process uses this config
// directory (lc0 and wg0 sharing lasitan-cluster-agent.json would otherwise
// kick each other off the Master control stream forever).
func LockAgentInstance() (unlock func(), err error) {
	f, err := openLockFile()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockWait)
	for {
		locked := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil
		if locked {
			break
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, lockFail(errors.New("lock held for longer than " + lockWait.String()))
		}
		time.Sleep(200 * time.Millisecond)
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		_ = f.Close()
	}, nil
}
