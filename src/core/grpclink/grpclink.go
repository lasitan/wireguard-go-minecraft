// Package grpclink carries the cluster control channel over gRPC.
//
// The payload is the very same binary frame the WebSocket transport uses
// (wire.EncodeFrame), sent as an opaque bytes message. That keeps one codec,
// one message set and one dispatch loop for both transports, so a node can
// switch transport mid-flight without the Master noticing any difference.
//
// No protoc is involved: the service descriptor is written by hand and the
// message type is google.protobuf.BytesValue, which already implements
// proto.Message.
package grpclink

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"golang.zx2c4.com/wireguard/src/core/wire"
)

const (
	// ServiceName is the gRPC service holding the control stream.
	ServiceName = "lasitan.cluster.Link"
	// StreamName is the single bidirectional stream of that service.
	StreamName = "Channel"
	// Method is the fully qualified stream path used by clients.
	Method = "/" + ServiceName + "/" + StreamName
)

// grpcMessageLimit leaves room for the frame header and gRPC's 5-byte prefix
// on top of the largest frame the wire codec accepts.
const grpcMessageLimit = wire.MaxFrameBytes + 1024

// Stream is one open control channel: frames in, frames out.
type Stream interface {
	Recv() ([]byte, error)
	Send(b []byte) error
	Close() error
}

// Handler serves one accepted stream until it ends.
type Handler func(Stream) error

// service only exists so the hand-written ServiceDesc has a handler type;
// gRPC never calls it (the stream handler does the work).
type service interface {
	Channel(Stream) error
}

// Register adds the control service to gs. Passing a nil implementation is
// safe: gRPC only checks HandlerType when an implementation is supplied.
func Register(gs *grpc.Server, h Handler) {
	gs.RegisterService(&grpc.ServiceDesc{
		ServiceName: ServiceName,
		HandlerType: (*service)(nil),
		Streams: []grpc.StreamDesc{{
			StreamName:    StreamName,
			Handler:       streamHandler(h),
			ServerStreams: true,
			ClientStreams: true,
		}},
		Metadata: "lasitan/cluster/link",
	}, nil)
}

func streamHandler(h Handler) grpc.StreamHandler {
	return func(_ any, ss grpc.ServerStream) error {
		return h(&serverStream{ss: ss})
	}
}

type serverStream struct {
	ss grpc.ServerStream
}

func (s *serverStream) Recv() ([]byte, error) {
	var m wrapperspb.BytesValue
	if err := s.ss.RecvMsg(&m); err != nil {
		return nil, err
	}
	return m.Value, nil
}

func (s *serverStream) Send(b []byte) error {
	return s.ss.SendMsg(&wrapperspb.BytesValue{Value: b})
}

func (s *serverStream) Close() error {
	return nil // the handler returning ends the stream
}

// Open starts the bidirectional control stream on an established connection.
func Open(ctx context.Context, cc *grpc.ClientConn) (Stream, error) {
	st, err := cc.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true, ClientStreams: true}, Method)
	if err != nil {
		return nil, err
	}
	return &clientStream{st: st}, nil
}

type clientStream struct {
	st grpc.ClientStream
}

func (c *clientStream) Recv() ([]byte, error) {
	var m wrapperspb.BytesValue
	if err := c.st.RecvMsg(&m); err != nil {
		return nil, err
	}
	return m.Value, nil
}

func (c *clientStream) Send(b []byte) error {
	return c.st.SendMsg(&wrapperspb.BytesValue{Value: b})
}

func (c *clientStream) Close() error {
	return c.st.CloseSend()
}

// NewServer builds a gRPC server carrying only the control service.
func NewServer(h Handler, opts ...grpc.ServerOption) *grpc.Server {
	opts = append(opts,
		grpc.MaxRecvMsgSize(grpcMessageLimit),
		grpc.MaxSendMsgSize(grpcMessageLimit),
	)
	gs := grpc.NewServer(opts...)
	Register(gs, h)
	return gs
}

// Dial connects to target ("host:port"). secure selects TLS with the system
// root set, which is the same trust model the wss:// transport uses.
func Dial(target string, secure bool) (*grpc.ClientConn, error) {
	creds := insecure.NewCredentials()
	if secure {
		creds = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	}
	return grpc.NewClient(target,
		grpc.WithTransportCredentials(creds),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(grpcMessageLimit),
			grpc.MaxCallSendMsgSize(grpcMessageLimit),
		),
	)
}

// Target turns the configured Master URL into the gRPC authority to dial.
// gRPC shares the HTTP port, so the only thing that changes is the default
// port when the URL omits one.
func Target(masterURL string) (addr string, secure bool, err error) {
	u, err := url.Parse(strings.TrimSuffix(strings.TrimSpace(masterURL), "/"))
	if err != nil {
		return "", false, err
	}
	switch u.Scheme {
	case "https":
		secure = true
	case "http":
		secure = false
	default:
		return "", false, fmt.Errorf("unsupported master url scheme %q", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return "", false, errors.New("master url has no host")
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if secure {
			port = "443"
		}
	}
	return net.JoinHostPort(host, port), secure, nil
}
