package hub_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	"golang.zx2c4.com/wireguard/src/core"
	"golang.zx2c4.com/wireguard/src/core/grpclink"
	"golang.zx2c4.com/wireguard/src/core/wire"
	. "golang.zx2c4.com/wireguard/src/master/hub"
	"golang.zx2c4.com/wireguard/src/master/stats"
	"golang.zx2c4.com/wireguard/src/master/store"
	"golang.zx2c4.com/wireguard/src/master/storetest"
)

// testAgent is the agent side of one gRPC control stream.
type testAgent struct {
	cc *grpc.ClientConn
	st grpclink.Stream
}

func (a *testAgent) send(ctx context.Context, t wire.MsgType, seq uint32, payload []byte) error {
	return a.st.Send(wire.EncodeFrame(t, seq, payload))
}

func (a *testAgent) close() {
	_ = a.st.Close()
	_ = a.cc.Close()
}

// newHubFixture serves the Hub's gRPC control service on a real port, which is
// how the API server mounts it, so sessions here behave exactly like sessions
// from a real card.
func newHubFixture(t *testing.T) (*store.Store, *Hub, string) {
	t.Helper()
	st := storetest.Open(t, "10.10.0.0/16")
	h := NewHub(st, stats.NewStatsService(st))
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpclink.NewServer(h.GRPCHandler())
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	return st, h, lis.Addr().String()
}

func dialAgent(ctx context.Context, addr, token string) (*testAgent, error) {
	cc, err := grpclink.Dial(addr, false)
	if err != nil {
		return nil, err
	}
	st, err := grpclink.Open(ctx, cc)
	if err != nil {
		_ = cc.Close()
		return nil, err
	}
	a := &testAgent{cc: cc, st: st}
	hello := wire.Hello{Token: token, Version: "test"}
	if err := a.send(ctx, wire.TypeHello, 1, hello.Marshal()); err != nil {
		a.close()
		return nil, err
	}
	return a, nil
}

func readFrame(ctx context.Context, a *testAgent) (wire.Frame, error) {
	b, err := a.st.Recv()
	if err != nil {
		return wire.Frame{}, err
	}
	return wire.DecodeFrame(b)
}

// readNonPing reads the next frame, answering heartbeat Pings like a real
// agent. Slow runners can exceed hubPingInterval between two expected frames.
func readNonPing(ctx context.Context, a *testAgent) (wire.Frame, error) {
	for {
		f, err := readFrame(ctx, a)
		if err != nil || f.Type != wire.TypePing {
			return f, err
		}
		if err := a.send(ctx, wire.TypePong, f.Seq, f.Payload); err != nil {
			return f, err
		}
	}
}

func TestHubHandshakeStatsAndPush(t *testing.T) {
	st, hub, addr := newHubFixture(t)
	node, err := st.Enroll("a", core.RoleClient, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	a, err := dialAgent(ctx, addr, node.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()

	f, err := readFrame(ctx, a)
	if err != nil || f.Type != wire.TypeHelloAck {
		t.Fatalf("want HelloAck, got %v %v", f.Type, err)
	}
	var ack wire.HelloAck
	if err := ack.Unmarshal(f.Payload); err != nil || ack.NodeID != node.ID {
		t.Fatalf("ack: %+v %v", ack, err)
	}
	f, err = readFrame(ctx, a)
	if err != nil || f.Type != wire.TypeConfigPush {
		t.Fatalf("want ConfigPush, got %v %v", f.Type, err)
	}
	var d core.DesiredConfig
	if err := json.Unmarshal(f.Payload, &d); err != nil || d.NodeID != node.ID {
		t.Fatalf("config: %+v %v", d, err)
	}

	for i, rx := range []uint64{100, 300} {
		if err := a.send(ctx, wire.TypeStats, uint32(i+2), wire.Stats{RxBytes: rx, TxBytes: rx / 2}.Marshal()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if live, _ := hub.Stats().Live(node.ID); live.RxRate > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stats not ingested")
		}
		time.Sleep(20 * time.Millisecond)
	}

	hub.PushAll()
	f, err = readFrame(ctx, a)
	if err != nil || f.Type != wire.TypeConfigPush {
		t.Fatalf("want pushed config, got %v %v", f.Type, err)
	}
}

func TestHubRejectsBadToken(t *testing.T) {
	_, hub, addr := newHubFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a, err := dialAgent(ctx, addr, "nope")
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	f, err := readFrame(ctx, a)
	if err != nil || f.Type != wire.TypeError {
		t.Fatalf("want Error, got %v %v", f.Type, err)
	}
	var em wire.ErrorMsg
	if em.Unmarshal(f.Payload) != nil || em.Code != wire.ErrCodeAuth {
		t.Fatalf("error msg: %+v", em)
	}
	if hub.Count() != 0 {
		t.Fatal("rejected agent must not be registered")
	}
}

func TestHubReplacesDuplicateConnection(t *testing.T) {
	st, hub, addr := newHubFixture(t)
	node, err := st.Enroll("a", core.RoleClient, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := dialAgent(ctx, addr, node.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer first.close()
	if _, err := readFrame(ctx, first); err != nil {
		t.Fatal(err)
	}
	second, err := dialAgent(ctx, addr, node.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer second.close()
	if _, err := readFrame(ctx, second); err != nil {
		t.Fatal(err)
	}
	// The old stream must be ended by the server.
	for {
		if _, err := readFrame(ctx, first); err != nil {
			break
		}
	}
	if hub.Count() != 1 {
		t.Fatalf("count = %d", hub.Count())
	}
}

// TestHubManyConnections holds 1000 concurrent agents, each reporting stats,
// then broadcasts a config push to all of them.
func TestHubManyConnections(t *testing.T) {
	if testing.Short() {
		t.Skip("stress test")
	}
	const n = 1000
	st, hub, addr := newHubFixture(t)
	tokens := make([]string, n)
	for i := range tokens {
		node, err := st.Enroll(fmt.Sprintf("n%d", i), core.RoleClient, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		tokens[i] = node.Token
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	conns := make([]*testAgent, n)
	var wg sync.WaitGroup
	errs := make(chan error, n)
	sem := make(chan struct{}, 64)
	for i := range tokens {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			a, err := dialAgent(ctx, addr, tokens[i])
			if err != nil {
				errs <- err
				return
			}
			conns[i] = a
			for want := 0; want < 2; want++ { // HelloAck + ConfigPush
				if _, err := readNonPing(ctx, a); err != nil {
					errs <- err
					return
				}
			}
			if err := a.send(ctx, wire.TypeStats, 2, wire.Stats{RxBytes: 1, TxBytes: 1}.Marshal()); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	defer func() {
		for _, a := range conns {
			if a != nil {
				a.close()
			}
		}
	}()
	if got := hub.Count(); got != n {
		t.Fatalf("connected = %d, want %d", got, n)
	}

	start := time.Now()
	hub.PushAll()
	var got sync.WaitGroup
	for _, a := range conns {
		got.Add(1)
		go func(a *testAgent) {
			defer got.Done()
			f, err := readNonPing(ctx, a)
			if err != nil || f.Type != wire.TypeConfigPush {
				t.Errorf("push: %v %v", f.Type, err)
			}
		}(a)
	}
	got.Wait()
	t.Logf("pushed config to %d agents in %v", n, time.Since(start))
}
