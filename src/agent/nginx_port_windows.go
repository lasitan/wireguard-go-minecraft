//go:build windows

package agent

// Nginx management on Windows only exists for the status panel; there is no
// managed instance to start, so nothing ever needs its ports back.

func listenPorts(int) []portHolder { return nil }

func isNginxMaster(int) bool { return false }

func stopForeignService() error { return nil }

func stopProcess(int) error { return nil }
