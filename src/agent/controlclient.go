package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.zx2c4.com/wireguard/src/core"
	"golang.zx2c4.com/wireguard/src/core/config"
	"golang.zx2c4.com/wireguard/src/core/wire"
	"golang.zx2c4.com/wireguard/src/tunnel/ipcounter"
	"golang.zx2c4.com/wireguard/src/tunnel/portfwd"
	"golang.zx2c4.com/wireguard/src/update"
	"golang.zx2c4.com/wireguard/src/wireguard/device"
)

const (
	wsDialTimeout      = 10 * time.Second
	wsWriteTimeout     = 10 * time.Second
	wsReadTimeout      = 45 * time.Second
	wsDefaultStatsTick = 2 * time.Second
	publicIPRefresh    = 30 * time.Minute
	applyRetryMin      = 2 * time.Second
	applyRetryMax      = 30 * time.Second
)

// wsClient owns the Master control channel. It is transport-agnostic: run
// prefers gRPC and falls back to the binary WebSocket, and everything below
// the link works the same on both.
type wsClient struct {
	boot    *config.AgentBootstrap
	dev     *device.Device
	counter *ipcounter.IPCounter
	ap      *applier

	seq atomic.Uint32
	// retrying is the revision retryApply is working on (-1 = none).
	retrying atomic.Int64
	// One writer at a time: statsLoop and the read loop (pong / config ack)
	// would otherwise interleave frames on the same stream.
	writeMu sync.Mutex

	ipMu  sync.Mutex
	ipAt  time.Time
	pubV4 netip.Addr
	pubV6 netip.Addr
}

func wsURL(masterURL string) string {
	u := stringsTrimSlash(masterURL)
	switch {
	case strings.HasPrefix(u, "https://"):
		u = "wss://" + strings.TrimPrefix(u, "https://")
	case strings.HasPrefix(u, "http://"):
		u = "ws://" + strings.TrimPrefix(u, "http://")
	}
	return u + "/api/agent/ws"
}

func (c *wsClient) publicIPs() (netip.Addr, netip.Addr) {
	c.ipMu.Lock()
	defer c.ipMu.Unlock()
	if c.ipAt.IsZero() || time.Since(c.ipAt) > publicIPRefresh {
		c.pubV4, c.pubV6 = detectPublicIPs(c.boot.MasterURL)
		c.ipAt = time.Now()
	}
	return c.pubV4, c.pubV6
}

func (c *wsClient) write(ctx context.Context, l agentLink, t wire.MsgType, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
	defer cancel()
	return l.write(wctx, wire.EncodeFrame(t, c.seq.Add(1), payload))
}

// run holds one control session. gRPC is the default transport; the WebSocket
// is tried when it fails (pre-2.19 Master, or a proxy without HTTP/2 support).
// connected reports whether a handshake succeeded, which callers use to choose
// reconnect vs. HTTP fallback.
func (c *wsClient) run(ctx context.Context) (connected bool, err error) {
	transports := []struct {
		name string
		dial dialFunc
	}{
		{"grpc", c.dialGRPC},
		{"ws", c.dialWS},
	}
	for _, t := range transports {
		connected, err = c.session(ctx, t.name, t.dial)
		if connected || ctx.Err() != nil {
			return connected, err
		}
	}
	return false, err
}

// dialFunc opens one transport. Both implementations share the handshake and
// the frame loop below.
type dialFunc func(context.Context) (agentLink, error)

// session runs the handshake and then the frame loop on one link.
func (c *wsClient) session(ctx context.Context, transport string, dial dialFunc) (connected bool, err error) {
	l, ack, err := c.handshake(ctx, dial)
	if err != nil {
		return false, err
	}
	defer l.close()
	fmt.Fprintf(os.Stderr, "lasitan-cluster: master link up (%s, node %s)\n", transport, ack.NodeID)
	c.ap.resetSession()

	sctx, scancel := context.WithCancel(ctx)
	defer scancel()
	go c.statsLoop(sctx, l, statsTick(ack))
	// Tell Master what this machine has before any config arrives, so the nginx
	// panel can list already-installed mothers.
	c.writeNginxStatus(sctx, l, probeNginxStatus())

	for {
		rctx, rcancel := context.WithTimeout(sctx, wsReadTimeout)
		f, err := readWire(rctx, l)
		rcancel()
		if err != nil {
			return true, err
		}
		switch f.Type {
		case wire.TypePing:
			if err := c.write(sctx, l, wire.TypePong, f.Payload); err != nil {
				return true, err
			}
		case wire.TypeConfigPush:
			var desired core.DesiredConfig
			ack := wire.ConfigAck{OK: true}
			if err := json.Unmarshal(f.Payload, &desired); err != nil {
				ack.OK, ack.Error = false, err.Error()
			} else {
				ack.Revision = uint32(desired.Revision)
				if err := c.ap.apply(&desired); err != nil {
					ack.OK, ack.Error = false, err.Error()
					fmt.Fprintf(os.Stderr, "lasitan-cluster: %v\n", err)
					go c.retryApply(sctx, l, &desired)
				}
			}
			if err := c.write(sctx, l, wire.TypeConfigAck, ack.Marshal()); err != nil {
				return true, err
			}
			if ack.OK && desired.Nginx != nil {
				c.writeNginxStatus(sctx, l, c.ap.nginx.snapshot())
			}
		case wire.TypeUpdate:
			var cmd wire.UpdateCmd
			_ = cmd.Unmarshal(f.Payload)
			ack := wire.UpdateAck{OK: true}
			note, err := update.SpawnDetached(update.SpawnOptions{Force: cmd.Force, Proxy: cmd.Proxy, Release: cmd.Release, PkgURL: cmd.PkgURL})
			if err != nil {
				ack.OK, ack.Message = false, err.Error()
			} else {
				ack.Message = note
			}
			fmt.Fprintf(os.Stderr, "lasitan-cluster: master requested update: ok=%v %s\n", ack.OK, ack.Message)
			if err := c.write(sctx, l, wire.TypeUpdateAck, ack.Marshal()); err != nil {
				return true, err
			}
			if ack.OK {
				// The updater restarts the service; drop every tunnel and the
				// listen port first so traffic in flight cannot fail the swap.
				c.ap.quiesce("master requested update")
			}
		case wire.TypeError:
			var em wire.ErrorMsg
			_ = em.Unmarshal(f.Payload)
			return true, fmt.Errorf("master error: %d %s", em.Code, em.Message)
		case wire.TypeSudo:
			var cmd wire.SudoCmd
			_ = cmd.Unmarshal(f.Payload)
			ack := wire.SudoAck{OK: true, Message: "已提权"}
			if err := setSudoPassword(cmd.Password); err != nil {
				ack.OK, ack.Message = false, err.Error()
			}
			fmt.Fprintf(os.Stderr, "lasitan-cluster: elevation requested: ok=%v %s\n", ack.OK, ack.Message)
			if err := c.write(sctx, l, wire.TypeSudoAck, ack.Marshal()); err != nil {
				return true, err
			}
			if ack.OK {
				// Keep the privilege instead of borrowing it per command: the
				// agent is replaced by a root copy of itself, which reconnects and
				// applies the pending config. Only when that is impossible does the
				// old command-level elevation retry the work in place.
				kept := keepRoot()
				switch {
				case errors.Is(kept, errReexecStarted):
					fmt.Fprintf(os.Stderr, "lasitan-cluster: elevation done, exiting for the root copy\n")
					os.Exit(0)
				default:
					if kept != nil {
						fmt.Fprintf(os.Stderr, "lasitan-cluster: elevation kept for this process only: %v\n", kept)
					}
					go func() {
						c.ap.retryNginx()
						c.writeNginxStatus(sctx, l, c.ap.nginx.snapshot())
					}()
				}
			}
		}
	}
}

// handshake dials one transport and exchanges Hello / HelloAck. A returned
// link is already authenticated and owned by the caller, who must close it.
func (c *wsClient) handshake(ctx context.Context, dial dialFunc) (agentLink, wire.HelloAck, error) {
	var ack wire.HelloAck
	v4, v6 := c.publicIPs()
	l, err := dial(ctx)
	if err != nil {
		return nil, ack, err
	}
	hello := wire.Hello{Token: c.boot.Key, Version: update.Current(), PublicV4: v4, PublicV6: v6}
	if err := c.write(ctx, l, wire.TypeHello, hello.Marshal()); err != nil {
		l.close()
		return nil, ack, err
	}
	hctx, hcancel := context.WithTimeout(ctx, wsDialTimeout)
	f, err := readWire(hctx, l)
	hcancel()
	if err != nil {
		l.close()
		return nil, ack, err
	}
	switch f.Type {
	case wire.TypeHelloAck:
	case wire.TypeError:
		var em wire.ErrorMsg
		_ = em.Unmarshal(f.Payload)
		l.close()
		return nil, ack, fmt.Errorf("master rejected: %d %s", em.Code, em.Message)
	default:
		l.close()
		return nil, ack, fmt.Errorf("unexpected frame %d during handshake", f.Type)
	}
	if err := ack.Unmarshal(f.Payload); err != nil {
		l.close()
		return nil, ack, err
	}
	return l, ack, nil
}

// statsTick is how often Master wants stats frames on this session.
func statsTick(a wire.HelloAck) time.Duration {
	if a.StatsIntervalMs >= 500 {
		return time.Duration(a.StatsIntervalMs) * time.Millisecond
	}
	return wsDefaultStatsTick
}

// retryApply keeps re-applying a pushed revision that failed (e.g. the OS
// refused the new interface address) until it sticks, a newer revision
// supersedes it, or the session ends. Master only pushes on change, so
// without this the node would sit on its old address indefinitely.
func (c *wsClient) retryApply(ctx context.Context, l agentLink, d *core.DesiredConfig) {
	rev := int64(d.Revision)
	if c.retrying.Swap(rev) == rev {
		return
	}
	defer c.retrying.CompareAndSwap(rev, -1)
	delay := applyRetryMin
	for {
		if !sleepCtx(ctx, delay) {
			return
		}
		if c.retrying.Load() != rev {
			return
		}
		err := c.ap.apply(d)
		if err == nil {
			if c.ap.revision() == d.Revision {
				ack := wire.ConfigAck{OK: true, Revision: uint32(d.Revision)}
				_ = c.write(ctx, l, wire.TypeConfigAck, ack.Marshal())
			}
			return
		}
		fmt.Fprintf(os.Stderr, "lasitan-cluster: retry: %v\n", err)
		if delay *= 2; delay > applyRetryMax {
			delay = applyRetryMax
		}
	}
}

func readWire(ctx context.Context, l agentLink) (wire.Frame, error) {
	b, err := l.read(ctx)
	if err != nil {
		return wire.Frame{}, err
	}
	return wire.DecodeFrame(b)
}

// writeNginxStatus reports the managed nginx state; status is advisory so a
// write failure only loses a UI refresh, never the tunnel.
func (c *wsClient) writeNginxStatus(ctx context.Context, l agentLink, st core.NginxStatus) {
	if st.UpdatedAt.IsZero() {
		st.UpdatedAt = time.Now().UTC()
	}
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = c.write(ctx, l, wire.TypeNginxStatus, b)
}

func (c *wsClient) statsLoop(ctx context.Context, l agentLink, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := c.write(ctx, l, wire.TypeStats, c.collect().Marshal()); err != nil {
			if ctx.Err() == nil {
				l.close()
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (c *wsClient) collect() wire.Stats {
	rx, tx, ips := c.counter.Snapshot()
	st := wire.Stats{UnixMilli: time.Now().UnixMilli(), RxBytes: rx, TxBytes: tx}
	for _, p := range c.dev.PeerStats() {
		rtt := p.HandshakeRTTNano / 1000
		if rtt > 1<<32-1 {
			rtt = 0
		}
		st.Peers = append(st.Peers, wire.PeerStat{
			PublicKey:          p.PublicKey,
			RxBytes:            p.RxBytes,
			TxBytes:            p.TxBytes,
			LastHandshakeNano:  p.LastHandshakeNano,
			HandshakeRTTMicros: uint32(rtt),
		})
	}
	for _, s := range ips {
		st.IPs = append(st.IPs, wire.IPStat{IP: s.IP, RxBytes: s.Rx, TxBytes: s.Tx})
	}
	for _, f := range portfwd.ForwardCounters() {
		frx, ftx := f.Bytes()
		st.Forwards = append(st.Forwards, wire.ForwardStat{Protocol: f.Protocol, Listen: f.Listen, RxBytes: frx, TxBytes: ftx})
	}
	return st
}
