package agent

import (
	"context"

	"google.golang.org/grpc"

	"golang.zx2c4.com/wireguard/src/core/grpclink"
)

// agentLink is the transport half of the Master control channel: opaque wire
// frames in and out. The channel is gRPC only, but the session loop stays
// written against this interface so it never names a transport.
type agentLink interface {
	read(ctx context.Context) ([]byte, error)
	write(ctx context.Context, b []byte) error
	close()
}

// dialGRPC opens the control stream. Master serves it on the same host:port as
// the REST API, so no extra port needs to be reachable from the card.
func (c *controlClient) dialGRPC(ctx context.Context) (agentLink, error) {
	addr, secure, err := grpclink.Target(c.boot.MasterURL)
	if err != nil {
		return nil, err
	}
	cc, err := grpclink.Dial(addr, secure)
	if err != nil {
		return nil, err
	}
	st, err := grpclink.Open(ctx, cc)
	if err != nil {
		_ = cc.Close()
		return nil, err
	}
	return &grpcAgentLink{cc: cc, st: st}, nil
}

type grpcAgentLink struct {
	cc *grpc.ClientConn
	st grpclink.Stream
}

// read honours ctx by racing the blocking receive: gRPC has no per-receive
// deadline, and the session drops the link as soon as a read times out.
func (l *grpcAgentLink) read(ctx context.Context) ([]byte, error) {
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

func (l *grpcAgentLink) write(_ context.Context, b []byte) error { return l.st.Send(b) }

func (l *grpcAgentLink) close() {
	_ = l.st.Close()
	_ = l.cc.Close()
}
