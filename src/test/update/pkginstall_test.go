package update_test

import (
	. "golang.zx2c4.com/wireguard/src/update"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestDownloadDirIsTmp keeps the layout rule from regressing: update packages
// must live in one dedicated directory under the system temp root, never next
// to the binary (which is /root for a root-run install).
func TestDownloadDirIsTmp(t *testing.T) {
	dir := DownloadDir()
	if !filepath.IsAbs(dir) {
		t.Fatalf("DownloadDir() = %q, want an absolute path", dir)
	}
	if !strings.HasSuffix(dir, "lasitan-cluster-update") {
		t.Fatalf("DownloadDir() = %q, want the lasitan-cluster-update suffix", dir)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatalf("DownloadDir() did not create %q: %v", dir, err)
	}
}

// TestInstallBinaryAcrossDirs covers the cross-filesystem case: the download
// sits in DownloadDir while the target lives elsewhere, so InstallBinary has to
// copy before renaming instead of moving the downloaded file.
func TestInstallBinaryAcrossDirs(t *testing.T) {
	src := filepath.Join(t.TempDir(), "lasitan-cluster-linux-amd64-9.9.9")
	if err := os.WriteFile(src, []byte("new-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "lasitan-cluster")
	if err := os.WriteFile(exe, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := InstallBinary(exe, src); err != nil {
		t.Fatalf("InstallBinary: %v", err)
	}
	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new-binary" {
		t.Fatalf("installed content = %q, want new-binary", got)
	}
	if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
		t.Errorf("staging file %s.new still present", exe)
	}
	if runtime.GOOS != "windows" {
		// Windows has no unix permission bits; chmod only toggles read-only there.
		if st, err := os.Stat(exe); err == nil && st.Mode().Perm()&0o100 == 0 {
			t.Errorf("%s is not executable: %v", exe, st.Mode())
		}
	}
}
