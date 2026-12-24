//go:build !windows

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strings"
)

// sudoersDropIn keeps the elevation across restarts. The password itself is
// never written anywhere; what is left behind is the right to run commands as
// root without a password. Without it the password only lives in this process,
// so an upgrade restart dropped the operator straight back to "需要 root 权限".
const sudoersDropIn = "/etc/sudoers.d/lasitan-cluster"

// errReexecStarted reports that a root copy of this agent took over, so the
// unprivileged process must exit instead of running beside it.
var errReexecStarted = errors.New("re-exec started")

// keepRoot makes the elevation complete rather than command-deep: nginx work
// writes /etc/lasitan, chowns temp dirs and binds :80 directly, not only through
// sudo, so the agent process itself has to be root. It installs the sudoers
// drop-in (so a later start can climb back without a password) and then hands
// over to a root process.
func keepRoot() error {
	if isRoot() {
		return nil
	}
	// Best effort: a host that refuses the drop-in still gets a root process, it
	// just has to be handed the password again after a restart.
	persistErr := persistSudoers()
	if unit, ok := systemdUnit(); ok {
		// Under a service manager the hand-over has to go through it: a root copy
		// started by ourselves would be torn down together with the unit.
		if err := restartUnit(unit); err != nil {
			if persistErr != nil {
				return fmt.Errorf("%v; %v", persistErr, err)
			}
			return err
		}
		return errReexecStarted
	}
	err := reexecAsRoot()
	if errors.Is(err, errReexecStarted) {
		return err
	}
	if persistErr != nil {
		return fmt.Errorf("%v; %w", persistErr, err)
	}
	return err
}

// systemdUnit names the unit this process runs under, so a restart can be asked
// for by name. Empty when the agent was started by hand.
func systemdUnit() (string, bool) {
	if os.Getenv("INVOCATION_ID") == "" {
		return "", false
	}
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(b), "\n") {
		path := strings.TrimSpace(line)
		if i := strings.LastIndex(path, ":"); i >= 0 {
			path = path[i+1:]
		}
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) == 0 {
			continue
		}
		last := parts[len(parts)-1]
		// Escaped unit names ("lasitan\x2dcluster@lc0.service") still contain the
		// product name, and systemctl accepts the escaped form verbatim.
		if strings.Contains(last, "lasitan") && strings.HasSuffix(last, ".service") {
			return last, true
		}
	}
	return "", false
}

// restartUnit restarts this very unit. The installed unit carries no User=, so
// the new process comes back as root; a user unit would come back as the same
// user and the caller falls back to re-exec.
func restartUnit(unit string) error {
	args := []string{"restart", unit}
	b, _ := os.ReadFile("/proc/self/cgroup")
	if strings.Contains(string(b), "user.slice") || strings.Contains(string(b), "user@") {
		args = append([]string{"--user"}, args...)
	}
	_, err := runPrivileged("systemctl", args...)
	return err
}

// persistSudoers writes and validates the drop-in. It is validated with visudo
// first: a malformed file in /etc/sudoers.d breaks sudo for the whole machine.
func persistSudoers() error {
	me, err := user.Current()
	if err != nil || me == nil {
		return errors.New("读取当前账号失败")
	}
	name := strings.TrimSpace(me.Username)
	if err := validSudoersName(name); err != nil {
		return err
	}
	body := "Defaults:" + name + " !requiretty\n" +
		"# lasitan-cluster: nginx management needs root, written once from the panel\n" +
		name + " ALL=(root) NOPASSWD: ALL\n"

	tmp, err := os.CreateTemp("", "lasitan-sudoers-*")
	if err != nil {
		return errors.New("临时文件创建失败")
	}
	path := tmp.Name()
	defer os.Remove(path)
	if _, err := tmp.WriteString(body); err != nil {
		tmp.Close()
		return errors.New("临时文件写入失败")
	}
	if err := tmp.Close(); err != nil {
		return errors.New("临时文件写入失败")
	}
	_ = os.Chmod(path, 0600)

	if _, err := runPrivileged("visudo", "-cf", path); err != nil {
		return errors.New("sudoers 校验未通过")
	}
	if _, err := runPrivileged("install", "-m", "0440", "-o", "root", "-g", "root", path, sudoersDropIn); err != nil {
		return errors.New("sudoers 写入未通过")
	}
	// The drop-in changes what `sudo -n true` answers.
	resetSudoProbe()
	if _, ok := passwordlessSudo(); !ok {
		return errors.New("sudoers 未生效")
	}
	return nil
}

// validSudoersName rejects account names that cannot appear in a sudoers user
// spec, so a malformed drop-in never reaches /etc/sudoers.d.
func validSudoersName(name string) error {
	if strings.TrimSpace(name) == "" || strings.ContainsAny(name, " \t\n:#,") {
		return errors.New("账号名不可用于 sudoers")
	}
	return nil
}

// runPrivileged runs one command as root and returns its combined output.
func runPrivileged(name string, args ...string) (string, error) {
	cmd, err := privilegedCommand(name, args...)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err = cmd.Run()
	return b.String(), err
}

// reexecAsRoot starts this same agent as root and reports errReexecStarted so the
// caller can exit. The new process dials Master itself and applies the pending
// config, which is why nothing else has to be retried here.
func reexecAsRoot() error {
	if os.Getenv("LASITAN_ELEVATED") == "1" {
		// Already the elevated copy and still not root: stop instead of looping.
		return errNoPrivilege
	}
	exe, err := os.Executable()
	if err != nil {
		return errors.New("找不到自身可执行文件")
	}
	var cmd *exec.Cmd
	if sudo, ok := passwordlessSudo(); ok {
		cmd = exec.Command(sudo, append([]string{"-n", exe}, os.Args[1:]...)...)
	} else if pw := sudoPassword(); pw != "" {
		cmd = exec.Command(sudoPath(), append([]string{"-S", "-p", "", exe}, os.Args[1:]...)...)
		cmd.Stdin = strings.NewReader(pw + "\n")
	} else {
		return errNoPrivilege
	}
	cmd.Env = append(os.Environ(), "LASITAN_ELEVATED=1")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		return errors.New("无法以 root 重启")
	}
	fmt.Fprintf(os.Stderr, "lasitan-cluster: restarted as root (pid %d)\n", cmd.Process.Pid)
	return errReexecStarted
}

// elevateOnStart climbs back to root on a later start, when the drop-in written
// by an earlier elevation is already in place. It returns errReexecStarted when
// a root copy took over and this process should exit.
//
// Under a service manager it stays put: a root copy started from inside the unit
// would be torn down with the unit, and a unit that runs as a user has to be
// changed to run as root by the operator instead.
func elevateOnStart() error {
	if isRoot() {
		return nil
	}
	if _, ok := passwordlessSudo(); !ok {
		return nil
	}
	if _, ok := systemdUnit(); ok {
		fmt.Fprintf(os.Stderr, "lasitan-cluster: agent runs without root; nginx needs the service to run as root\n")
		return nil
	}
	return reexecAsRoot()
}
