package agent

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/src/core"
	tunconf "golang.zx2c4.com/wireguard/src/tunnel/config"
	"golang.zx2c4.com/wireguard/src/tunnel/portfwd"
	"golang.zx2c4.com/wireguard/src/wireguard/conn"
	"golang.zx2c4.com/wireguard/src/wireguard/device"
)

// applier applies DesiredConfig revisions; shared by the WS and HTTP paths.
type applier struct {
	dev    *device.Device
	logger *device.Logger
	iface  string
	fwdPtr **portfwd.PortForwardManager
	fwdMu  *sync.Mutex

	mu         sync.Mutex
	appliedRev int
	applied    *core.DesiredConfig // last applied revision; basis for hot diffs
	// newestRev is the highest revision offered since the last resetSession;
	// anything older is stale and must never roll the node back.
	newestRev int
	udpMode   bool // currently applied bind mode (false = TCP camouflage)
	// quiesced is set while an upgrade is in flight: every tunnel is torn down,
	// the listen port is released, and config pushes are parked until the new
	// binary takes over.
	quiesced   bool
	pollEvery  time.Duration
	masterHost string // where "@master:PORT" relay endpoints point

	nginx *nginxManager // managed reverse proxy on mother cards
}

func newApplier(dev *device.Device, logger *device.Logger, iface string, fwdPtr **portfwd.PortForwardManager, fwdMu *sync.Mutex, masterURL string, masterKey func() string) *applier {
	host := ""
	if u, err := url.Parse(masterURL); err == nil {
		host = u.Hostname()
	}
	return &applier{dev: dev, logger: logger, iface: iface, fwdPtr: fwdPtr, fwdMu: fwdMu, appliedRev: -1, newestRev: -1, pollEvery: 10 * time.Second, masterHost: host, nginx: newNginxManager(masterURL, masterKey)}
}

// resetSession forgets the stale-revision floor. Called per Master session so a
// Master whose revision counter restarted (fresh database) is still followed.
func (a *applier) resetSession() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.newestRev = -1
}

// resolveRelay fills leftover @master:PORT endpoints from the bootstrap URL.
// Master normally compiles its origin IP, so this is only a fallback.
func (a *applier) resolveRelay(d *core.DesiredConfig) *core.DesiredConfig {
	var out *core.DesiredConfig
	for i, p := range d.Peers {
		port, ok := strings.CutPrefix(p.Endpoint, core.RelayEndpointHost+":")
		if !ok {
			continue
		}
		if out == nil {
			cp := *d
			cp.Peers = append([]core.DesiredPeer(nil), d.Peers...)
			out = &cp
		}
		if a.masterHost == "" {
			out.Peers[i].Endpoint = ""
			continue
		}
		out.Peers[i].Endpoint = net.JoinHostPort(a.masterHost, port)
	}
	if out == nil {
		return d
	}
	return out
}

// withLocalIface pins the config to the TUN device this agent actually opened
// (e.g. lc0). Master's DefaultIface is only an install-time hint; following it
// would aim MTU, address and route setup at an interface that does not exist.
func (a *applier) withLocalIface(d *core.DesiredConfig) *core.DesiredConfig {
	if a.iface == "" || d.InterfaceName == a.iface {
		return d
	}
	cp := *d
	cp.InterfaceName = a.iface
	return &cp
}

func (a *applier) revision() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.appliedRev
}

func (a *applier) pollInterval() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pollEvery
}

// apply is a no-op for an already applied revision and for one older than a
// revision already offered in this session.
func (a *applier) apply(desired *core.DesiredConfig) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if desired.Revision < a.newestRev {
		fmt.Fprintf(os.Stderr, "lasitan-cluster: ignoring stale mesh revision %d (have %d)\n", desired.Revision, a.newestRev)
		return nil
	}
	a.newestRev = desired.Revision
	if a.quiesced {
		// An upgrade owns the node right now; applying would rebind the port and
		// put traffic back on it. The restarted agent applies this revision.
		fmt.Fprintf(os.Stderr, "lasitan-cluster: upgrade in progress, parking mesh revision %d\n", desired.Revision)
		return nil
	}
	if desired.Revision == a.appliedRev {
		return nil
	}
	desired = a.resolveRelay(desired)
	if desired.UdpMode != a.udpMode {
		var b conn.Bind
		if desired.UdpMode {
			b = conn.NewUDPBind()
			fmt.Fprintf(os.Stderr, "lasitan-cluster: switching transport to native WireGuard UDP\n")
		} else {
			b = conn.NewTCPBind()
			fmt.Fprintf(os.Stderr, "lasitan-cluster: switching transport to TCP camouflage\n")
		}
		if err := a.dev.BindReplace(b); err != nil {
			return fmt.Errorf("switch bind udp=%v: %w", desired.UdpMode, err)
		}
		a.udpMode = desired.UdpMode
	}
	if desired.UdpMode {
		conn.SetTransportConfigJSON(nil)
	} else if len(desired.Transport) > 0 {
		conn.SetTransportConfigJSON(desired.Transport)
	}
	desired = a.withLocalIface(desired)
	applyIface := desired.InterfaceName
	if desired.PollInterval != "" {
		if d, err := time.ParseDuration(desired.PollInterval); err == nil && d >= time.Second {
			a.pollEvery = d
		}
	}

	result, err := tunconf.ApplyDesiredConfig(a.dev, a.logger, applyIface, desired, a.applied)
	if err != nil {
		a.logger.Errorf("apply desired: %v", err)
		return fmt.Errorf("apply desired rev=%d: %w", desired.Revision, err)
	}
	a.applied = desired
	a.appliedRev = desired.Revision

	a.fwdMu.Lock()
	if *a.fwdPtr == nil {
		*a.fwdPtr = portfwd.NewPortForwardManager(a.logger)
	}
	fwd := *a.fwdPtr
	a.fwdMu.Unlock()
	if err := fwd.Reconcile(result.Peers); err != nil {
		a.logger.Errorf("port forward: %v", err)
		fmt.Fprintf(os.Stderr, "lasitan-cluster: warning: port forward: %v\n", err)
	}

	// Nginx is best-effort: a bad site must not fail the tunnel revision.
	if desired.Nginx != nil {
		if err := a.nginx.reconcile(desired.Nginx); err != nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: nginx: %v\n", err)
		}
	}

	fmt.Fprintf(os.Stderr, "lasitan-cluster: applied mesh revision %d (node %s, %s, %d peers, %d forwards)\n",
		a.appliedRev, desired.NodeID, desired.Role, len(desired.Peers), len(desired.Forwards))
	return nil
}

// retryNginx re-runs the last nginx reconciliation. Called right after the
// operator supplied a password, so the install that failed on privileges does
// not need a second click.
func (a *applier) retryNginx() {
	a.mu.Lock()
	d := a.applied
	a.mu.Unlock()
	if d == nil || d.Nginx == nil {
		return
	}
	if err := a.nginx.reconcile(d.Nginx); err != nil {
		fmt.Fprintf(os.Stderr, "lasitan-cluster: nginx after elevation: %v\n", err)
	}
}

// quiesceGrace is how long the node stays disconnected for an upgrade before it
// brings the mesh back by itself, so a failed upgrade never leaves it dark.
const quiesceGrace = 3 * time.Minute

// quiesce disconnects everything this node carries and releases the listen
// port, so the updater can swap the binary and the new process can bind again
// even while traffic was in flight. The mesh returns on its own: either the
// restarted agent applies the Master's revision, or resume fires the grace
// timer when the upgrade did not happen.
func (a *applier) quiesce(reason string) {
	a.mu.Lock()
	if a.quiesced {
		a.mu.Unlock()
		return
	}
	a.quiesced = true
	dev := a.dev
	a.mu.Unlock()

	if dev != nil {
		if err := dev.Down(); err != nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: disconnect tunnels: %v\n", err)
		}
	}
	if a.fwdPtr != nil {
		a.fwdMu.Lock()
		fwd := *a.fwdPtr
		a.fwdMu.Unlock()
		if fwd != nil {
			if err := fwd.Reconcile(nil); err != nil {
				fmt.Fprintf(os.Stderr, "lasitan-cluster: stop port forwards: %v\n", err)
			}
		}
	}
	fmt.Fprintf(os.Stderr, "lasitan-cluster: %s — 已断开全部隧道\n", reason)
	time.AfterFunc(quiesceGrace, func() { a.resume("升级未在预期时间内完成") })
}

// resume undoes quiesce and re-applies the last revision.
func (a *applier) resume(reason string) {
	a.mu.Lock()
	if !a.quiesced {
		a.mu.Unlock()
		return
	}
	a.quiesced = false
	dev := a.dev
	applied := a.applied
	a.appliedRev = -1 // force a full re-apply instead of a hot diff
	a.mu.Unlock()

	if dev != nil {
		if err := dev.Up(); err != nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: restore device: %v\n", err)
		}
	}
	if applied != nil {
		if err := a.apply(applied); err != nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: restore mesh: %v\n", err)
			return
		}
	}
	fmt.Fprintf(os.Stderr, "lasitan-cluster: %s — 已恢复隧道\n", reason)
}
