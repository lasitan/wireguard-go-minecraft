//go:build windows

package agent

import (
	"fmt"
	"os"
)

// processAlive on Windows: nginx is not managed there in practice, and the pid
// file only exists when our instance was started, so presence is good enough.
func processAlive(pid int) bool {
	return pid > 1
}

// terminateProcess is best-effort: Windows nginx runs as a console process, so
// os.FindProcess+Kill is the only handle we have.
func terminateProcess(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if err := p.Kill(); err != nil {
		return fmt.Errorf("kill %d: %w", pid, err)
	}
	return nil
}
