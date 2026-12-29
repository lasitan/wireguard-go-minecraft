//go:build !windows

package agent

import (
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ssUsersRe pulls "nginx",pid=1234 out of an `ss -p` users field.
var ssUsersRe = regexp.MustCompile(`\("([^"]*)",pid=(\d+)`)

// listenPorts reports who listens on port. `ss` is part of iproute2 on every
// mainstream distro; lsof is the fallback where it is missing.
func listenPorts(port int) []portHolder {
	if path, err := exec.LookPath("ss"); err == nil {
		if out, err := runCapture(5*time.Second, path, "-H", "-ltnp"); err == nil {
			return parseSSListeners(out, port)
		}
	}
	if path, err := exec.LookPath("lsof"); err == nil {
		arg := "-iTCP:" + strconv.Itoa(port)
		if out, err := runCapture(10*time.Second, path, "-nP", arg, "-sTCP:LISTEN"); err == nil {
			return parseLsofListeners(out)
		}
	}
	return nil
}

// parseSSListeners keeps the LISTEN rows whose local port matches. A row without
// a users field still counts: something unknown holds the port.
func parseSSListeners(out string, port int) []portHolder {
	want := ":" + strconv.Itoa(port)
	var holders []portHolder
	seen := map[int]bool{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || !strings.HasSuffix(fields[3], want) {
			continue
		}
		// "::80" and "0.0.0.0:80" both match; ":8080" does not, because of the
		// HasSuffix on the exact port text.
		matches := ssUsersRe.FindAllStringSubmatch(line, -1)
		if len(matches) == 0 {
			if !seen[0] {
				seen[0] = true
				holders = append(holders, portHolder{})
			}
			continue
		}
		for _, m := range matches {
			pid, err := strconv.Atoi(m[2])
			if err != nil || seen[pid] {
				continue
			}
			seen[pid] = true
			holders = append(holders, portHolder{PID: pid, Name: m[1]})
		}
	}
	return holders
}

// parseLsofListeners reads the COMMAND/PID columns of `lsof -iTCP -sTCP:LISTEN`.
func parseLsofListeners(out string) []portHolder {
	var holders []portHolder
	seen := map[int]bool{}
	for i, line := range strings.Split(out, "\n") {
		if i == 0 || strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err := strconv.Atoi(fields[1])
		if err != nil || seen[pid] {
			continue
		}
		seen[pid] = true
		holders = append(holders, portHolder{PID: pid, Name: fields[0]})
	}
	return holders
}

// isNginxMaster reports whether pid is the nginx master. Workers inherit the
// listening socket too, but killing one only makes the master respawn it; an
// unreadable command line is treated as a master so the leftover still goes.
func isNginxMaster(pid int) bool {
	if pid <= 1 {
		return false
	}
	out, err := runCapture(3*time.Second, "ps", "-o", "args=", "-p", strconv.Itoa(pid))
	if err != nil {
		return true
	}
	return !strings.Contains(out, "worker process")
}

// stopForeignService asks the platform's own manager to stop its nginx unit.
// Best effort: the pid path below handles installs that have no unit.
func stopForeignService() error {
	for _, c := range [][]string{
		{"systemctl", "stop", "nginx"},
		{"service", "nginx", "stop"},
	} {
		path, err := exec.LookPath(c[0])
		if err != nil {
			continue
		}
		if _, err := runCapture(25*time.Second, path, c[1:]...); err == nil {
			return nil
		}
	}
	return nil
}

// stopProcess terminates a stray process: SIGTERM first so nginx removes its pid
// file, SIGKILL when it ignores that.
func stopProcess(pid int) error {
	if pid <= 1 {
		return nil
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	for i := 0; i < 25; i++ {
		if !processAlive(pid) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	for i := 0; i < 10; i++ {
		if !processAlive(pid) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}
