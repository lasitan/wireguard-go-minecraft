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
	return newApplier(dev, logger, iface, fwdPtr, fwdMu, masterURL, masterKey)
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

func WsURL(masterURL string) string {
	return wsURL(masterURL)
}

type WsClient = wsClient

func NewWsClientForTest(boot *config.AgentBootstrap) *WsClient {
	return &wsClient{boot: boot}
}

func (c *WsClient) Run(ctx context.Context) (connected bool, err error) {
	return c.run(ctx)
}

// HandshakeForTest authenticates over one named transport ("grpc" or "ws")
// without entering the session loop, so tests can assert both work against a
// live Master and that gRPC is tried first.
func (c *WsClient) HandshakeForTest(ctx context.Context, transport string) (string, error) {
	dial := c.dialGRPC
	if transport == "ws" {
		dial = c.dialWS
	}
	l, ack, err := c.handshake(ctx, dial)
	if err != nil {
		return "", err
	}
	l.close()
	return ack.NodeID, nil
}
