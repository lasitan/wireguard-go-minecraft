package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
	"golang.zx2c4.com/wireguard/src/update"
)

type upgradeReply struct {
	Master  *UpgradeResult  `json:"master"`
	Agents  []UpgradeResult `json:"agents"`
	Upgrade UpgradeReport   `json:"upgrade"`
}

// serveH2C puts the Master on a free port with h2c, so one endpoint answers
// both the REST API and the gRPC control stream, exactly like production.
func serveH2C(t *testing.T, s *Server) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h2c.NewHandler(s.Handler(), &http2.Server{})}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + lis.Addr().String()
}

// newAPIFixtureAt is newAPIFixture with a caller-chosen data dir, so a test can
// restart the Master on the same state.
func newAPIFixtureAt(t *testing.T, dir string) (*Server, *apiClient) {
	t.Helper()
	s, err := NewServer(config.MasterConfig{AdminPassword: "pw", DataDir: dir, DisableGeoIPOnline: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Store().Close() })
	storetest.SetSettings(t, s.Store(), "10.10.0.0/24")
	c := &apiClient{t: t, base: serveH2C(t, s)}
	var login struct{ Token string }
	if c.do(http.MethodPost, "/api/login", map[string]string{"password": "pw"}, &login) != 200 {
		t.Fatal("login failed")
	}
	c.token = login.Token
	return s, c
}

// fakeAgent connects to the Master, reports version, and answers every
// TypeUpdate with ackOK. The commands it received land on the returned channel.
func fakeAgent(t *testing.T, base, token, version string, ackOK bool) <-chan wire.UpdateCmd {
	t.Helper()
	cmds := make(chan wire.UpdateCmd, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	addr, secure, err := grpclink.Target(base)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := grpclink.Dial(addr, secure)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })
	st, err := grpclink.Open(ctx, cc)
	if err != nil {
		t.Fatal(err)
	}
	hello := wire.EncodeFrame(wire.TypeHello, 1, wire.Hello{Token: token, Version: version}.Marshal())
	if err := st.Send(hello); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Recv(); err != nil { // HelloAck
		t.Fatal(err)
	}
	go func() {
		for {
			b, err := st.Recv()
			if err != nil {
				return
			}
			f, err := wire.DecodeFrame(b)
			if err != nil || f.Type != wire.TypeUpdate {
				continue
			}
			var cmd wire.UpdateCmd
			if cmd.Unmarshal(f.Payload) != nil {
				return
			}
			cmds <- cmd
			ack := wire.UpdateAck{OK: ackOK, Message: "已启动升级进程"}
			if !ackOK {
				ack.Message = "升级进程启动失败：磁盘已满"
			}
			_ = st.Send(wire.EncodeFrame(wire.TypeUpdateAck, 2, ack.Marshal()))
		}
	}()
	return cmds
}

// releaseFixture points the Master's update checker at a release whose package
// lives on a counting HTTP server, and returns the number of package downloads.
func releaseFixture(t *testing.T, s *Server, version string) (assetName string, downloads *atomic.Int32) {
	t.Helper()
	body := []byte("release-binary-" + version)
	sum := sha256.Sum256(body)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	name, err := update.BinaryAssetName(version)
	if err != nil {
		t.Skipf("no binary asset for this host: %v", err)
	}
	rel := &update.Release{
		Tag:     "v" + version,
		Version: version,
		Assets: []update.Asset{{
			Name:   name,
			URL:    srv.URL + "/" + name,
			Size:   int64(len(body)),
			SHA256: hex.EncodeToString(sum[:]),
		}},
	}
	s.Updates().Fetch = func(context.Context) (*update.Release, error) { return rel, nil }
	s.Updates().CheckNow()
	return name, &hits
}

func latestBody(url string) (string, error) {
	resp, err := http.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// Two machines upgrading through the Master must pull one package in total, and
// the report the UI consumes has to say both are running.
func TestUpgradeTwoAgentsShareOnePackage(t *testing.T) {
	update.SetCurrent("2.0.2")
	defer update.SetCurrent("")
	s, c := newAPIFixture(t)
	name, downloads := releaseFixture(t, s, "2.0.3")

	a1, _ := s.Store().Enroll("a1", core.RoleClient, "", 0)
	a2, _ := s.Store().Enroll("a2", core.RoleClient, "", 0)
	cmds1 := fakeAgent(t, c.base, a1.Token, "2.0.2", true)
	cmds2 := fakeAgent(t, c.base, a2.Token, "2.0.2", true)

	var resp upgradeReply
	if code := c.do(http.MethodPost, "/api/version/upgrade", map[string]any{"nodeIds": []string{a1.ID, a2.ID}}, &resp); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(resp.Agents) != 2 || !resp.Agents[0].OK || !resp.Agents[1].OK {
		t.Fatalf("agents %+v", resp.Agents)
	}

	got := make([]wire.UpdateCmd, 2)
	for i, ch := range []<-chan wire.UpdateCmd{cmds1, cmds2} {
		select {
		case got[i] = <-ch:
		case <-time.After(10 * time.Second):
			t.Fatal("agent never received the update command")
		}
	}
	if got[0].PkgURL == "" || got[0].PkgURL != got[1].PkgURL {
		t.Fatalf("relay urls %q and %q", got[0].PkgURL, got[1].PkgURL)
	}
	if !strings.Contains(got[0].PkgURL, "/api/agent/update/pkg?t=") {
		t.Fatalf("relay url %q", got[0].PkgURL)
	}
	rel, err := update.ParseManifest(got[0].Release)
	if err != nil || rel.Version != "2.0.3" {
		t.Fatalf("manifest %+v err %v", rel, err)
	}

	// Both machines download through the Master; only one fetch hits the source.
	for i := 0; i < 2; i++ {
		body, err := latestBody(got[0].PkgURL + "&name=" + name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(body, "release-binary-2.0.3") {
			t.Fatalf("package body %q", body)
		}
	}
	if n := downloads.Load(); n != 1 {
		t.Fatalf("source downloads %d, want 1", n)
	}

	var v VersionView
	if code := c.do(http.MethodGet, "/api/version", nil, &v); code != 200 {
		t.Fatalf("version status %d", code)
	}
	if len(v.Upgrades.Targets) != 2 {
		t.Fatalf("report %+v", v.Upgrades)
	}
	for _, e := range v.Upgrades.Targets {
		if e.Phase != "running" || e.To != "2.0.3" || e.From != "2.0.2" {
			t.Fatalf("target %+v", e)
		}
	}

	// A stale ticket cannot be used to pull anything.
	bad := strings.Split(got[0].PkgURL, "?")[0] + "?t=nope&name=" + name
	respBad, err := http.Get(bad)
	if err != nil {
		t.Fatal(err)
	}
	defer respBad.Body.Close()
	if respBad.StatusCode != http.StatusForbidden {
		t.Fatalf("stale ticket status %d", respBad.StatusCode)
	}
}

// One machine downloads from GitHub directly: the Master only relays when a
// fleet or a blocked network makes it worthwhile.
func TestUpgradeSingleAgentDownloadsFromGitHub(t *testing.T) {
	update.SetCurrent("2.0.2")
	defer update.SetCurrent("")
	s, c := newAPIFixture(t)
	releaseFixture(t, s, "2.0.3")

	a1, _ := s.Store().Enroll("a1", core.RoleClient, "", 0)
	cmds := fakeAgent(t, c.base, a1.Token, "2.0.2", true)

	var resp upgradeReply
	if code := c.do(http.MethodPost, "/api/version/upgrade", map[string]any{"nodeIds": []string{a1.ID}}, &resp); code != 200 {
		t.Fatalf("status %d", code)
	}
	select {
	case cmd := <-cmds:
		if cmd.PkgURL != "" {
			t.Fatalf("single machine should not relay: %q", cmd.PkgURL)
		}
		if len(cmd.Release) == 0 {
			t.Fatal("manifest must still be handed over")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("agent never received the update command")
	}
}

// A refused updater must surface as a failed target, not as a silent wait.
func TestUpgradeAckFailureReported(t *testing.T) {
	update.SetCurrent("2.0.2")
	defer update.SetCurrent("")
	s, c := newAPIFixture(t)
	releaseFixture(t, s, "2.0.3")

	a1, _ := s.Store().Enroll("a1", core.RoleClient, "", 0)
	_ = fakeAgent(t, c.base, a1.Token, "2.0.2", false)

	var resp upgradeReply
	if code := c.do(http.MethodPost, "/api/version/upgrade", map[string]any{"nodeIds": []string{a1.ID}}, &resp); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(resp.Agents) != 1 || resp.Agents[0].OK {
		t.Fatalf("agents %+v", resp.Agents)
	}
	if len(resp.Upgrade.Targets) != 1 || resp.Upgrade.Targets[0].Phase != "failed" {
		t.Fatalf("report %+v", resp.Upgrade)
	}
	if !strings.Contains(resp.Upgrade.Targets[0].Message, "磁盘已满") {
		t.Fatalf("message lost: %+v", resp.Upgrade.Targets[0])
	}
}

// An agent that reports no semver version still has to be asked: hand-built
// binaries send a non-semver tag ("dev"), which the Master stores as empty, yet
// they do handle TypeUpdate. Only the ack decides whether it can upgrade.
func TestUpgradeUnknownVersionStillAsked(t *testing.T) {
	update.SetCurrent("2.0.2")
	defer update.SetCurrent("")
	s, c := newAPIFixture(t)
	releaseFixture(t, s, "2.0.3")

	a1, _ := s.Store().Enroll("a1", core.RoleClient, "", 0)
	cmds := fakeAgent(t, c.base, a1.Token, "dev", true)

	var resp upgradeReply
	if code := c.do(http.MethodPost, "/api/version/upgrade", map[string]any{"nodeIds": []string{a1.ID}}, &resp); code != 200 {
		t.Fatalf("status %d", code)
	}
	select {
	case <-cmds:
	case <-time.After(10 * time.Second):
		t.Fatal("agent with unknown version was never asked to update")
	}
	if len(resp.Agents) != 1 || !resp.Agents[0].OK {
		t.Fatalf("agents %+v", resp.Agents)
	}
}

// The browser must learn about an upgrade from the socket, not by polling.
func TestUpgradePushedOverUISocket(t *testing.T) {
	update.SetCurrent("2.0.2")
	defer update.SetCurrent("")
	s, c := newAPIFixture(t)
	releaseFixture(t, s, "2.0.3")
	stop := make(chan struct{})
	defer close(stop)
	go s.RunUI(stop)

	a1, _ := s.Store().Enroll("a1", core.RoleClient, "", 0)
	cmds := fakeAgent(t, c.base, a1.Token, "2.0.2", true)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ws := dialUI(t, ctx, c.base, c.token)
	for readUI(t, ctx, ws).Type != wire.TypeUIPresence {
		// drain the initial snapshot
	}

	var resp upgradeReply
	if code := c.do(http.MethodPost, "/api/version/upgrade", map[string]any{"nodeIds": []string{a1.ID}}, &resp); code != 200 {
		t.Fatalf("status %d", code)
	}
	select {
	case <-cmds:
	case <-time.After(10 * time.Second):
		t.Fatal("agent never received the update command")
	}

	f := readUntil(t, ctx, ws, wire.TypeUIUpgrade, func(f wire.Frame) bool {
		var r UpgradeReport
		return json.Unmarshal(f.Payload, &r) == nil && len(r.Targets) > 0
	})
	var rep UpgradeReport
	if err := json.Unmarshal(f.Payload, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Targets[0].Key != a1.ID || rep.Targets[0].Phase != "running" || rep.Targets[0].To != "2.0.3" {
		t.Fatalf("pushed report %+v", rep.Targets[0])
	}
}

// A Master that cannot read the release must say so instead of pretending it is
// already up to date — that is what makes the web button silently do nothing.
func TestUpgradeMasterWithoutReleaseInfo(t *testing.T) {
	update.SetCurrent("2.0.2")
	defer update.SetCurrent("")
	s, c := newAPIFixture(t)
	s.Updates().Fetch = func(context.Context) (*update.Release, error) { return nil, context.DeadlineExceeded }
	s.Updates().CheckNow()

	var resp upgradeReply
	if code := c.do(http.MethodPost, "/api/version/upgrade", map[string]any{"master": true}, &resp); code != 200 {
		t.Fatalf("status %d", code)
	}
	if resp.Master == nil || resp.Master.OK {
		t.Fatalf("master result %+v", resp.Master)
	}
	if !strings.Contains(resp.Master.Message, "无法获取版本信息") {
		t.Fatalf("unhelpful message %q", resp.Master.Message)
	}
}

// The report survives a Master restart, which is what lets a finished
// self-update be reported as done by the next process.
func TestUpgradeReportPersistsAcrossRestart(t *testing.T) {
	update.SetCurrent("2.0.2")
	defer update.SetCurrent("")
	dir := t.TempDir()
	s, c := newAPIFixtureAt(t, dir)
	releaseFixture(t, s, "2.0.3")

	a1, _ := s.Store().Enroll("a1", core.RoleClient, "", 0)
	_ = fakeAgent(t, c.base, a1.Token, "2.0.2", true)

	var resp upgradeReply
	if code := c.do(http.MethodPost, "/api/version/upgrade", map[string]any{"nodeIds": []string{a1.ID}}, &resp); code != 200 {
		t.Fatalf("status %d", code)
	}

	// Same data dir, fresh process.
	_, c2 := newAPIFixtureAt(t, dir)
	var v VersionView
	if code := c2.do(http.MethodGet, "/api/version", nil, &v); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(v.Upgrades.Targets) != 1 || v.Upgrades.Targets[0].Key != a1.ID || v.Upgrades.Targets[0].Phase != "running" {
		b, _ := json.Marshal(v.Upgrades)
		t.Fatalf("report after restart %s", b)
	}
}
