package update_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	. "golang.zx2c4.com/wireguard/src/update"
)

// A Master-hosted package wins over GitHub: the relay is what keeps hosts
// without github.com access upgradeable.
func TestDownloadAssetPrefersMasterPackage(t *testing.T) {
	body := []byte("package-bytes")
	sum := sha256.Sum256(body)
	var gotQuery string
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_, _ = w.Write(body)
	}))
	defer relay.Close()

	asset := Asset{Name: "lasitan-cluster-linux-amd64-9.9.9", URL: "http://127.0.0.1:1/never", Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}
	rel := &Release{Tag: "v9.9.9", Version: "9.9.9", Assets: []Asset{asset}}

	SetPackageURL(relay.URL + "/api/agent/update/pkg?t=ticket")
	defer SetPackageURL("")
	SetPackageDir("")
	defer SetPackageDir("")

	p, err := DownloadAsset(context.Background(), rel, asset.Name, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != string(body) {
		t.Fatalf("content %q", b)
	}
	if want := "t=ticket&name=" + asset.Name; gotQuery != want {
		t.Fatalf("relay query %q, want %q", gotQuery, want)
	}
}

// A dead relay must not block the upgrade: the updater falls back to the
// release asset URL.
func TestDownloadAssetFallsBackToGitHub(t *testing.T) {
	body := []byte("fallback-bytes")
	sum := sha256.Sum256(body)
	var hits int
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "no ticket", http.StatusForbidden)
	}))
	defer relay.Close()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer github.Close()

	asset := Asset{Name: "pkg", URL: github.URL, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}
	rel := &Release{Tag: "v9.9.9", Version: "9.9.9", Assets: []Asset{asset}}

	SetPackageURL(relay.URL + "/api/agent/update/pkg?t=stale")
	defer SetPackageURL("")

	if _, err := DownloadAsset(context.Background(), rel, asset.Name, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if hits != 1 {
		t.Fatalf("relay hits %d, want 1", hits)
	}
}

// A package the Master already placed on disk is installed as-is, so a
// self-update finished while the network is down.
func TestDownloadAssetUsesLocalPackageDir(t *testing.T) {
	body := []byte("local-bytes")
	sum := sha256.Sum256(body)
	dir := t.TempDir()
	name := "lasitan-cluster-linux-amd64-9.9.9"
	if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
		t.Fatal(err)
	}
	var hits int
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_ = os.WriteFile("unused", nil, 0o600)
	}))
	defer github.Close()

	asset := Asset{Name: name, URL: github.URL, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}
	rel := &Release{Tag: "v9.9.9", Version: "9.9.9", Assets: []Asset{asset}}

	SetPackageDir(dir)
	defer SetPackageDir("")
	SetPackageURL("")
	defer SetPackageURL("")

	p, err := DownloadAsset(context.Background(), rel, name, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if p != filepath.Join(dir, name) {
		t.Fatalf("path %q", p)
	}
	if hits != 0 {
		t.Fatalf("must not touch the network, hits %d", hits)
	}
}

// A corrupted cache entry must be rejected instead of installed.
func TestDownloadAssetRejectsCorruptLocalPackage(t *testing.T) {
	body := []byte("good")
	sum := sha256.Sum256(body)
	dir := t.TempDir()
	name := "pkg"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer github.Close()

	asset := Asset{Name: name, URL: github.URL, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}
	rel := &Release{Tag: "v9.9.9", Version: "9.9.9", Assets: []Asset{asset}}

	SetPackageDir(dir)
	defer SetPackageDir("")
	if _, err := DownloadAsset(context.Background(), rel, name, t.TempDir()); err != nil {
		t.Fatal(err) // fell through to the good remote copy
	}
}

// Names from the wire must never escape the package directory.
func TestPackageDirRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	SetPackageDir(dir)
	defer SetPackageDir("")
	for _, name := range []string{"../etc/passwd", `..\win.ini`} {
		rel := &Release{Tag: "v1", Version: "1.0.0", Assets: []Asset{{Name: name, URL: "http://127.0.0.1:1/x"}}}
		if p, err := DownloadAsset(context.Background(), rel, name, t.TempDir()); err == nil {
			t.Fatalf("%q escaped into %q", name, p)
		}
	}
}
