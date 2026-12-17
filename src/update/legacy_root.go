package update

import (
	"fmt"
	"os"
	"path/filepath"
)

// -----------------------------------------------------------------------------
// 本版本专用：一次性清理 /root 下遗留的更新包。
//
// 2.17.0 之前，独立二进制升级把包下载到 filepath.Dir(exe)，root 手工部署时
// 可执行文件就在 /root，于是 /root 里堆下了 .lasitan-update-*、lasitan-cluster_*.deb
// 这类残留。现在下载统一走 DownloadDir()（/tmp），这里只负责把历史残留扫掉一次。
//
// 【下个版本 2.18.0 请整段删除本文件】，并同步删除 src/main.go 里的
// update.CleanupLegacyRoot() 调用。这段代码只为一个版本存在，不要在此加功能。
// -----------------------------------------------------------------------------

// legacyRootDir is the directory that needs the one-time sweep.
const legacyRootDir = "/root"

// legacyRootPatterns are update artifacts left by the old download layout.
// Installed binaries are never matched: only temporary downloads and their
// staging copies are.
var legacyRootPatterns = []string{
	".lasitan-update-*",          // Download() 的临时文件
	"lasitan-cluster_*.deb",      // deb 资产（lasitan-cluster_2.16.0-1_amd64.deb）
	"lasitan-cluster-*.deb",      // 手工重命名的 deb
	"lasitan-cluster-linux-*",    // 独立二进制资产
	"lasitan-cluster-windows10-*",
	"lasitan-cluster.new",        // InstallBinary 的暂存文件
	"lasitan-cluster.old",        // ReplaceExecutable 留在旧目录的副本
}

// CleanupLegacyRoot removes update leftovers from /root. Installed binaries
// never match the patterns below, so the running image is untouched, and once
// the directory is clean the call does nothing.
func CleanupLegacyRoot() {
	entries, err := os.ReadDir(legacyRootDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !legacyRootMatch(e.Name()) {
			continue
		}
		path := filepath.Join(legacyRootDir, e.Name())
		if os.Remove(path) == nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: 已清除 /root 下遗留的更新包 %s\n", path)
		}
	}
}

func legacyRootMatch(name string) bool {
	for _, pat := range legacyRootPatterns {
		if ok, err := filepath.Match(pat, name); err == nil && ok {
			return true
		}
	}
	return false
}