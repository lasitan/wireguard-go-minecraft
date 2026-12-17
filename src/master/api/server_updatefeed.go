package api

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"golang.zx2c4.com/wireguard/src/master/updatefeed"
)

var errNoPackage = errors.New("没有可用的安装包")

// handleAgentUpdatePkg serves the Master's copy of a release package to agents
// (GET /api/agent/update/pkg?t=<ticket>&name=<asset>). The ticket comes from the
// upgrade command over the control channel, so no agent token travels in the
// URL of a detached updater.
func (s *Server) handleAgentUpdatePkg(w http.ResponseWriter, r *http.Request) {
	s.pkgs.ServeHTTP(w, r)
}

// copyFile puts a cached package where the detached updater expects it: the
// temp-based download directory, which is emptied after a successful install.
func copyFile(src, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, filepath.Base(src))
	// A copy from an earlier attempt is over a minute old and about to be
	// replaced anyway; anything newer is left alone to avoid partial files.
	if fi, err := os.Stat(dst); err == nil && fi.Size() == st.Size() && time.Since(fi.ModTime()) < time.Minute {
		return nil
	}
	out, err := os.OpenFile(dst+".part", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst + ".part")
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst + ".part")
		return err
	}
	return os.Rename(dst+".part", dst)
}

// newPackageFeed roots the package cache under the Master data directory so a
// restart can clean it up (tickets do not survive a restart).
func newPackageFeed(dataDir string) *updatefeed.Service {
	return updatefeed.New(filepath.Join(dataDir, "update-packages"))
}
