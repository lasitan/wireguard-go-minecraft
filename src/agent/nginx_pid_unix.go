//go:build !windows

package agent

import "syscall"

// processAlive probes a pid without touching the process.
func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// terminateProcess asks a foreign nginx master to exit (SIGTERM lets it finish
// in-flight requests and remove its pid file).
func terminateProcess(pid int) error {
	return syscall.Kill(pid, syscall.SIGTERM)
}
