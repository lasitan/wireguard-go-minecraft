package agent

import (
	"context"
	"sync"

	"golang.zx2c4.com/wireguard/src/core"
	"golang.zx2c4.com/wireguard/src/core/config"
	"golang.zx2c4.com/wireguard/src/tunnel/portfwd"
	"golang.zx2c4.com/wireguard/src/wireguard/device"
)

type Applier = applier

func NewApplier(dev *device.Device, logger *device.Logger, iface string, fwdPtr **portfwd.PortForwardManager, fwdMu *sync.Mutex, masterURL, masterKey string) *Applier {
	return newApplier(dev, logger, iface, fwdPtr, fwdMu, masterURL, func() string { return masterKey })
}

func (a *Applier) ResolveRelay(d *core.DesiredConfig) *core.DesiredConfig {
	return a.resolveRelay(d)
}

func (a *Applier) WithLocalIface(d *core.DesiredConfig) *core.DesiredConfig {
	return a.withLocalIface(d)
}

func (a *Applier) Apply(d *core.DesiredConfig) error {
	return a.apply(d)
}

func (a *Applier) SetNewestRevForTest(rev int) {
	a.mu.Lock()
	a.newestRev = rev
	a.mu.Unlock()
}

func (a *Applier) ResetSession() {
	a.resetSession()
}

func (a *Applier) Revision() int {
	return a.revision()
}

type ControlClient = controlClient

func NewControlClientForTest(boot *config.AgentBootstrap) *ControlClient {
	return &controlClient{boot: boot}
}

func (c *ControlClient) Run(ctx context.Context) (connected bool, err error) {
	return c.run(ctx)
}

// HandshakeForTest authenticates without entering the session loop, so tests
// can assert the gRPC handshake against a live Master.
func (c *ControlClient) HandshakeForTest(ctx context.Context) (string, error) {
	l, ack, err := c.handshake(ctx)
	if err != nil {
		return "", err
	}
	l.close()
	return ack.NodeID, nil
}
