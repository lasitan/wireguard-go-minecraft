//go:build !windows

package agent

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.zx2c4.com/wireguard/src/core"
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
	if sudoPassword() != "" {
		return nil
	}
	if _, ok := passwordlessSudo(); ok {
		return nil
	}
	return errNoPrivilege
}

var (
	sudoPassMu sync.Mutex
	sudoPass   string
)

func sudoPassword() string {
	sudoPassMu.Lock()
	defer sudoPassMu.Unlock()
	return sudoPass
}

// setSudoPassword validates a password typed in the panel with `sudo -v` and
// keeps it in memory, so the agent can elevate itself from then on without
// asking the operator again. Nothing is written to disk or logged.
func setSudoPassword(pw string) error {
	pw = strings.TrimRight(pw, "\r\n")
	if pw == "" {
		return errors.New("密码为空")
	}
	if isRoot() {
		return nil // already privileged; nothing to remember
	}
	path, err := exec.LookPath("sudo")
	if err != nil {
		return errors.New("未找到 sudo")
	}
	cmd := exec.Command(path, "-S", "-p", "", "-v")
	cmd.Stdin = strings.NewReader(pw + "\n")
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	if err := cmd.Run(); err != nil {
		return errors.New("密码错误")
	}
	sudoPassMu.Lock()
	sudoPass = pw
	sudoPassMu.Unlock()
	return nil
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
	if pw := sudoPassword(); pw != "" {
		// -S reads the password from stdin; -p "" keeps it out of any prompt.
		cmd := exec.Command(sudoPath(), append([]string{"-S", "-p", "", path}, args...)...)
		cmd.Stdin = strings.NewReader(pw + "\n")
		return cmd, nil
	}
	sudo, ok := passwordlessSudo()
	if !ok {
		return nil, errNoPrivilege
	}
	return exec.Command(sudo, append([]string{"-n", path}, args...)...), nil
}

// sudoPath is the sudo binary used together with a cached password.
func sudoPath() string {
	if sudoBin != "" {
		return sudoBin
	}
	if p, err := exec.LookPath("sudo"); err == nil {
		return p
	}
	return "sudo"
}

// nginxRunsAsRoot reports whether the nginx we start will have root rights, so
// the `user` directive (root-only) can be written without making `nginx -t`
// refuse the config.
func nginxRunsAsRoot() bool {
	if isRoot() {
		return true
	}
	_, ok := passwordlessSudo()
	return ok
}

// workerDirective returns a `user` line to inject into the generated main config
// when the host refuses to chown nginx temp dirs to the distro worker user.
//
// nginx runs as root and chowns client_body_temp_path etc. to its worker user
// (nobody on some builds). Containers and some mounts answer EPERM even for
// root, and nginx then rejects the whole config with
// chown("/etc/lasitan/nginx/tmp/client_body", 65534) failed (1: Operation not
// permitted). Making the workers the same user as the master turns that chown
// into a no-op, which the kernel always allows.
func workerDirective() string {
	if !nginxRunsAsRoot() {
		return ""
	}
	probe := filepath.Join(core.NginxTmpDir, "client_body")
	if _, err := os.Stat(probe); err != nil {
		return ""
	}
	u, err := user.Lookup("nobody")
	if err != nil {
		return ""
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return ""
	}
	if err := os.Chown(probe, uid, gid); err != nil {
		me, merr := user.Current()
		name := "root"
		if merr == nil && me != nil && me.Username != "" {
			name = me.Username
		}
		return "user " + name + ";\n"
	}
	// chown works here: hand the directory back and let nginx do it itself.
	_ = os.Chown(probe, 0, 0)
	return ""
}
