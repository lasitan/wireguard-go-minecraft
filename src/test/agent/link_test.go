package agent_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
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
// endpoint answers both the gRPC control stream and the REST API.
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

func TestHandshakeOverGRPC(t *testing.T) {
	s, addr := newMasterForAgent(t)
	node, err := s.Store().Enroll("card", core.RoleClient, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	c := NewControlClientForTest(&config.AgentBootstrap{MasterURL: "http://" + addr, Key: node.Token})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	id, err := c.HandshakeForTest(ctx)
	if err != nil {
		t.Fatalf("grpc handshake: %v", err)
	}
	if id != node.ID {
		t.Fatalf("handshake node %q, want %q", id, node.ID)
	}
}

func TestHandshakeRejectsBadTokenOverGRPC(t *testing.T) {
	_, addr := newMasterForAgent(t)
	c := NewControlClientForTest(&config.AgentBootstrap{MasterURL: "http://" + addr, Key: "not-a-token"})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if id, err := c.HandshakeForTest(ctx); err == nil {
		t.Fatalf("bad token accepted for node %q", id)
	}
}

// A Master that cannot serve HTTP/2 never completes the gRPC handshake: the
// client must report "not connected" so ConfigLoop drops to HTTP polling
// instead of spinning on a stream that will never open.
func TestControlClientUnreachableMasterFallsBack(t *testing.T) {
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer old.Close()

	c := NewControlClientForTest(&config.AgentBootstrap{MasterURL: old.URL, Key: "tok"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	connected, err := c.Run(ctx)
	if connected || err == nil {
		t.Fatalf("connected=%v err=%v; want handshake failure", connected, err)
	}
}
