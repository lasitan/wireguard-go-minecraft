package api_test

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	"golang.zx2c4.com/wireguard/src/core"
	"golang.zx2c4.com/wireguard/src/core/config"
	"golang.zx2c4.com/wireguard/src/core/grpclink"
	"golang.zx2c4.com/wireguard/src/core/wire"
	. "golang.zx2c4.com/wireguard/src/master/api"
	"golang.zx2c4.com/wireguard/src/master/storetest"
)

// readGRPCFrame reads one wire frame, skipping heartbeat pings.
func readGRPCFrame(t *testing.T, ctx context.Context, st grpclink.Stream) wire.Frame {
	t.Helper()
	for {
		b, err := st.Recv()
		if err != nil {
			t.Fatalf("recv: %v", err)
		}
		f, err := wire.DecodeFrame(b)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if f.Type != wire.TypePing {
			return f
		}
	}
}

// An agent must be able to enrol its control channel over gRPC on the very
// same port the REST API listens on (h2c), and Master must report it as a gRPC
// link everywhere the UI looks.
func TestAgentOverGRPC(t *testing.T) {
	s, err := NewServer(config.MasterConfig{AdminPassword: "pw", DataDir: t.TempDir(), DisableGeoIPOnline: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Store().Close() })
	storetest.SetSettings(t, s.Store(), "10.10.0.0/24")

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h2c.NewHandler(s.Handler(), &http2.Server{})}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = srv.Close() })

	agent, err := s.Store().Enroll("card-grpc", core.RoleClient, "", 0)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cc, err := grpclink.Dial(lis.Addr().String(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	st, err := grpclink.Open(ctx, cc)
	if err != nil {
		t.Fatal(err)
	}
	hello := wire.Hello{Token: agent.Token, Version: "2.19.0"}
	if err := st.Send(wire.EncodeFrame(wire.TypeHello, 1, hello.Marshal())); err != nil {
		t.Fatal(err)
	}
	f := readGRPCFrame(t, ctx, st)
	if f.Type != wire.TypeHelloAck {
		t.Fatalf("handshake frame type %d, want hello ack", f.Type)
	}
	var ack wire.HelloAck
	if err := ack.Unmarshal(f.Payload); err != nil || ack.NodeID != agent.ID || ack.StatsIntervalMs == 0 {
		t.Fatalf("hello ack %+v err %v", ack, err)
	}

	// The session pushes the node's desired config as soon as it is up.
	if f := readGRPCFrame(t, ctx, st); f.Type != wire.TypeConfigPush {
		t.Fatalf("first pushed frame type %d, want config push", f.Type)
	}

	kind, ok := s.Hub().LinkKind(agent.ID)
	if !ok || kind != wire.LinkGRPC {
		t.Fatalf("link kind = %d connected=%v, want grpc", kind, ok)
	}

	// The REST API shares the port and must report the gRPC link.
	c := &apiClient{t: t, base: "http://" + lis.Addr().String()}
	var login struct{ Token string }
	if code := c.do(http.MethodPost, "/api/login", map[string]string{"password": "pw"}, &login); code != 200 {
		t.Fatal("login failed")
	}
	c.token = login.Token
	var stats NodeStatsView
	if code := c.do(http.MethodGet, "/api/nodes/stats?id="+agent.ID, nil, &stats); code != 200 {
		t.Fatalf("stats status %d", code)
	}
	if stats.Link != "grpc" || stats.AgentVersion != "2.19.0" {
		t.Fatalf("stats link %q version %q", stats.Link, stats.AgentVersion)
	}

	// A bogus token must be rejected over gRPC exactly like over WebSocket.
	bad, err := grpclink.Open(ctx, cc)
	if err != nil {
		t.Fatal(err)
	}
	if err := bad.Send(wire.EncodeFrame(wire.TypeHello, 1, wire.Hello{Token: "nope"}.Marshal())); err != nil {
		t.Fatal(err)
	}
	bf := readGRPCFrame(t, ctx, bad)
	var em wire.ErrorMsg
	if bf.Type != wire.TypeError || em.Unmarshal(bf.Payload) != nil || em.Code != wire.ErrCodeAuth {
		t.Fatalf("bad token frame %d payload %q", bf.Type, bf.Payload)
	}
}
