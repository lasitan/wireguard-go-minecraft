package agent

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/src/core"
)

// nginxManager owns the managed nginx instance on this mother card. Master
// renders the config; this side only installs, writes, validates, reloads and
// reports. Every failure is surfaced through core.NginxStatus instead of
// failing the tunnel apply — a broken nginx site must not take WireGuard down.
type nginxManager struct {
	mu     sync.Mutex
	status core.NginxStatus
	hash   string
}

func newNginxManager() *nginxManager {
	return &nginxManager{}
}

// snapshot returns the last known status.
func (m *nginxManager) snapshot() core.NginxStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// reconcile brings the on-disk config in line with the desired spec.
func (m *nginxManager) reconcile(d *core.DesiredNginx) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()

	if d == nil {
		return nil
	}
	installed, version := probeNginx()
	if !d.Enabled {
		err := m.teardownLocked(installed, version)
		m.status.UpdatedAt = now
		return err
	}
	// Certificates first: auto-TLS sites cannot pass `nginx -t` without them.
	// This also renews on every sync once a certificate enters its window.
	var certs []core.NginxCertReport
	certChanged := false
	if len(d.AcmeDomains) > 0 {
		certs, certChanged = newAcmeIssuer(d.Acme).ensure(d.AcmeDomains, d.Acme != nil && d.Acme.Enabled)
	}
	if !installed {
		if err := installNginx(); err != nil {
			m.status = core.NginxStatus{Installed: false, Error: "install: " + err.Error(), UpdatedAt: now}
			return err
		}
		installed, version = probeNginx()
		if !installed {
			err := fmt.Errorf("nginx still missing after install")
			m.status = core.NginxStatus{Error: err.Error(), UpdatedAt: now}
			return err
		}
	}
	running := pidRunning()
	if d.Hash != "" && d.Hash == m.hash && running && !certChanged {
		m.status = core.NginxStatus{Installed: true, Version: version, Running: true, Managed: true, AppliedHash: d.Hash, Certs: certs, UpdatedAt: now}
		return nil
	}

	if err := m.writeTree(d); err != nil {
		m.status = core.NginxStatus{Installed: installed, Version: version, Running: running, Managed: true, AppliedHash: m.hash, Certs: certs, Error: err.Error(), UpdatedAt: now}
		return err
	}
	if err := reloadOrStart(running); err != nil {
		m.status = core.NginxStatus{Installed: installed, Version: version, Running: pidRunning(), Managed: true, AppliedHash: m.hash, Certs: certs, Error: err.Error(), UpdatedAt: now}
		return err
	}
	m.hash = d.Hash
	m.status = core.NginxStatus{Installed: true, Version: version, Running: true, Managed: true, AppliedHash: d.Hash, Certs: certs, UpdatedAt: now}
	fmt.Fprintf(os.Stderr, "lasitan-cluster: nginx reconciled (%d files, hash %s)\n", len(d.Files), d.Hash)
	return nil
}

// teardownLocked stops our instance and removes generated sites, keeping a
// backup so an admin who flips the switch back can be restored.
func (m *nginxManager) teardownLocked(installed bool, version string) error {
	if !installed {
		return nil
	}
	ours := fileExists(core.NginxConf)
	if ours {
		_ = runNginx("-s", "stop")
	}
	if _, err := os.Stat(core.NginxDir); err == nil {
		bak := core.NginxDir + ".disabled"
		_ = os.RemoveAll(bak)
		if err := os.Rename(core.NginxDir, bak); err != nil {
			m.status = core.NginxStatus{Installed: installed, Version: version, Running: pidRunning(), Managed: false, Error: err.Error()}
			return err
		}
	}
	m.hash = ""
	m.status = core.NginxStatus{Installed: installed, Version: version, Running: false, Managed: false}
	return nil
}

// writeTree writes the rendered files through a temp dir and swaps it in, so a
// failed validation can be rolled back to the previous live tree.
func (m *nginxManager) writeTree(d *core.DesiredNginx) error {
	tmp := core.NginxDir + ".new"
	bak := core.NginxDir + ".bak"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(tmp, "sites"), 0750); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(tmp, "certs"), 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(core.NginxLogDir, 0750); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(tmp, "acme", ".well-known", "acme-challenge"), 0755); err != nil {
		return err
	}
	for path, body := range d.Files {
		rel, ok := strings.CutPrefix(path, core.NginxDir+"/")
		if !ok {
			return fmt.Errorf("refusing to write outside %s: %s", core.NginxDir, path)
		}
		full := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0750); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(body), 0640); err != nil {
			return err
		}
	}
	for _, c := range d.Certs {
		if err := os.WriteFile(filepath.Join(tmp, "certs", safeName(c.ID)+".crt"), []byte(c.CertPEM), 0640); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(tmp, "certs", safeName(c.ID)+".key"), []byte(c.KeyPEM), 0600); err != nil {
			return err
		}
	}
	// ACME certificates are issued on this card, not shipped by Master; keep
	// them (and their private keys) across a tree rewrite.
	if err := copyAcmeCerts(tmp); err != nil {
		return err
	}
	_ = os.RemoveAll(bak)
	if fileExists(core.NginxDir) {
		if err := os.Rename(core.NginxDir, bak); err != nil {
			return err
		}
	}
	prevHash := m.hash
	if err := os.Rename(tmp, core.NginxDir); err != nil {
		_ = os.Rename(bak, core.NginxDir)
		return err
	}
	// Validate here; on failure restore the backup tree.
	if err := testConfig(); err != nil {
		_ = os.RemoveAll(core.NginxDir)
		if fileExists(bak) {
			_ = os.Rename(bak, core.NginxDir)
		}
		m.hash = prevHash
		return err
	}
	return nil
}

func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		}
	}
	out := b.String()
	if out == "" {
		out = "cert"
	}
	return out
}

// probeNginx reports whether an nginx binary exists and its version.
func probeNginx() (bool, string) {
	out, err := exec.Command("nginx", "-v").CombinedOutput()
	// nginx -v writes to stderr and exits 0 when present.
	text := strings.TrimSpace(string(out))
	if err != nil && text == "" {
		return false, ""
	}
	ver := ""
	if i := strings.Index(text, "nginx/"); i >= 0 {
		ver = strings.TrimSpace(text[i+len("nginx/"):])
		if j := strings.IndexAny(ver, " \n"); j >= 0 {
			ver = ver[:j]
		}
	}
	return true, ver
}

func installNginx() error {
	type installer struct {
		bin  string
		args []string
	}
	candidates := []installer{
		{"apt-get", []string{"-o", "Dpkg::Options::=--force-confold", "install", "-y", "nginx"}},
		{"dnf", []string{"install", "-y", "nginx"}},
		{"yum", []string{"install", "-y", "nginx"}},
		{"apk", []string{"add", "nginx"}},
		{"zypper", []string{"--non-interactive", "install", "nginx"}},
	}
	for _, c := range candidates {
		path, err := exec.LookPath(c.bin)
		if err != nil {
			continue
		}
		args := c.args
		fmt.Fprintf(os.Stderr, "lasitan-cluster: installing nginx via %s\n", path)
		cmd := exec.Command(path, args...)
		cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
		var buf bytes.Buffer
		cmd.Stdout, cmd.Stderr = &buf, &buf
		if err := cmd.Start(); err != nil {
			return err
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				return fmt.Errorf("%s: %v (%s)", c.bin, err, lastLine(buf.String()))
			}
			return nil
		case <-time.After(3 * time.Minute):
			_ = cmd.Process.Kill()
			return fmt.Errorf("%s timed out", c.bin)
		}
	}
	return fmt.Errorf("no supported package manager found (apt/dnf/yum/apk/zypper)")
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func testConfig() error {
	out, err := exec.Command("nginx", "-t", "-c", core.NginxConf).CombinedOutput()
	if err != nil {
		return fmt.Errorf("nginx -t: %v: %s", err, lastLine(string(out)))
	}
	return nil
}

func reloadOrStart(running bool) error {
	arg := "-s"
	if !running {
		// Plain start: nginx forks into the background using our pid file.
		out, err := exec.Command("nginx", "-c", core.NginxConf).CombinedOutput()
		if err != nil {
			return fmt.Errorf("nginx start: %v: %s", err, lastLine(string(out)))
		}
		time.Sleep(150 * time.Millisecond)
		if !pidRunning() {
			return fmt.Errorf("nginx start: process not running after start")
		}
		return nil
	}
	out, err := exec.Command("nginx", arg, "reload", "-c", core.NginxConf).CombinedOutput()
	if err != nil {
		return fmt.Errorf("nginx reload: %v: %s", err, lastLine(string(out)))
	}
	return nil
}

func runNginx(args ...string) error {
	return exec.Command("nginx", args...).Run()
}

// probeNginxStatus reports the machine's current nginx state without touching
// the config. Sent on connect so Master can show which mothers already have it.
func probeNginxStatus() core.NginxStatus {
	installed, version := probeNginx()
	return core.NginxStatus{
		Installed: installed,
		Version:   version,
		Running:   pidRunning(),
		Managed:   fileExists(core.NginxConf),
		Certs:     diskAcmeCerts(),
		UpdatedAt: time.Now().UTC(),
	}
}

// diskAcmeCerts lists the ACME certificates already on this card. Sent on
// connect so Master's certificate library repopulates without waiting for a
// config push.
func diskAcmeCerts() []core.NginxCertReport {
	dir := filepath.Join(core.NginxCertsDir, "acme")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []core.NginxCertReport
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".crt") {
			continue
		}
		base := strings.TrimSuffix(name, ".crt")
		certPEM, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		rep := core.NginxCertReport{CertPEM: string(certPEM), Domains: []string{base}}
		if keyPEM, err := os.ReadFile(filepath.Join(dir, base+".key")); err == nil {
			rep.KeyPEM = string(keyPEM)
		}
		if block, _ := pem.Decode(certPEM); block != nil {
			if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
				rep.NotAfter = cert.NotAfter.UTC()
				if len(cert.DNSNames) > 0 {
					rep.Domains = cert.DNSNames
				}
			}
		}
		out = append(out, rep)
	}
	return out
}

// pidRunning reads our pid file and checks the process is alive.
func pidRunning() bool {
	b, err := os.ReadFile(core.NginxPID)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return false
	}
	return processAlive(pid)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
