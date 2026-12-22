package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/src/core"
)

// Adoption: a card may already run nginx we did not create (distro package,
// hand-written /etc/nginx, a container image). "Install" on such a card must not
// lose what it serves, so instead of writing a fresh tree over nothing we
//  1. copy its vhost files into core.NginxImportedDir, keeping them byte for
//     byte and stripping only default_server (the managed tree owns the default
//     server, otherwise `nginx -t` refuses the whole config),
//  2. stop its service so our instance can bind the same ports,
//  3. report the imported files so the panel can list them.
// Turning management off hands the ports straight back to the distro service.

// nginxAdoptMarker lives inside the managed tree (so a teardown moves it aside
// together with the generated files) and records the adopted config directory.
const nginxAdoptMarker = core.NginxDir + "/.adopted"

// foreignNginxRoots are where a packaged or hand-built nginx keeps its config.
// /etc/lasitan/nginx is never in this list, so "ours" can never be adopted.
var foreignNginxRoots = []string{
	"/etc/nginx",
	"/usr/local/nginx/conf",
	"/usr/local/etc/nginx",
	"/opt/homebrew/etc/nginx",
	"/opt/local/etc/nginx",
	"/opt/nginx/conf",
}

// detectForeignConfig reports the config directory of an nginx that exists on
// this machine but was not created by Lasitan.
func detectForeignConfig() (string, bool) {
	for _, root := range foreignNginxRoots {
		if strings.HasPrefix(core.NginxDir, root) {
			continue
		}
		if fileExists(filepath.Join(root, "nginx.conf")) {
			return root, true
		}
	}
	return "", false
}

// readAdoptMarker returns the adopted config directory recorded in dir, if any.
func readAdoptMarker(dir string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(dir, ".adopted"))
	if err != nil {
		return "", false
	}
	root := strings.TrimSpace(string(b))
	if root == "" {
		return "", false
	}
	return root, true
}

// foreignNginxPID finds the master pid of the foreign nginx: its own pid file
// first, then the two conventional locations.
func foreignNginxPID(root string) (int, bool) {
	for _, p := range []string{
		filepath.Join(root, "nginx.pid"),
		"/run/nginx.pid",
		"/var/run/nginx.pid",
	} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || pid <= 1 {
			continue
		}
		if processAlive(pid) {
			return pid, true
		}
	}
	return 0, false
}

// foreignNginxAlive reports whether that foreign master is still running. When
// no pid file is readable, systemd is asked instead (a service started with a
// non-standard pid path would otherwise look dead).
func foreignNginxAlive(root string) bool {
	if _, ok := foreignNginxPID(root); ok {
		return true
	}
	path, err := exec.LookPath("systemctl")
	if err != nil {
		return false
	}
	out, err := runCapture(5*time.Second, path, "is-active", "nginx")
	return err == nil && strings.TrimSpace(out) == "active"
}

// stopForeignNginx stops the service with the platform's own manager, falling
// back to signalling the master process. Idempotent: a stopped nginx is fine.
func stopForeignNginx(root string) error {
	if !foreignNginxAlive(root) {
		// Still disable the unit: an autostart on the next boot would grab the
		// ports before our instance can, and the two configs would alternate.
		_ = disableForeignNginx()
		return nil
	}
	candidates := [][]string{
		{"systemctl", "stop", "nginx"},
		{"service", "nginx", "stop"},
		{"rc-service", "nginx", "stop"},
		{"/etc/init.d/nginx", "stop"},
	}
	for _, c := range candidates {
		path, err := exec.LookPath(c[0])
		if err != nil {
			continue
		}
		_, _ = runCapture(25*time.Second, path, c[1:]...)
		if !foreignNginxAlive(root) {
			_ = disableForeignNginx()
			return nil
		}
	}
	if pid, ok := foreignNginxPID(root); ok {
		_ = terminateProcess(pid)
		for i := 0; i < 25; i++ {
			if !processAlive(pid) {
				_ = disableForeignNginx()
				return nil
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	if foreignNginxAlive(root) {
		return fmt.Errorf("nginx (config %s) 仍在运行，无法释放端口", root)
	}
	_ = disableForeignNginx()
	return nil
}

// disableMarker records that we turned the distro unit's autostart off, so
// teardown only re-enables a unit this agent disabled and never flips one the
// operator had already disabled. It sits beside the tree, not inside it: turning
// management off renames the tree to nginx.disabled and the marker must outlive
// that.
func disableMarker() string { return core.NginxDir + ".unit-disabled" }

// disableForeignNginx turns off the distro unit's boot autostart after we took
// its ports. Only systemd has that notion; SysV/OpenRC installs are left alone.
func disableForeignNginx() error {
	if fileExists(disableMarker()) {
		return nil
	}
	path, err := exec.LookPath("systemctl")
	if err != nil {
		return err
	}
	if _, err := runCapture(25*time.Second, path, "disable", "nginx"); err != nil {
		// A unit that lives in /usr/lib (not /etc/systemd/system) is still
		// stoppable per boot by our reconcile; no marker means no re-enable.
		return err
	}
	_ = os.MkdirAll(filepath.Dir(disableMarker()), 0750)
	return os.WriteFile(disableMarker(), []byte("systemctl\n"), 0640)
}

// enableForeignNginx undoes disableForeignNginx when we were the ones who
// turned the autostart off.
func enableForeignNginx() {
	if !fileExists(disableMarker()) {
		return
	}
	if path, err := exec.LookPath("systemctl"); err == nil {
		_, _ = runCapture(25*time.Second, path, "enable", "nginx")
	}
	_ = os.Remove(disableMarker())
}

// startForeignNginx hands the ports back after management is turned off.
func startForeignNginx(root string) {
	// We disabled the distro unit's autostart when we took the ports; put it
	// back before starting, otherwise the machine loses web on the next reboot.
	enableForeignNginx()
	if _, ok := detectForeignConfig(); !ok {
		return
	}
	for _, c := range [][]string{
		{"systemctl", "start", "nginx"},
		{"service", "nginx", "start"},
		{"rc-service", "nginx", "start"},
		{"/etc/init.d/nginx", "start"},
	} {
		path, err := exec.LookPath(c[0])
		if err != nil {
			continue
		}
		if _, err := runCapture(25*time.Second, path, c[1:]...); err == nil {
			return
		}
	}
	// No service manager answered: start it the way the config expects.
	conf := filepath.Join(root, "nginx.conf")
	if fileExists(conf) {
		_, _ = runCapture(20*time.Second, "nginx", "-c", conf)
	}
}

// foreignSiteFiles lists the vhost files an existing nginx actually loads:
// conf.d, sites-enabled and vhosts. sites-available is deliberately excluded —
// it holds disabled sites, and importing those would switch them on.
func foreignSiteFiles(root string) []string {
	var files []string
	seen := map[string]bool{}
	patterns := []string{
		filepath.Join(root, "conf.d", "*.conf"),
		filepath.Join(root, "sites-enabled", "*"),
		filepath.Join(root, "vhosts", "*.conf"),
	}
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			continue
		}
		sort.Strings(matches)
		for _, m := range matches {
			// sites-enabled entries are usually symlinks into sites-available;
			// resolve them so one file is imported once.
			real, err := filepath.EvalSymlinks(m)
			if err != nil || seen[real] {
				continue
			}
			fi, err := os.Stat(real)
			if err != nil || fi.IsDir() || fi.Size() == 0 {
				continue
			}
			seen[real] = true
			files = append(files, real)
		}
	}
	sort.Strings(files)
	return files
}

// foreignSharedFiles are the files that may define http-level names an adopted
// vhost refers to (upstream / map / geo / log_format / *_zone). nginx.conf is
// included because hand-written installs keep those blocks inline there, which
// is exactly the case that produced `host not found in upstream`.
func foreignSharedFiles(root string) []string {
	var files []string
	seen := map[string]bool{}
	add := func(p string) {
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() == 0 || seen[p] {
			return
		}
		seen[p] = true
		files = append(files, p)
	}
	add(filepath.Join(root, "nginx.conf"))
	// Depth is capped: real trees nest two levels (conf.d, sites-enabled, vhosts)
	// and a runaway walk would read every file under a container image.
	_ = filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if e.IsDir() {
			rel, _ := filepath.Rel(root, p)
			if rel == "." {
				return nil
			}
			if strings.Count(rel, string(filepath.Separator)) >= 2 {
				return filepath.SkipDir
			}
			// Disabled sites are not loaded by the machine's own nginx, so their
			// definitions would only add names nothing uses.
			if rel == "sites-available" || rel == "modules-available" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(e.Name(), ".conf") {
			if real, rerr := filepath.EvalSymlinks(p); rerr == nil {
				p = real
			}
			add(p)
		}
		return nil
	})
	sort.Strings(files)
	return files
}

// sharedDefinitions collects the http-level names an adopted tree defines, minus
// the ones already present in the imported site files (which are copied verbatim
// and would otherwise define the same upstream twice).
func sharedDefinitions(root string, importedBodies []string) []string {
	defined := map[string]bool{}
	for _, body := range importedBodies {
		for _, s := range core.ExtractSharedBlocks(body) {
			defined[core.SharedKey(s)] = true
		}
	}
	var out []string
	for _, src := range foreignSharedFiles(root) {
		b, err := os.ReadFile(src)
		if err != nil {
			continue
		}
		for _, s := range core.ExtractSharedBlocks(string(b)) {
			key := core.SharedKey(s)
			if key == "" || defined[key] {
				continue
			}
			defined[key] = true
			out = append(out, s)
		}
	}
	return out
}

// sharedFileName is the single file holding adopted http-level definitions. It
// sorts first so upstreams exist before any vhost that references them.
const sharedFileName = "00-shared.conf"

// importForeignSites copies the adopted config into core.NginxImportedDir and
// returns the summaries plus a signature of the source config (so a change on
// the machine triggers a rewrite even when Master's hash is unchanged).
// deleted lists sources the operator removed in the panel: they are not copied
// back in.
func importForeignSites(root string, deleted []string) ([]core.NginxImportedSite, string, error) {
	return importForeignInto(root, core.NginxImportedDir, deleted)
}

// importForeignInto is the testable half of importForeignSites: dest is where the
// adopted files land (core.NginxImportedDir in production).
func importForeignInto(root, dest string, deleted []string) ([]core.NginxImportedSite, string, error) {
	type entry struct {
		// key is the stable identity the panel deletes by: the source path, and
		// for an inline block that path plus "#<ordinal>".
		key  string
		body string
	}
	dead := make(map[string]bool, len(deleted))
	for _, k := range deleted {
		dead[strings.TrimSpace(k)] = true
	}
	var entries []entry
	for _, src := range foreignSiteFiles(root) {
		b, err := os.ReadFile(src)
		if err != nil {
			continue
		}
		entries = append(entries, entry{key: src, body: string(b)})
	}
	// Hand-written nginx.conf files keep their vhosts inline. Each block gets its
	// own key so deleting one does not take the others with it.
	if b, err := os.ReadFile(filepath.Join(root, "nginx.conf")); err == nil {
		conf := filepath.Join(root, "nginx.conf")
		for i, block := range core.ExtractServerBlocks(string(b)) {
			entries = append(entries, entry{
				key:  conf + "#" + strconv.Itoa(i+1),
				body: fmt.Sprintf("# inline server block %d from %s\n%s\n", i+1, conf, block),
			})
		}
	}
	// A deleted source belongs to the project now: it is neither copied in nor
	// counted in the signature, so removing it triggers exactly one rewrite.
	live := entries[:0]
	for _, e := range entries {
		if dead[e.key] {
			continue
		}
		live = append(live, e)
	}
	entries = live

	if err := os.MkdirAll(dest, 0750); err != nil {
		return nil, "", err
	}
	keep := map[string]bool{}
	sites := make([]core.NginxImportedSite, 0, len(entries))
	hash := sha256.New()
	for _, e := range entries {
		servers, ports, tls, targets := core.SummarizeNginxConfig(e.body)
		if core.IsPlaceholderSite(e.key, servers) {
			continue
		}
		name := importName(e.key)
		body := fmt.Sprintf("# imported from %s\n# adopted by lasitan-cluster: delete it in the panel to stop importing\n", e.key) +
			core.StripTempPaths(core.StripDefaultServer(e.body))
		if !strings.HasSuffix(body, "\n") {
			body += "\n"
		}
		full := filepath.Join(dest, name)
		if cur, err := os.ReadFile(full); err != nil || string(cur) != body {
			if err := os.WriteFile(full, []byte(body), 0640); err != nil {
				return sites, "", err
			}
		}
		keep[name] = true
		hash.Write([]byte(name))
		hash.Write([]byte{0})
		hash.Write([]byte(e.key))
		hash.Write([]byte{0})
		hash.Write([]byte(e.body))
		hash.Write([]byte{0})
		sites = append(sites, core.NginxImportedSite{
			Name:    name,
			Source:  e.key,
			Servers: servers,
			Ports:   ports,
			TLS:     tls,
			Targets: targets,
		})
	}
	// Adopted vhosts keep referring to upstreams, maps and zones the machine
	// defined outside its server blocks. Without them nginx refuses the whole
	// tree with `host not found in upstream "<name>"`.
	var bodies []string
	for _, e := range entries {
		bodies = append(bodies, e.body)
	}
	shared := sharedDefinitions(root, bodies)
	if len(shared) > 0 {
		body := "# shared definitions adopted from this machine's nginx\n" +
			"# adopted by lasitan-cluster: served as-is, edit the original file\n\n" +
			strings.Join(shared, "\n\n") + "\n"
		full := filepath.Join(dest, sharedFileName)
		if cur, err := os.ReadFile(full); err != nil || string(cur) != body {
			if err := os.WriteFile(full, []byte(body), 0640); err != nil {
				return sites, "", err
			}
		}
		keep[sharedFileName] = true
		hash.Write([]byte(sharedFileName))
		hash.Write([]byte{0})
		hash.Write([]byte(body))
		hash.Write([]byte{0})
	}
	// Drop files whose source disappeared from the machine.
	if old, err := os.ReadDir(dest); err == nil {
		for _, f := range old {
			if f.IsDir() || keep[f.Name()] {
				continue
			}
			_ = os.Remove(filepath.Join(dest, f.Name()))
		}
	}
	sig := hex.EncodeToString(hash.Sum(nil))[:12]
	if len(sites) == 0 && len(shared) == 0 {
		sig = ""
	}
	return sites, sig, nil
}

// importName is the on-disk name for one adopted entry: the source's base name
// plus a hash of its key. Names must not shift when another adopted file appears
// or is deleted, otherwise every removal would rename the remaining files and
// the panel's delete list would stop matching them.
func importName(key string) string {
	sum := sha256.Sum256([]byte(key))
	src := strings.SplitN(key, "#", 2)[0]
	base := safeName(strings.TrimSuffix(filepath.Base(src), ".conf"))
	return base + "-" + hex.EncodeToString(sum[:])[:6] + ".conf"
}

// diskImportedSites summarizes what is already in the managed imported dir,
// used when reporting state on connect (before any config push arrives).
func diskImportedSites() []core.NginxImportedSite {
	entries, err := os.ReadDir(core.NginxImportedDir)
	if err != nil {
		return nil
	}
	var out []core.NginxImportedSite
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
			continue
		}
		// The shared-definition file holds upstreams and zones, not a site: it
		// has no server_name or port to show.
		if e.Name() == sharedFileName {
			continue
		}
		body, err := os.ReadFile(filepath.Join(core.NginxImportedDir, e.Name()))
		if err != nil {
			continue
		}
		text := string(body)
		source := ""
		for _, line := range strings.SplitN(text, "\n", 3) {
			if rest, ok := strings.CutPrefix(line, "# imported from "); ok {
				source = strings.TrimSpace(rest)
				break
			}
		}
		servers, ports, tls, targets := core.SummarizeNginxConfig(text)
		out = append(out, core.NginxImportedSite{
			Name:    e.Name(),
			Source:  source,
			Servers: servers,
			Ports:   ports,
			TLS:     tls,
			Targets: targets,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// copyImportedSites preserves the adopted files across a tree rewrite, the same
// way ACME certificates are preserved (they are generated here, not by Master).
func copyImportedSites(tmp string) error {
	entries, err := os.ReadDir(core.NginxImportedDir)
	if err != nil {
		return nil
	}
	dir := filepath.Join(tmp, "imported")
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		body, err := os.ReadFile(filepath.Join(core.NginxImportedDir, e.Name()))
		if err != nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, e.Name()), body, 0640); err != nil {
			return err
		}
	}
	return nil
}

// runCapture runs a command with a deadline and returns its combined output.
func runCapture(timeout time.Duration, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var sb strings.Builder
	cmd.Stdout, cmd.Stderr = &sb, &sb
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return sb.String(), err
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		return sb.String(), fmt.Errorf("%s %s timed out", name, strings.Join(args, " "))
	}
}
