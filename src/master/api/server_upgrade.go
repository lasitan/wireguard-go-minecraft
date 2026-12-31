package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/src/core/wire"
	"golang.zx2c4.com/wireguard/src/update"
)

const (
	upgradeFanout = 16
	// pkgRelayMinTargets: from two machines on, the Master downloads each
	// package once and hands it out, so the fleet pulls a single copy from
	// GitHub no matter how many hosts are upgraded.
	pkgRelayMinTargets = 2
	// masterPkgWait bounds the pre-download of the Master's own package. The
	// click is synchronous, so a slow download must not hang the request; on
	// timeout the updater falls back to fetching the package itself.
	masterPkgWait = 45 * time.Second
	// masterKey is the upgrade target key of this Master itself.
	masterKey = "master"
)

type upgradeRequest struct {
	Master   bool     `json:"master"`
	NodeIDs  []string `json:"nodeIds"`
	Outdated bool     `json:"outdated"` // every online agent older than the latest release
	Force    bool     `json:"force"`
}

type upgradeResult struct {
	NodeID  string `json:"nodeId,omitempty"`
	Name    string `json:"name,omitempty"`
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

type upgradeResponse struct {
	Master *upgradeResult  `json:"master,omitempty"`
	Agents []upgradeResult `json:"agents"`
	// Upgrade is the progress report right after dispatch; the same picture is
	// pushed over the UI socket from then on.
	Upgrade upgradeReport `json:"upgrade"`
}

// handleUpgrade starts self-updates from the web UI: the Master's own binary
// and/or connected agents. Each target only confirms that its updater started;
// new versions show up once the processes restart, and the tracker turns that
// into a pushed "done".
func (s *Server) handleUpgrade(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireAdmin(w, r) {
		return
	}
	var req upgradeRequest
	if err := readJSON(r, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	ids := req.NodeIDs
	if req.Outdated {
		ids = append(ids, s.outdatedAgentIDs()...)
	}
	ids = dedupe(ids)
	rel := s.updates.Status().Release
	pkgURL := s.packageRelay(requestBaseURL(r), rel, ids)
	resp := upgradeResponse{Agents: s.upgradeAgents(ids, req.Force, rel, pkgURL)}
	// Master last: its updater may restart this process.
	if req.Master {
		resp.Master = s.upgradeMaster(req.Force, rel)
	}
	resp.Upgrade = s.upgrades.report()
	writeJSON(w, http.StatusOK, resp)
}

// packageRelay decides whether agents download through this Master. A fleet
// upgrade (>= 2 machines) always does, so one package leaves the internet; a
// single machine only does when it sits behind a network that cannot reach
// GitHub. The returned URL carries a ticket, never an agent token.
func (s *Server) packageRelay(base string, rel *update.Release, ids []string) string {
	if base == "" || rel == nil || len(rel.Assets) == 0 || len(ids) == 0 {
		return ""
	}
	if len(ids) < pkgRelayMinTargets && !s.agentsInCN(ids) {
		return ""
	}
	id := s.pkgs.Issue(rel, len(ids))
	if id == "" {
		return ""
	}
	return base + "/api/agent/update/pkg?t=" + id
}

// agentsInCN reports whether any target is in mainland China, where github.com
// is often unreachable for the download itself.
func (s *Server) agentsInCN(ids []string) bool {
	m := s.store.Snapshot()
	for _, id := range ids {
		if n := m.FindNode(id); n != nil && strings.EqualFold(strings.TrimSpace(n.GeoCountryCode), "CN") {
			return true
		}
	}
	return false
}

// requestBaseURL is the address the admin used to reach this Master. Agents use
// the same host:port (they enroll against it), so the relay URL built from it
// works for them too; a reverse proxy is honoured through X-Forwarded-*.
func requestBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := forwardedValue(r.Header.Get("X-Forwarded-Proto")); p != "" {
		scheme = p
	}
	host := r.Host
	if h := forwardedValue(r.Header.Get("X-Forwarded-Host")); h != "" {
		host = h
	}
	if host == "" {
		return ""
	}
	return scheme + "://" + host
}

func forwardedValue(v string) string {
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

// upgradeMaster starts this Master's own updater. The updater gets the release
// manifest and a locally downloaded package, so finishing the upgrade never
// depends on GitHub being reachable at that moment — and the browser reports
// "done" from the tracker once the restarted Master comes back.
func (s *Server) upgradeMaster(force bool, rel *update.Release) *upgradeResult {
	st := s.updates.Status()
	switch {
	case st.Disabled:
		return &upgradeResult{OK: false, Message: "已关闭自动更新检查，请手动升级"}
	case rel == nil || st.Latest == "":
		msg := "无法获取版本信息（Master 访问 GitHub 失败）"
		if st.Error != "" {
			msg += "：" + st.Error
		}
		return &upgradeResult{OK: false, Message: msg + "，请在该机器上手动执行升级命令"}
	case !force && !update.Newer(st.Latest, st.Current):
		return &upgradeResult{OK: false, Message: "已是最新版本"}
	}
	manifest, err := rel.Manifest()
	if err != nil {
		return &upgradeResult{OK: false, Message: "版本清单不可用：" + err.Error()}
	}
	opts := update.SpawnOptions{Force: force, Release: manifest}
	if dir, err := s.masterPackageDir(rel); err == nil {
		opts.PkgDir = dir
	}
	note, err := update.SpawnDetached(opts)
	if err != nil {
		s.upgrades.fail(masterKey, err.Error())
		return &upgradeResult{OK: false, Message: err.Error()}
	}
	s.upgrades.start(masterKey, "", st.Current, rel.Version, note)
	return &upgradeResult{OK: true, Message: note}
}

// masterPackageDir downloads this host's package through the shared cache and
// copies it into the updater's /tmp directory, which is wiped after install.
func (s *Server) masterPackageDir(rel *update.Release) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), masterPkgWait)
	defer cancel()
	paths, err := s.pkgs.LocalPackages(ctx, rel)
	if err != nil {
		return "", err
	}
	dir := update.DownloadDir()
	copied := false
	for _, src := range paths {
		if err := copyFile(src, dir); err != nil {
			continue
		}
		copied = true
	}
	if !copied {
		return "", errNoPackage
	}
	return dir, nil
}

func (s *Server) upgradeAgents(ids []string, force bool, rel *update.Release, pkgURL string) []upgradeResult {
	out := make([]upgradeResult, len(ids))
	m := s.store.Snapshot()
	var manifest []byte
	target := ""
	if rel != nil && len(rel.Assets) > 0 {
		manifest, _ = rel.Manifest()
		target = rel.Version
	}
	sem := make(chan struct{}, upgradeFanout)
	var wg sync.WaitGroup
	for i, id := range ids {
		name := id
		cmd := wire.UpdateCmd{Force: force, Release: manifest, PkgURL: pkgURL}
		from := ""
		if n := m.FindNode(id); n != nil {
			if n.Name != "" {
				name = n.Name
			}
			cmd.Proxy = updateProxyFor(n.GeoCountryCode)
		}
		if v, online := s.hub.AgentVersion(id); online {
			from = v
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			// No version check here: an agent that reports no semver may still
			// handle the update frame (a hand-built binary reports none at all),
			// and the ack is the only honest capability signal. Let the request
			// go out and report the real timeout instead of refusing up front.
			ack, err := s.hub.RequestUpdate(id, cmd)
			res := upgradeResult{NodeID: id, Name: name, OK: err == nil && ack.OK, Message: ack.Message}
			if err != nil {
				res.Message = err.Error()
				s.upgrades.fail(id, res.Message)
			} else if !ack.OK {
				s.upgrades.fail(id, ack.Message)
			} else {
				s.upgrades.start(id, name, from, target, ack.Message)
			}
			out[i] = res
		}()
	}
	wg.Wait()
	return out
}

// updateProxyFor picks the GitHub mirror for agents geolocated in mainland China.
func updateProxyFor(country string) string {
	if strings.EqualFold(strings.TrimSpace(country), "CN") {
		return update.CNProxy
	}
	return ""
}

func (s *Server) outdatedAgentIDs() []string {
	target := s.updates.Status().Latest
	if target == "" {
		return nil
	}
	var ids []string
	for id, ver := range s.hub.AgentVersions() {
		if ver == "" || update.Newer(target, ver) {
			ids = append(ids, id)
		}
	}
	return ids
}

func dedupe(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok || id == "" {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
