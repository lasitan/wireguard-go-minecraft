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
	// Adoption state. adoptedFrom is the distro/hand-written config directory
	// this card already had; imported lists the vhost files copied out of it and
	// importSig signatures them, so a change on the machine forces a rewrite even
	// when Master's hash is unchanged.
	adoptedFrom      string
	imported         []core.NginxImportedSite
	importSig        string
	appliedImportSig string
	importError      string
	// siteError names managed sites whose generated file had to be taken out
	// because nginx refused it (unknown directive on an old build, unusable
	// upstream, bad regex). The rest of the config stays live.
	siteError string
	// masterURL / masterKey let ACME publish its validation TXT to Master when
	// the delegation zone is served by Master's built-in DNS. masterKey is read
	// through a getter because the process starts with the enroll token and only
	// learns its node token once enrollment finishes; a card that captured the
	// enroll token here would publish TXT as a stranger and get 401 from Master.
	masterURL string
	masterKey func() string
}

func newNginxManager(masterURL string, masterKey func() string) *nginxManager {
	if masterKey == nil {
		masterKey = func() string { return "" }
	}
	return &nginxManager{masterURL: masterURL, masterKey: masterKey}
}

// snapshot returns the last known status.
func (m *nginxManager) snapshot() core.NginxStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// publish stores st with the adoption fields filled in, so every branch reports
// them without repeating four lines.
func (m *nginxManager) publish(st core.NginxStatus) {
	st.AdoptedFrom = m.adoptedFrom
	st.Imported = m.imported
	st.ImportError = m.importError
	st.SiteError = m.siteError
	m.status = st
}

// adoptLocked makes room for our instance on a card that already runs nginx:
// copy its vhosts, then stop its service so the ports are free. Safe to call on
// every reconcile — the copy is signature-guarded and a stopped nginx is a no-op.
// deleted names the adopted sources the operator removed in the panel.
func (m *nginxManager) adoptLocked(deleted []string) error {
	if m.adoptedFrom == "" {
		if root, ok := detectForeignConfig(); ok {
			m.adoptedFrom = root
		} else if root, ok := readAdoptMarker(core.NginxDir); ok {
			m.adoptedFrom = root
		}
	}
	if m.adoptedFrom == "" {
		return nil
	}
	if !fileExists(nginxAdoptMarker) {
		_ = os.MkdirAll(core.NginxDir, 0750)
		_ = os.WriteFile(nginxAdoptMarker, []byte(m.adoptedFrom+"\n"), 0640)
	}
	if sites, sig, err := importForeignSites(m.adoptedFrom, deleted); err != nil {
		m.importError = "读取原有配置失败: " + err.Error()
	} else {
		if sig != m.importSig {
			m.importError = ""
		}
		m.imported = sites
		m.importSig = sig
	}
	// Our instance owns these ports now; if the distro service is still up (it
	// autostarts on boot) it would fight for them and our reload would fail.
	if err := stopForeignNginx(m.adoptedFrom); err != nil && !pidRunning() {
		return fmt.Errorf("接管原有 nginx 失败: %w", err)
	}
	return nil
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
	// Every step below (package install, writing /etc/lasitan, importing the
	// machine's own config, binding :80, chowning temp dirs) needs root. Fail once
	// with that cause instead of letting apt and nginx each report a symptom.
	if err := ensurePrivilege(); err != nil {
		m.publish(core.NginxStatus{Installed: installed, Version: version, Running: pidRunning(), Error: err.Error(), UpdatedAt: now})
		return err
	}
	// Adopt whatever nginx this card already had before touching anything: it
	// owns the ports we are about to bind and the sites the operator serves.
	if err := m.adoptLocked(d.ImportDeleted); err != nil {
		m.publish(core.NginxStatus{Installed: installed, Version: version, Running: pidRunning(), Error: err.Error(), UpdatedAt: now})
		return err
	}
	// Certificates first: auto-TLS sites cannot pass `nginx -t` without them.
	// This also renews on every sync once a certificate enters its window.
	var certs []core.NginxCertReport
	certChanged := false
	if len(d.AcmeDomains) > 0 {
		certs, certChanged = newAcmeIssuer(d.Acme, m.masterURL, m.masterKey()).ensure(d.AcmeDomains, d.Acme != nil && d.Acme.Enabled)
	}
	if !installed {
		if err := installNginx(); err != nil {
			m.publish(core.NginxStatus{Installed: false, Error: "install: " + err.Error(), UpdatedAt: now})
			return err
		}
		installed, version = probeNginx()
		if !installed {
			err := fmt.Errorf("nginx still missing after install")
			m.publish(core.NginxStatus{Error: err.Error(), UpdatedAt: now})
			return err
		}
	}
	running := pidRunning()
	if d.Hash != "" && d.Hash == m.hash && running && !certChanged && m.importSig == m.appliedImportSig {
		m.publish(core.NginxStatus{Installed: true, Version: version, Running: true, Managed: true, AppliedHash: d.Hash, Certs: certs, UpdatedAt: now})
		return nil
	}

	if err := m.writeTree(d); err != nil {
		m.publish(core.NginxStatus{Installed: installed, Version: version, Running: running, Managed: true, AppliedHash: m.hash, Certs: certs, Error: err.Error(), UpdatedAt: now})
		return err
	}
	if err := reloadOrStart(running); err != nil {
		m.publish(core.NginxStatus{Installed: installed, Version: version, Running: pidRunning(), Managed: true, AppliedHash: m.hash, Certs: certs, Error: err.Error(), UpdatedAt: now})
		return err
	}
	m.hash = d.Hash
	m.appliedImportSig = m.importSig
	m.publish(core.NginxStatus{Installed: true, Version: version, Running: true, Managed: true, AppliedHash: d.Hash, Certs: certs, UpdatedAt: now})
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
		_ = runNginx("-s", "stop", "-c", core.NginxConf)
	}
	adopted, hadAdopted := readAdoptMarker(core.NginxDir)
	if _, err := os.Stat(core.NginxDir); err == nil {
		bak := core.NginxDir + ".disabled"
		_ = os.RemoveAll(bak)
		if err := os.Rename(core.NginxDir, bak); err != nil {
			m.publish(core.NginxStatus{Installed: installed, Version: version, Running: pidRunning(), Managed: false, Error: err.Error()})
			return err
		}
	}
	m.hash = ""
	m.imported = nil
	m.importSig = ""
	m.appliedImportSig = ""
	m.importError = ""
	m.siteError = ""
	// The card had its own nginx before us: give the ports back, otherwise
	// turning management off silently leaves the machine with no web server.
	if hadAdopted && adopted != "" {
		go startForeignNginx(adopted)
	}
	m.publish(core.NginxStatus{Installed: installed, Version: version, Running: false, Managed: false})
	return nil
}

// writeTree writes the rendered files through a temp dir and swaps it in, so a
// failed validation can be rolled back to the previous live tree.
func (m *nginxManager) writeTree(d *core.DesiredNginx) error {
	tmp := core.NginxDir + ".new"
	bak := core.NginxDir + ".bak"
	// A fresh tree is about to be validated; any previous site rejection is
	// re-derived from this round instead of lingering.
	m.siteError = ""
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
	// Temp paths referenced by the generated main config (and inherited by every
	// site that does not override them) must exist before `nginx -t` runs.
	for _, sub := range []string{"client_body", "proxy", "fastcgi", "uwsgi", "scgi"} {
		if err := os.MkdirAll(filepath.Join(tmp, "tmp", sub), 0750); err != nil {
			return err
		}
	}
	for path, body := range d.Files {
		rel, ok := strings.CutPrefix(path, core.NginxDir+"/")
		if !ok {
			return fmt.Errorf("refusing to write outside %s: %s", core.NginxDir, path)
		}
		if path == core.NginxConf {
			// Root-only `user` line when this host cannot chown temp dirs to the
			// distro worker user (see workerDirective).
			body = injectWorkerUser(body, workerDirective())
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
		if err := os.WriteFile(filepath.Join(tmp, "certs", core.NginxFileName(c.ID, 64)+".crt"), []byte(c.CertPEM), 0640); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(tmp, "certs", core.NginxFileName(c.ID, 64)+".key"), []byte(c.KeyPEM), 0600); err != nil {
			return err
		}
	}
	// ACME certificates are issued on this card, not shipped by Master; keep
	// them (and their private keys) across a tree rewrite.
	if err := copyAcmeCerts(tmp); err != nil {
		return err
	}
	// Adopted vhost files are written on this card too, so they are copied into
	// the new tree instead of being regenerated from Master's spec.
	if err := copyImportedSites(tmp); err != nil {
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
	if err := testConfigHealing(); err != nil {
		// A managed site can be refused for reasons the master cannot know from
		// here: `grpc_pass` on a pre-1.13 build, an upstream name that does not
		// resolve on this network, a TLSv1.3 protocol on an old OpenSSL. Take out
		// only the files nginx names, so the rest keeps serving instead of the
		// whole card losing its web server.
		if moved, qerr := quarantineBadSites(nginxReason(err.Error())); qerr == nil && len(moved) > 0 {
			m.siteError = moved[0]
			if len(moved) > 1 {
				m.siteError += " 等 " + strconv.Itoa(len(moved)) + " 个站点"
			}
			return nil
		}
		// Adopted files can clash with the managed tree (an undefined upstream, a
		// port we just took, a syntax error in an old include). Quarantine only the
		// files that actually break the config: dropping the whole imported dir
		// would take every working adopted site down with one bad file.
		if moved, qerr := quarantineBadImported(); qerr == nil && len(moved) > 0 {
			reason := nginxReason(err.Error())
			m.importError = fmt.Sprintf("原有配置有 %d 个文件未能加载: %s，原因 %s",
				len(moved), strings.Join(moved, "、"), reason)
			off := map[string]bool{}
			for _, name := range moved {
				off[name] = true
			}
			for i := range m.imported {
				if off[m.imported[i].Name] {
					m.imported[i].Rejected = reason
				}
			}
			return nil
		}
		_ = os.RemoveAll(core.NginxDir)
		if fileExists(bak) {
			_ = os.Rename(bak, core.NginxDir)
		}
		m.hash = prevHash
		return err
	}
	return nil
}

// quarantineBadSites takes out the generated site files nginx refuses, one round
// at a time, so a single unusable site cannot cost the card every other site.
// Returns a human line per removed site: "<id>: <reason>".
func quarantineBadSites(reason string) ([]string, error) {
	off := core.NginxSitesDir + ".off"
	if strings.TrimSpace(reason) == "" {
		reason = "配置被拒绝"
	}
	var moved []string
	for round := 0; round < 8; round++ {
		if testConfig() == nil {
			return moved, nil
		}
		entries, err := os.ReadDir(core.NginxSitesDir)
		if err != nil {
			return moved, err
		}
		progress := false
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
				continue
			}
			src := filepath.Join(core.NginxSitesDir, e.Name())
			if err := os.MkdirAll(off, 0750); err != nil {
				return moved, err
			}
			dst := filepath.Join(off, e.Name())
			_ = os.Remove(dst)
			if err := os.Rename(src, dst); err != nil {
				return moved, err
			}
			if testConfig() == nil {
				// Leaving this one out makes the config valid: it stays out.
				id := strings.TrimSuffix(e.Name(), ".conf")
				moved = append(moved, id+": "+reason)
				progress = true
				break
			}
			if err := os.Rename(dst, src); err != nil {
				return moved, err
			}
		}
		if !progress {
			return moved, nil
		}
	}
	return moved, nil
}

// quarantineBadImported finds the adopted files that break the config by taking
// them out one at a time, keeping out only those whose removal makes `nginx -t`
// pass. Everything else goes back untouched.
func quarantineBadImported() ([]string, error) {
	entries, err := os.ReadDir(core.NginxImportedDir)
	if err != nil {
		return nil, err
	}
	off := core.NginxDir + "/imported.off"
	var moved []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
			continue
		}
		src := filepath.Join(core.NginxImportedDir, e.Name())
		if err := os.MkdirAll(off, 0750); err != nil {
			return moved, err
		}
		dst := filepath.Join(off, e.Name())
		_ = os.Remove(dst)
		if err := os.Rename(src, dst); err != nil {
			return moved, err
		}
		if testConfig() == nil {
			// Removing this one fixed the config: leave it out for good.
			moved = append(moved, e.Name())
			continue
		}
		if err := os.Rename(dst, src); err != nil {
			return moved, err
		}
	}
	if len(moved) > 0 && testConfig() != nil {
		return moved, fmt.Errorf("配置仍有错误")
	}
	return moved, nil
}

// injectWorkerUser puts directive (a full `user x;` line, possibly empty) right
// after worker_processes in the generated main config. It never rewrites a
// config that already carries a user line.
func injectWorkerUser(body, directive string) string {
	if directive == "" || strings.Contains(body, "\nuser ") || strings.HasPrefix(body, "user ") {
		return body
	}
	const anchor = "worker_processes auto;\n"
	if i := strings.Index(body, anchor); i >= 0 {
		at := i + len(anchor)
		return body[:at] + directive + body[at:]
	}
	return directive + body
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
		// env is passed through `env` rather than cmd.Env because sudo strips the
		// caller's environment; without it debconf would ask questions nobody
		// answers and the install would hang until the timeout.
		env []string
	}
	candidates := []installer{
		{"apt-get", []string{"-o", "Dpkg::Options::=--force-confold", "install", "-y", "nginx"},
			[]string{"DEBIAN_FRONTEND=noninteractive"}},
		{"dnf", []string{"install", "-y", "nginx"}, nil},
		{"yum", []string{"install", "-y", "nginx"}, nil},
		{"apk", []string{"add", "nginx"}, nil},
		{"zypper", []string{"--non-interactive", "install", "nginx"}, nil},
	}
	for _, c := range candidates {
		path, err := exec.LookPath(c.bin)
		if err != nil {
			continue
		}
		name, args := path, c.args
		if len(c.env) > 0 {
			name = "env"
			args = append(append(append([]string{}, c.env...), path), c.args...)
		}
		cmd, err := privilegedCommand(name, args...)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "lasitan-cluster: installing nginx via %s\n", path)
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
				// A package manager that cannot write its cache or lock is not a
				// package problem; say so once instead of quoting apt's noise.
				if permissionDenied(buf.String()) {
					return errNoPrivilege
				}
				return fmt.Errorf("%s: %v (%s)", c.bin, err, installReason(buf.String()))
			}
			return nil
		case <-time.After(3 * time.Minute):
			_ = cmd.Process.Kill()
			return fmt.Errorf("%s timed out", c.bin)
		}
	}
	return fmt.Errorf("no supported package manager found (apt/dnf/yum/apk/zypper)")
}

// permissionDenied spots the permission keywords of apt/dnf/chown output.
func permissionDenied(out string) bool {
	for _, needle := range []string{
		"Permission denied", "Operation not permitted", "could not open lock file",
		"Unable to lock", "are you root",
	} {
		if strings.Contains(out, needle) {
			return true
		}
	}
	return false
}

// installReason picks the line that explains a package-manager failure: apt and
// dnf prefix the real cause with `E:` / `Error:`, everything else is progress
// noise ("Reading package lists...").
func installReason(out string) string {
	var fallback string
	for _, ln := range strings.Split(strings.TrimSpace(out), "\n") {
		t := strings.TrimSpace(ln)
		switch {
		case t == "", strings.HasPrefix(t, "W:"), strings.HasPrefix(t, "(Reading"), strings.HasPrefix(t, "(Reading database"):
			continue
		case strings.HasPrefix(t, "E:"), strings.HasPrefix(t, "Error:"):
			return strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(t, "E:"), "Error:"))
		case strings.Contains(t, "Permission denied"), strings.Contains(t, "not permitted"):
			return t
		case fallback == "":
			fallback = t
		}
	}
	if fallback != "" {
		return fallback
	}
	return lastLine(out)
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

// nginxReason picks the line that actually says what broke. `nginx -t` prints
// `nginx: [emerg] <reason>` followed by the useless
// `nginx: configuration file ... test failed`, so taking the last line hides the
// only thing worth reporting.
func nginxReason(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, ln := range lines {
		if strings.Contains(ln, "[emerg]") || strings.Contains(ln, "[alert]") {
			return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "nginx:"))
		}
	}
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln != "" && !strings.Contains(ln, "test failed") && !strings.Contains(ln, "[warn]") {
			return strings.TrimPrefix(ln, "nginx: ")
		}
	}
	if s := lastLine(out); s != "" {
		return s
	}
	return "no output"
}

func testConfig() error {
	cmd, err := privilegedCommand("nginx", "-t", "-c", core.NginxConf)
	if err != nil {
		return fmt.Errorf("nginx -t: %v", err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("nginx -t: %s", nginxReason(string(out)))
	}
	return nil
}

// testConfigHealing retries once after pinning nginx to its own user when the
// config test died on a temp-dir chown. The probe in workerDirective cannot see
// every build's worker user, and an adopted config can reintroduce the problem,
// so the failure itself is the signal instead of a guess.
func testConfigHealing() error {
	err := testConfig()
	if err == nil {
		return nil
	}
	if !needsWorkerFallback(err.Error()) {
		return err
	}
	if !forceWorkerUser() {
		return err
	}
	return testConfig()
}

// needsWorkerFallback names the one failure a `user` line can fix. Matching the
// kernel error keeps unrelated test failures on the normal path.
func needsWorkerFallback(msg string) bool {
	return strings.Contains(msg, "chown(") && strings.Contains(msg, "Operation not permitted")
}

// forceWorkerUser rewrites the live main config with a hard `user` line,
// reporting whether anything changed.
func forceWorkerUser() bool {
	directive := forcedWorkerDirective()
	if directive == "" {
		return false
	}
	body, readErr := os.ReadFile(core.NginxConf)
	if readErr != nil {
		return false
	}
	patched := injectWorkerUser(string(body), directive)
	if patched == string(body) {
		return false
	}
	return os.WriteFile(core.NginxConf, []byte(patched), 0640) == nil
}

func reloadOrStart(running bool) error {
	arg := "-s"
	if !running {
		return startNginx()
	}
	cmd, err := privilegedCommand("nginx", arg, "reload", "-c", core.NginxConf)
	if err != nil {
		return fmt.Errorf("nginx reload: %v", err)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nginx reload: %s", nginxReason(string(out)))
	}
	return nil
}

// startNginx starts the managed instance, taking back a port a leftover nginx
// still holds. A card that already ran nginx can keep that master alive past its
// pid file — the distro unit autostarts on boot, or an operator stopped the
// service before the file was written — and our own pid file then looks dead
// while :80 is busy. That leftover is stopped and the start retried once.
func startNginx() error {
	err := startNginxOnce()
	if err == nil {
		return nil
	}
	freed, held := reclaimBusyPorts(err.Error())
	if held != "" {
		return fmt.Errorf("%s，%s", err.Error(), held)
	}
	if !freed {
		return err
	}
	return startNginxOnce()
}

// startNginxOnce runs a plain start and confirms the master came up.
func startNginxOnce() error {
	cmd, err := privilegedCommand("nginx", "-c", core.NginxConf)
	if err != nil {
		return fmt.Errorf("nginx start: %v", err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("nginx start: %s", nginxReason(string(out)))
	}
	time.Sleep(150 * time.Millisecond)
	if !pidRunning() {
		return fmt.Errorf("nginx start: process not running after start")
	}
	return nil
}

func runNginx(args ...string) error {
	cmd, err := privilegedCommand("nginx", args...)
	if err != nil {
		return err
	}
	return cmd.Run()
}

// probeNginxStatus reports the machine's current nginx state without touching
// the config. Sent on connect so Master can show which mothers already have it.
func probeNginxStatus() core.NginxStatus {
	installed, version := probeNginx()
	adopted, _ := readAdoptMarker(core.NginxDir)
	managed := fileExists(core.NginxConf)
	foreign := ""
	if !managed {
		if root, ok := detectForeignConfig(); ok {
			foreign = root
		}
	}
	return core.NginxStatus{
		Installed:   installed,
		Version:     version,
		Running:     pidRunning(),
		Managed:     managed,
		Certs:       diskAcmeCerts(),
		Imported:    diskImportedSites(),
		AdoptedFrom: adopted,
		ForeignFrom: foreign,
		UpdatedAt:   time.Now().UTC(),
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
