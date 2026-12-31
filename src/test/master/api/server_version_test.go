package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/src/core"
	"golang.zx2c4.com/wireguard/src/core/grpclink"
	"golang.zx2c4.com/wireguard/src/core/wire"
	. "golang.zx2c4.com/wireguard/src/master/api"
	"golang.zx2c4.com/wireguard/src/update"
)

func TestVersionAPI(t *testing.T) {
	update.SetCurrent("2.0.2")
	s, c := newAPIFixture(t)
	s.Updates().Fetch = func(context.Context) (*update.Release, error) {
		return &update.Release{Tag: "v2.0.3", Version: "2.0.3", URL: update.ReleasesURL + "/tag/v2.0.3"}, nil
	}
	s.Updates().CheckNow()

	oldAgent, _ := s.Store().Enroll("old", core.RoleClient, "", 0)
	newAgent, _ := s.Store().Enroll("new", core.RoleClient, "", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addr, secure, err := grpclink.Target(c.base)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := grpclink.Dial(addr, secure)
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	for _, a := range []struct{ token, ver string }{{oldAgent.Token, "lasitan-agent/2"}, {newAgent.Token, "2.0.3"}} {
		st, err := grpclink.Open(ctx, cc)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		hello := wire.EncodeFrame(wire.TypeHello, 1, wire.Hello{Token: a.token, Version: a.ver}.Marshal())
		if err := st.Send(hello); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Recv(); err != nil { // HelloAck
			t.Fatal(err)
		}
	}

	var v VersionView
	if code := c.do(http.MethodGet, "/api/version", nil, &v); code != 200 {
		t.Fatalf("status %d", code)
	}
	if v.Current != "2.0.2" || v.Latest != "2.0.3" || !v.HasUpdate {
		t.Fatalf("version view %+v", v.Status)
	}
	if !strings.Contains(v.Commands.Linux, "install.sh") || v.Commands.Installed == "" {
		t.Fatalf("commands %+v", v.Commands)
	}
	if len(v.OutdatedAgents) != 1 || v.OutdatedAgents[0].NodeID != oldAgent.ID || v.OutdatedAgents[0].Version != "" {
		t.Fatalf("outdated %+v", v.OutdatedAgents)
	}

	var st NodeStatsView
	c.do(http.MethodGet, "/api/nodes/stats?id="+newAgent.ID, nil, &st)
	if st.AgentVersion != "2.0.3" || st.Link != "grpc" {
		t.Fatalf("stats version %q link %q", st.AgentVersion, st.Link)
	}

	anon := &apiClient{t: t, base: c.base}
	if code := anon.do(http.MethodGet, "/api/version", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous status %d", code)
	}
}
