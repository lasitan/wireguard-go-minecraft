package agent

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A start can fail because something already owns :80/:443. On a card that ran
// its own nginx before being managed, that owner is almost always the leftover
// master — the distro unit autostarted again after a reboot, or an old master
// outlived its pid file. Free that one and start once more; never kill anything
// that is not nginx.

// portHolder is one process listening on a TCP port.
type portHolder struct {
	PID  int
	Name string
}

var bindFailedRe = regexp.MustCompile(`bind\(\) to \S*:(\d+) failed`)

// busyPorts lists the ports nginx named when it could not bind.
func busyPorts(out string) []int {
	var ports []int
	seen := map[int]bool{}
	for _, m := range bindFailedRe.FindAllStringSubmatch(out, -1) {
		p, err := strconv.Atoi(m[1])
		if err != nil || p <= 0 || seen[p] {
			continue
		}
		seen[p] = true
		ports = append(ports, p)
	}
	return ports
}

// reclaimBusyPorts stops the nginx that holds a port nginx just failed to bind.
// It reports whether at least one port was freed, and names a non-nginx holder
// instead of touching it.
func reclaimBusyPorts(reason string) (bool, string) {
	freed := false
	for _, port := range busyPorts(reason) {
		holders := listenPorts(port)
		if len(holders) == 0 {
			freed = true // it exited between the failed start and this check
			continue
		}
		other := ""
		unknown := false
		for _, h := range holders {
			if strings.Contains(strings.ToLower(h.Name), "nginx") {
				continue
			}
			if h.Name == "" {
				unknown = true
				break
			}
			other = h.Name
			break
		}
		if unknown {
			return freed, fmt.Sprintf("%d 端口被其他进程占用", port)
		}
		if other != "" {
			return freed, fmt.Sprintf("%d 端口被 %s 占用", port, other)
		}
		_ = stopForeignService()
		for _, h := range holders {
			// A worker is respawned by its master, so only the master is signalled.
			if isNginxMaster(h.PID) {
				_ = stopProcess(h.PID)
			}
		}
		for i := 0; i < 25; i++ {
			if len(listenPorts(port)) == 0 {
				freed = true
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	return freed, ""
}
