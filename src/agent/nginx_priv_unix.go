//go:build !windows

package agent

import (
	"errors"
	"os"
	"os/exec"
	"sync"
)

// errNoPrivilege is reported instead of a raw exit status when nginx work needs
// root and the agent cannot get it. `apt-get` then answers a permission denied
// on /var/cache/apt and `nginx -t` answers chown(...) not permitted, both of
// which read as unrelated breakage while the cause is one thing.
var errNoPrivilege = errors.New("需要 root 权限")

var (
	sudoOnce sync.Once
	sudoBin  string
)

// passwordlessSudo returns the sudo binary when `sudo -n true` works, so an
// unprivileged agent can still install packages and bind low ports.
func passwordlessSudo() (string, bool) {
	sudoOnce.Do(func() {
		path, err := exec.LookPath("sudo")
		if err != nil {
			return
		}
		if exec.Command(path, "-n", "true").Run() == nil {
			sudoBin = path
		}
	})
	return sudoBin, sudoBin != ""
}

// isRoot reports whether we already run as root.
func isRoot() bool { return os.Geteuid() == 0 }

// ensurePrivilege fails early with one clear cause instead of letting apt and
// nginx surface permission noise later.
func ensurePrivilege() error {
	if isRoot() {
		return nil
	}
	if _, ok := passwordlessSudo(); ok {
		return nil
	}
	return errNoPrivilege
}

// privilegedCommand builds a command that runs with root rights: directly when
// the agent is root, through `sudo -n` otherwise, and errNoPrivilege when
// neither is possible.
func privilegedCommand(name string, args ...string) (*exec.Cmd, error) {
	if isRoot() {
		return exec.Command(name, args...), nil
	}
	// Resolve the path here: sudo's secure_path may not contain the sbin
	// directory nginx lives in.
	path, err := exec.LookPath(name)
	if err != nil {
		path = name
	}
	sudo, ok := passwordlessSudo()
	if !ok {
		return nil, errNoPrivilege
	}
	return exec.Command(sudo, append([]string{"-n", path}, args...)...), nil
}
