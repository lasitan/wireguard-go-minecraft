//go:build windows

package agent

import (
	"errors"
	"os/exec"
)

// errNoPrivilege exists on Windows so the shared nginx code compiles; nginx is
// not managed there in practice and there is no elevation step to take.
var errNoPrivilege = errors.New("需要 root 权限")

// isRoot on Windows: the agent runs as the installing user, so there is no
// privilege drop to compensate for.
func isRoot() bool { return true }

// ensurePrivilege is a no-op on Windows.
func ensurePrivilege() error { return nil }

// privilegedCommand on Windows runs the command as-is.
func privilegedCommand(name string, args ...string) (*exec.Cmd, error) {
	return exec.Command(name, args...), nil
}

// workerDirective is Unix-only: nginx on Windows is not managed here.
func workerDirective() string { return "" }

// forcedWorkerDirective is Unix-only as well.
func forcedWorkerDirective() string { return "" }

// setSudoPassword has nothing to do on Windows: the agent already runs as the
// installing user.
func setSudoPassword(string) error { return nil }

// keepRoot and elevateOnStart exist so the shared control code compiles; Windows
// already runs with the installing user's rights.
func keepRoot() error { return nil }

func elevateOnStart() error { return nil }

var errReexecStarted = errors.New("re-exec started")
