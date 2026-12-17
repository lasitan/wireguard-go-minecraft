package updatefeed_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/src/master/updatefeed"
	"golang.zx2c4.com/wireguard/src/update"
)

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// assetServer counts how often a package body is requested, so a shared
// download is observable.
type assetServer struct {
	body  []byte
	hits  atomic.Int32
	delay time.Duration
}

func (a *assetServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.hits.Add(1)
		if a.delay > 0 {
			time.Sleep(a.delay)
		}
		_, _ = w.Write(a.body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func releaseFor(srvURL, name string, body []byte) (*update.Release, update.Asset) {
	a := update.Asset{Name: name, URL: srvURL + "/" + name, Size: int64(len(body)), SHA256: sha(body)}
	return &update.Release{Tag: "v9.9.9", Version: "9.9.9", Assets: []update.Asset{a}}, a
}

// A fleet upgrade must cost a single download even when every agent asks at the
// same moment.
func TestEnsureDownloadsOnce(t *testing.T) {
	body := []byte("package-body")
	a := &assetServer{body: body, delay: 80 * time.Millisecond}
	srv := a.start(t)
	rel, asset := releaseFor(srv.URL, "pkg", body)
	_ = rel

	svc := updatefeed.New(t.TempDir())
	var wg sync.WaitGroup
	paths := make([]string, 8)
	errs := make([]error, 8)
	for i := range paths {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			paths[i], errs[i] = svc.Ensure(context.Background(), asset)
		}(i)
	}
	wg.Wait()
	for i := range paths {
		if errs[i] != nil {
			t.Fatalf("goroutine %d: %v", i, errs[i])
		}
		if paths[i] != paths[0] {
			t.Fatalf("different paths: %q vs %q", paths[i], paths[0])
		}
	}
	if got := a.hits.Load(); got != 1 {
		t.Fatalf("downloads %d, want 1", got)
	}
	if b, _ := os.ReadFile(paths[0]); string(b) != string(body) {
		t.Fatalf("cached content %q", b)
	}
}

func TestServeRequiresTicket(t *testing.T) {
	body := []byte("serve-body")
	a := &assetServer{body: body}
	srv := a.start(t)
	rel, asset := releaseFor(srv.URL, "pkg", body)

	svc := updatefeed.New(t.TempDir())
	base := "/api/agent/update/pkg"

	h := httptest.NewRecorder()
	svc.ServeHTTP(h, httptest.NewRequest(http.MethodGet, base+"?t=missing&name=pkg", nil))
	if h.Code != http.StatusForbidden {
		t.Fatalf("bad ticket status %d", h.Code)
	}

	id := svc.Issue(rel, 1)
	if id == "" {
		t.Fatal("no ticket issued")
	}
	h = httptest.NewRecorder()
	svc.ServeHTTP(h, httptest.NewRequest(http.MethodGet, base+"?t="+id+"&name="+asset.Name, nil))
	if h.Code != http.StatusOK || h.Body.String() != string(body) {
		t.Fatalf("status %d body %q", h.Code, h.Body.String())
	}

	// An asset outside the ticketed release is refused, so a ticket can never
	// be widened into a general download proxy.
	h = httptest.NewRecorder()
	svc.ServeHTTP(h, httptest.NewRequest(http.MethodGet, base+"?t="+id+"&name=other.deb", nil))
	if h.Code != http.StatusForbidden {
		t.Fatalf("foreign asset status %d", h.Code)
	}
}

func TestServeRejectsNonGet(t *testing.T) {
	svc := updatefeed.New(t.TempDir())
	h := httptest.NewRecorder()
	svc.ServeHTTP(h, httptest.NewRequest(http.MethodPost, "/api/agent/update/pkg?t=x&name=y", nil))
	if h.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status %d", h.Code)
	}
}

// The package is removed as soon as every expected agent fetched it, and kept
// while somebody is still missing.
func TestSweepRemovesPackageAfterFleetFetch(t *testing.T) {
	body := []byte("sweep-body")
	a := &assetServer{body: body}
	srv := a.start(t)
	rel, asset := releaseFor(srv.URL, "pkg", body)

	dir := t.TempDir()
	svc := updatefeed.New(dir)
	id := svc.Issue(rel, 2)
	path, err := svc.Ensure(context.Background(), asset)
	if err != nil {
		t.Fatal(err)
	}

	serve := func() {
		h := httptest.NewRecorder()
		svc.ServeHTTP(h, httptest.NewRequest(http.MethodGet, "/api/agent/update/pkg?t="+id+"&name="+asset.Name, nil))
		if h.Code != http.StatusOK {
			t.Fatalf("serve status %d", h.Code)
		}
	}

	serve() // first of two machines
	if removed := svc.Sweep(time.Now().Add(5 * time.Minute)); len(removed) != 0 {
		t.Fatalf("removed while a machine still needs it: %v", removed)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("package gone too early: %v", err)
	}

	serve() // second machine
	if removed := svc.Sweep(time.Now().Add(5 * time.Minute)); len(removed) != 1 {
		t.Fatalf("removed %v, want the package", removed)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("package still on disk: %v", err)
	}
}

// An agent that never comes back must not pin the package forever.
func TestSweepDropsIdlePackage(t *testing.T) {
	body := []byte("idle-body")
	a := &assetServer{body: body}
	srv := a.start(t)
	rel, asset := releaseFor(srv.URL, "pkg", body)

	svc := updatefeed.New(t.TempDir())
	svc.Issue(rel, 3)
	path, err := svc.Ensure(context.Background(), asset)
	if err != nil {
		t.Fatal(err)
	}
	if removed := svc.Sweep(time.Now().Add(time.Minute)); len(removed) != 0 {
		t.Fatalf("removed too early: %v", removed)
	}
	if removed := svc.Sweep(time.Now().Add(40 * time.Minute)); len(removed) != 1 {
		t.Fatalf("idle package kept: %v", removed)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("package still on disk")
	}
}

// Packages from a previous run cannot be served any more (their tickets are
// gone), so startup prunes them.
func TestPruneClearsLeftovers(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "old.pkg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := updatefeed.New(dir)
	svc.Prune()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("leftovers %v", entries)
	}
}

// The Master's own upgrade installs from LocalPackages, so it must hand back a
// usable file for this host.
func TestLocalPackages(t *testing.T) {
	body := []byte("self-update-body")
	a := &assetServer{body: body}
	srv := a.start(t)

	name, err := update.BinaryAssetName("9.9.9")
	if err != nil {
		t.Skipf("no binary asset for this host: %v", err)
	}
	rel, _ := releaseFor(srv.URL, name, body)

	svc := updatefeed.New(t.TempDir())
	paths, err := svc.LocalPackages(context.Background(), rel)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no package")
	}
	f, err := os.Open(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, _ := io.ReadAll(f)
	if string(got) != string(body) {
		t.Fatalf("content %q", got)
	}
}
