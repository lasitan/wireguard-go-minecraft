package hub

import (
	"context"
	"errors"
	"time"

	"github.com/coder/websocket"

	"golang.zx2c4.com/wireguard/src/core/grpclink"
	"golang.zx2c4.com/wireguard/src/core/wire"
	"golang.zx2c4.com/wireguard/src/master/store"
	"golang.zx2c4.com/wireguard/src/update"
)

// agentLink is the transport half of a control session: it moves opaque
// frames and nothing else. Everything above it (hello, config push, stats,
// ping) is shared, so a node may arrive over WebSocket or gRPC and behave
// identically.
type agentLink interface {
	// kind reports the link type carried in presence frames.
	kind() uint8
	read(ctx context.Context) ([]byte, error)
	write(ctx context.Context, b []byte) error
	// close ends the session normally.
	close()
	// reject aborts the session after a protocol or auth failure.
	reject(reason string)
}

type wsLink struct {
	ws *websocket.Conn
}

func (l *wsLink) kind() uint8 { return wire.LinkWS }

func (l *wsLink) read(ctx context.Context) ([]byte, error) {
	typ, b, err := l.ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageBinary {
		return nil, errors.New("expected binary frame")
	}
	return b, nil
}

func (l *wsLink) write(ctx context.Context, b []byte) error {
	return l.ws.Write(ctx, websocket.MessageBinary, b)
}

func (l *wsLink) close() { l.ws.Close(websocket.StatusNormalClosure, "") }

func (l *wsLink) reject(reason string) { l.ws.Close(websocket.StatusPolicyViolation, reason) }

type grpcLink struct {
	st grpclink.Stream
}

func (l *grpcLink) kind() uint8 { return wire.LinkGRPC }

// read honours ctx even though a gRPC receive cannot be cancelled directly:
// the session drops the frame and lets the underlying stream error out when
// the peer disappears.
func (l *grpcLink) read(ctx context.Context) ([]byte, error) {
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		b, err := l.st.Recv()
		ch <- result{b, err}
	}()
	select {
	case r := <-ch:
		return r.b, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *grpcLink) write(_ context.Context, b []byte) error { return l.st.Send(b) }

func (l *grpcLink) close() { _ = l.st.Close() }

func (l *grpcLink) reject(string) {}

// GRPCHandler serves one gRPC control stream. It is registered by the API
// server alongside the REST routes, on the same listener.
func (h *Hub) GRPCHandler() grpclink.Handler {
	return func(st grpclink.Stream) error {
		h.serve(&grpcLink{st: st}, "")
		return nil
	}
}

func (h *Hub) serve(link agentLink, remote string) {
	defer link.close()

	helloCtx, cancelHello := context.WithTimeout(context.Background(), hubHelloTimeout)
	node, hello, err := h.readHello(helloCtx, link)
	cancelHello()
	if err != nil {
		code := wire.ErrCodeProtocol
		if errors.Is(err, store.ErrUnauthorized) {
			code = wire.ErrCodeAuth
		}
		wctx, wc := context.WithTimeout(context.Background(), hubWriteTimeout)
		_ = link.write(wctx, wire.EncodeFrame(wire.TypeError, 0, wire.ErrorMsg{Code: code, Message: err.Error()}.Marshal()))
		wc()
		link.reject(err.Error())
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := &agentConn{
		nodeID:  node.ID,
		version: update.Valid(hello.Version),
		link:    link,
		send:    make(chan []byte, hubSendQueue),
		cfgSig:  make(chan struct{}, 1),
		updAck:  make(chan wire.UpdateAck, 1),
		sudoAck: make(chan wire.SudoAck, 1),
		ctx:     ctx,
		cancel:  cancel,
	}
	now := time.Now()
	h.register(c)
	h.stats.MarkConnected(node.ID, now)
	_ = h.store.TouchLastSeen(node.ID, now)
	c.lastTouch = now
	h.RecordPublicIPs(node, hello, remote)

	ackCtx, ackCancel := context.WithTimeout(ctx, hubWriteTimeout)
	err = link.write(ackCtx, c.frame(wire.TypeHelloAck, wire.HelloAck{NodeID: node.ID, StatsIntervalMs: hubStatsIntervalMs}.Marshal()))
	ackCancel()
	if err != nil {
		cancel()
		if h.unregister(c) {
			h.stats.MarkDisconnected(node.ID)
		}
		return
	}
	if d, err := h.store.DesiredForNode(node.ID); err == nil {
		c.queueConfig(d)
	}

	h.connChanged()
	go h.writeLoop(c)
	h.readLoop(c)

	cancel()
	if h.unregister(c) {
		h.stats.MarkDisconnected(node.ID)
		h.connChanged()
	}
}
