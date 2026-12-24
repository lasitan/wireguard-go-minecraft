//go:build !windows

package agent

import (
	"bytes"
	"errors"
	"fmt"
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

// setSudoPassword validates a password typed in the panel and keeps it in
// memory, so the agent can elevate itself from then on without asking the
// operator again. Nothing is written to disk or logged.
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
	// Prove the password with a real command instead of `sudo -v`: -v only writes
	// the timestamp cache, and on hosts using a per-tty cache it answers success
	// while every command run through sudo still fails.
	cmd := exec.Command(path, "-S", "-p", "", "true")
	cmd.Stdin = strings.NewReader(pw + "\n")
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	if err := cmd.Run(); err != nil {
		return sudoFailure(err, b.String())
	}
	sudoPassMu.Lock()
	sudoPass = pw
	sudoPassMu.Unlock()
	// The earlier probes may have cached "no passwordless sudo" forever.
	resetSudoProbe()
	return nil
}

// resetSudoProbe forgets the cached passwordless-sudo answer. Called after the
// password was accepted or a sudoers drop-in was written, because both change
// what `sudo -n true` answers.
func resetSudoProbe() {
	sudoOnce = sync.Once{}
	sudoBin = ""
}

// sudoFailure turns sudo's own answer into one short cause the panel can show.
// Without this every rejection surfaced as "密码错误", including an account that
// simply is not allowed to use sudo.
func sudoFailure(err error, out string) error {
	low := strings.ToLower(out)
	switch {
	case strings.Contains(low, "incorrect password"),
		strings.Contains(low, "no password was provided"),
		strings.Contains(low, "sorry, try again"):
		return errors.New("密码错误")
	case strings.Contains(low, "not in the sudoers"),
		strings.Contains(low, "not allowed to run sudo"),
		strings.Contains(low, "may not run sudo"):
		return errors.New("账号没有 sudo 权限")
	case strings.Contains(low, "no tty"),
		strings.Contains(low, "askpass"):
		return errors.New("sudo 需要终端")
	case strings.Contains(low, "not found"):
		return errors.New("未找到 sudo")
	}
	if line := firstLine(out); line != "" {
		return errors.New(line)
	}
	return fmt.Errorf("sudo 失败: %v", err)
}

// firstLine is the first non-empty line of a command's output, with sudo's own
// prefix removed and the length capped so it fits in a status line.
func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		line = strings.TrimPrefix(line, "sudo: ")
		if r := []rune(line); len(r) > 80 {
			line = string(r[:80])
		}
		return line
	}
	return ""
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
	// A password handed over from the panel elevates us just as well as a
	// pre-configured sudoers entry, and nginx is then started through it.
	if sudoPassword() != "" {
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
	if workerChownAllowed() {
		return ""
	}
	return currentUserDirective()
}

// forcedWorkerDirective is the last resort used when `nginx -t` still answers
// chown(...) not permitted after our probe said the chown would work (a build
// whose worker user is neither nobody nor anything we can look up). It is only
// valid while nginx starts as root.
func forcedWorkerDirective() string {
	if !nginxRunsAsRoot() {
		return ""
	}
	return currentUserDirective()
}

// currentUserDirective names the account we run as, so nginx's own chown of its
// temp dirs becomes a no-op to the same uid.
func currentUserDirective() string {
	name := "root"
	if me, err := user.Current(); err == nil && me != nil && me.Username != "" {
		name = me.Username
	}
	return "user " + name + ";\n"
}

// workerChownAllowed reports whether this host lets nginx hand its temp dirs to
// the distro worker user. The probe directory is created first: on a fresh
// install it does not exist yet, and an absent path used to make this function
// answer "allowed" by default, which is how
// chown("/etc/lasitan/nginx/tmp/client_body", 65534) kept failing.
func workerChownAllowed() bool {
	probe := probeTempDir()
	if probe == "" {
		return false
	}
	uid, gid := workerIDs()
	if err := os.Chown(probe, uid, gid); err != nil {
		return false
	}
	// chown works here: hand the directory back and let nginx do it itself.
	_ = os.Chown(probe, os.Getuid(), os.Getgid())
	return true
}

// probeTempDir prefers the tree currently being staged, because it exists at
// this point and lives on the same filesystem as the tree nginx will run from.
// It only creates the live path when there is no staged tree yet.
func probeTempDir() string {
	staged := filepath.Join(core.NginxDir+".new", "tmp", "client_body")
	if fi, err := os.Stat(staged); err == nil && fi.IsDir() {
		return staged
	}
	live := filepath.Join(core.NginxTmpDir, "client_body")
	if err := os.MkdirAll(live, 0750); err != nil {
		return ""
	}
	return live
}

// workerIDs resolves the user nginx will drop to. Builds that ship without a
// `nobody` passwd entry still use uid 65534, which is what the failing chown
// line names, so fall back to it instead of giving up on the probe.
func workerIDs() (int, int) {
	if u, err := user.Lookup("nobody"); err == nil {
		uid, uidErr := strconv.Atoi(u.Uid)
		gid, gidErr := strconv.Atoi(u.Gid)
		if uidErr == nil && gidErr == nil {
			return uid, gid
		}
	}
	return 65534, 65534
}
