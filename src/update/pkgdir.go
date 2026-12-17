package update

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// downloadSubdir is the single directory that holds in-flight update
// artifacts. It used to be the directory of the running binary (the caller
// passed filepath.Dir(exe), which is /root for a root-run binary installed
// there) plus a bare CreateTemp in the system temp root, so packages were
// scattered and never cleaned up.
const downloadSubdir = "lasitan-cluster-update"

// staleDownloadAge bounds CleanupDownloads. A package younger than this may
// still be in use: dpkg restarts the service from postinst, which re-enters
// startup cleanup while dpkg is still reading its own archive.
const staleDownloadAge = 10 * time.Minute

// downloadDirPath is the download location without touching the filesystem, so
// a plain `--version` run does not create it.
func downloadDirPath() string {
	return filepath.Join(tempBase(), downloadSubdir)
}

// DownloadDir is where every update artifact is downloaded, creating it when
// missing. It falls back to the system temp root when the preferred path is
// unusable so an odd layout cannot block an upgrade.
func DownloadDir() string {
	dir := downloadDirPath()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tempBase()
	}
	return dir
}

// CleanupDownloads deletes artifacts an interrupted updater left behind. The
// process that performs an upgrade removes its own package as soon as the
// install finishes, so anything still here at startup is garbage.
func CleanupDownloads() {
	dir := downloadDirPath()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < staleDownloadAge {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if os.Remove(path) == nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: 已清理上次升级残留的安装包 %s\n", path)
		}
	}
}
