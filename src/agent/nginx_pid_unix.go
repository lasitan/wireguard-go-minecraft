//go:build !windows

package agent

import "syscall"

// processAlive probes a pid without touching the process.
func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}
