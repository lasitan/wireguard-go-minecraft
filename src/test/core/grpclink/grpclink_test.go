package grpclink_test

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"golang.zx2c4.com/wireguard/src/core/grpclink"
)

// The hand-written service descriptor must be a working bidirectional stream:
// several frames in, several frames back, on one call.
func TestStreamRoundTrip(t *testing.T) {
	lis := bufconn.Listen(1 << 20)
	srv := grpclink.NewServer(func(st grpclink.Stream) error {
		for {
			b, err := st.Recv()
			if err != nil {
				return nil
			}
			if err := st.Send(append([]byte("echo:"), b...)); err != nil {
				return nil
			}
		}
	})
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cc, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()

	st, err := grpclink.Open(ctx, cc)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"hello", "config", "stats"} {
		if err := st.Send([]byte(want)); err != nil {
			t.Fatalf("send %q: %v", want, err)
		}
		got, err := st.Recv()
		if err != nil {
			t.Fatalf("recv %q: %v", want, err)
		}
		if string(got) != "echo:"+want {
			t.Fatalf("recv = %q, want echo:%s", got, want)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestTarget(t *testing.T) {
	cases := []struct {
		in     string
		addr   string
		secure bool
	}{
		{"http://m.example:8443/", "m.example:8443", false},
		{"https://m.example", "m.example:443", true},
		{"http://10.0.0.1", "10.0.0.1:80", false},
		{"https://[::1]:9000/base/", "[::1]:9000", true},
	}
	for _, c := range cases {
		addr, secure, err := grpclink.Target(c.in)
		if err != nil {
			t.Fatalf("Target(%q): %v", c.in, err)
		}
		if addr != c.addr || secure != c.secure {
			t.Fatalf("Target(%q) = %q secure=%v, want %q secure=%v", c.in, addr, secure, c.addr, c.secure)
		}
	}
	if _, _, err := grpclink.Target("ftp://m.example"); err == nil {
		t.Fatal("want error for unsupported scheme")
	}
}
