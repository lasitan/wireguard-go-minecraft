//go:build windows

package agent

// processAlive on Windows: nginx is not managed there in practice, and the pid
// file only exists when our instance was started, so presence is good enough.
func processAlive(pid int) bool {
	return pid > 1
}
