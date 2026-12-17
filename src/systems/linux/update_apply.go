//go:build linux

package linux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"golang.zx2c4.com/wireguard/src/update"
)

const dpkgList = "/var/lib/dpkg/info/lasitan-cluster.list"

func applyUpdate(ctx context.Context, rel *update.Release, exe string) error {
	// Both branches download into /tmp (see update.DownloadDir); packages must
	// not land next to the binary, which is /root for a root-run install.
	dir := update.DownloadDir()
	if dpkgManaged(exe) {
		name, err := update.DebAssetName(rel.Version)
		if err != nil {
			return err
		}
		deb, err := update.DownloadAsset(ctx, rel, name, dir)
		if err != nil {
			return err
		}
		defer os.Remove(deb)
		// postinst restarts lasitan-cluster@* and the master unit. The package
		// must stay until dpkg finishes reading it, so the delete comes after.
		cmd := exec.CommandContext(ctx, "dpkg", "-i", deb)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("dpkg -i: %w", err)
		}
		if err := os.Remove(deb); err == nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: 已删除安装包 %s\n", deb)
		}
		return nil
	}

	name, err := update.BinaryAssetName(rel.Version)
	if err != nil {
		return err
	}
	tmp, err := update.DownloadAsset(ctx, rel, name, dir)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := update.InstallBinary(exe, tmp); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "lasitan-cluster: 已替换 %s\n", exe)
	restartActiveUnits()
	return nil
}

func dpkgManaged(exe string) bool {
	if exe != "/usr/bin/lasitan-cluster" {
		return false
	}
	_, err := os.Stat(dpkgList)
	return err == nil
}

func restartActiveUnits() {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return
	}
	out, err := exec.Command("systemctl", "list-units", "--type=service", "--state=active",
		"--no-legend", "--plain", "lasitan-cluster@*", "lasitan-cluster-master.service").Output()
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if err := runSystemctl("restart", f[0]); err != nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: %v\n", err)
			continue
		}
		fmt.Fprintf(os.Stderr, "lasitan-cluster: 已重启 %s\n", f[0])
	}
}
