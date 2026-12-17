package agent_test

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	. "golang.zx2c4.com/wireguard/src/agent"
	"golang.zx2c4.com/wireguard/src/core"
	"golang.zx2c4.com/wireguard/src/core/config"
	"golang.zx2c4.com/wireguard/src/master/api"
	"golang.zx2c4.com/wireguard/src/master/storetest"
)

// newMasterForAgent starts a real Master on a real port with h2c, so the same
// endpoint answers both the gRPC stream and the WebSocket upgrade.
func newMasterForAgent(t *testing.T) (*api.Server, string) {
	t.Helper()
	s, err := api.NewServer(config.MasterConfig{AdminPassword: "pw", DataDir: t.TempDir(), DisableGeoIPOnline: true})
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
	return s, lis.Addr().String()
}

// Both transports must complete Hello/HelloAck against one Master; gRPC is the
// default one, the WebSocket stays as fallback.
func TestHandshakeBothTransports(t *testing.T) {
	s, addr := newMasterForAgent(t)
	node, err := s.Store().Enroll("card", core.RoleClient, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	c := NewWsClientForTest(&config.AgentBootstrap{MasterURL: "http://" + addr, Key: node.Token})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, transport := range []string{"grpc", "ws"} {
		id, err := c.HandshakeForTest(ctx, transport)
		if err != nil {
			t.Fatalf("%s handshake: %v", transport, err)
		}
		if id != node.ID {
			t.Fatalf("%s handshake node %q, want %q", transport, id, node.ID)
		}
	}
}

func TestHandshakeRejectsBadTokenOverGRPC(t *testing.T) {
	_, addr := newMasterForAgent(t)
	c := NewWsClientForTest(&config.AgentBootstrap{MasterURL: "http://" + addr, Key: "not-a-token"})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if id, err := c.HandshakeForTest(ctx, "grpc"); err == nil {
		t.Fatalf("bad token accepted for node %q", id)
	}
}
