package update

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// pkgSource is the Master-hosted package base URL (--pkg-url). The updater
// process exists for exactly one upgrade, so a package-level value is enough;
// it is atomic only so concurrent reads stay race-free under -race.
var pkgSource atomic.Pointer[string]

// SetPackageURL points downloads at the Master's package relay instead of
// GitHub. base may already carry a ticket query (…?t=xxx); the asset name is
// appended. An empty base restores plain GitHub downloads.
func SetPackageURL(base string) {
	base = strings.TrimSpace(base)
	if base == "" {
		pkgSource.Store(nil)
		return
	}
	pkgSource.Store(&base)
}

// PackageURL reports the configured Master package base URL ("" = GitHub).
func PackageURL() string {
	if p := pkgSource.Load(); p != nil {
		return *p
	}
	return ""
}

// packageURLFor builds the download URL of one asset on the Master.
func packageURLFor(name string) string {
	base := PackageURL()
	if base == "" || name == "" {
		return ""
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + "name=" + url.QueryEscape(name)
}

// pkgDir holds packages the Master already downloaded for this host (--pkg-dir):
// the updater installs straight from there, so its own restart cannot depend on
// the network at all.
var pkgDir atomic.Pointer[string]

// SetPackageDir makes DownloadAsset install from local files in dir.
func SetPackageDir(dir string) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		pkgDir.Store(nil)
		return
	}
	pkgDir.Store(&dir)
}

// PackageDir reports the local package directory ("" = download).
func PackageDir() string {
	if p := pkgDir.Load(); p != nil {
		return *p
	}
	return ""
}

// packageFile returns dir/name when that file exists.
func packageFile(name string) string {
	dir := PackageDir()
	if dir == "" || name == "" || strings.ContainsAny(name, `/\`) {
		return ""
	}
	path := filepath.Join(dir, name)
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return ""
	}
	return path
}
