package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/src/update"
)

// Phases of a web-triggered upgrade.
const (
	upgradeRunning = "running"
	upgradeDone    = "done"
	upgradeFailed  = "failed"
)

const (
	// upgradeGiveUp fails a target whose new version never reports in.
	upgradeGiveUp = 15 * time.Minute
	// upgradeForget drops a finished target from the report; browsers keep
	// showing the last state they received.
	upgradeForget = 10 * time.Minute
	// masterRestartGrace is how long after a Master restart an unfinished
	// self-update is still assumed to be in flight (the updater replaces the
	// binary and restarts the unit, so the process comes back mid-upgrade).
	masterRestartGrace = 5 * time.Minute
)

// upgradeTarget is one machine's progress through a web-triggered upgrade.
type upgradeTarget struct {
	Key     string `json:"key"` // node id, or "master" for this host
	Name    string `json:"name,omitempty"`
	Phase   string `json:"phase"`
	Message string `json:"message"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	AtMs    int64  `json:"atMs"`
}

// upgradeReport is the whole in-flight picture: pushed over the UI socket
// (wire.TypeUIUpgrade) and mirrored in /api/version so a browser without a
// socket still follows progress over HTTP.
type upgradeReport struct {
	Targets []upgradeTarget `json:"targets"`
	AtMs    int64           `json:"atMs"`
}

// upgradeTracker remembers the upgrades this Master started. It is the single
// source of truth for the web UI: the browser never has to guess progress from
// polling, and a Master restart that completes an upgrade still reports "done".
type upgradeTracker struct {
	s    *Server
	path string

	mu      sync.Mutex
	targets map[string]upgradeTarget

	// changed is called after every state change (set once the UI hub exists).
	changed func()
}

type upgradeStateFile struct {
	Targets []upgradeTarget `json:"targets"`
	SavedAt time.Time       `json:"savedAt"`
}

func newUpgradeTracker(s *Server) *upgradeTracker {
	t := &upgradeTracker{s: s, targets: map[string]upgradeTarget{}}
	if s.cfg.DataDir != "" {
		t.path = filepath.Join(s.cfg.DataDir, "upgrade-state.json")
	}
	t.load()
	return t
}

// start records that a target's updater was launched.
func (t *upgradeTracker) start(key, name, from, to, message string) {
	t.record(upgradeTarget{
		Key:     key,
		Name:    name,
		Phase:   upgradeRunning,
		Message: message,
		From:    from,
		To:      to,
		AtMs:    nowMs(),
	})
}

// fail marks a target as failed, keeping what is already known about it.
func (t *upgradeTracker) fail(key, message string) {
	t.mu.Lock()
	cur, ok := t.targets[key]
	t.mu.Unlock()
	if !ok {
		cur = upgradeTarget{Key: key, From: "", AtMs: nowMs()}
	}
	cur.Phase, cur.Message, cur.AtMs = upgradeFailed, message, nowMs()
	t.record(cur)
}

// finish marks a target as upgraded to version.
func (t *upgradeTracker) finish(key, version, message string) {
	t.mu.Lock()
	cur, ok := t.targets[key]
	t.mu.Unlock()
	if !ok || cur.Phase != upgradeRunning {
		return
	}
	cur.Phase, cur.Message, cur.AtMs = upgradeDone, message, nowMs()
	if version != "" {
		cur.To = version
	}
	t.record(cur)
}

func (t *upgradeTracker) record(v upgradeTarget) {
	t.mu.Lock()
	t.targets[v.Key] = v
	t.saveLocked()
	t.mu.Unlock()
	t.notify()
}

func (t *upgradeTracker) notify() {
	if t.changed != nil {
		t.changed()
	}
}

// report returns a stable-ordered snapshot for pushing to browsers.
func (t *upgradeTracker) report() upgradeReport {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := upgradeReport{Targets: make([]upgradeTarget, 0, len(t.targets)), AtMs: nowMs()}
	for _, v := range t.targets {
		out.Targets = append(out.Targets, v)
	}
	sort.Slice(out.Targets, func(i, j int) bool { return out.Targets[i].Key < out.Targets[j].Key })
	return out
}

func (t *upgradeTracker) get(key string) (upgradeTarget, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.targets[key]
	return v, ok
}

// observeAgents marks every tracked agent that reconnected with its target
// version as done. Agents report their version in the Hello of a new
// connection, so a completed upgrade needs no extra protocol.
func (t *upgradeTracker) observeAgents() {
	versions := t.s.hub.AgentVersions()
	var finished []upgradeTarget
	t.mu.Lock()
	for key, v := range t.targets {
		if v.Phase != upgradeRunning || key == masterKey {
			continue
		}
		ver, online := versions[key]
		if !online || ver == "" {
			continue
		}
		if v.To == "" || update.Newer(v.To, ver) {
			continue
		}
		v.Phase = upgradeDone
		v.Message = "已升级到 v" + ver
		v.AtMs = nowMs()
		t.targets[key] = v
		finished = append(finished, v)
	}
	if len(finished) > 0 {
		t.saveLocked()
	}
	t.mu.Unlock()
	if len(finished) > 0 {
		t.notify()
	}
}

// reconcile runs once at startup. A finished self-update shows up as a running
// entry written by the previous process, so it is settled here instead of
// waiting for the give-up timer.
func (t *upgradeTracker) reconcile() {
	cur := update.Current()
	var finished []upgradeTarget
	t.mu.Lock()
	for key, v := range t.targets {
		if v.Phase != upgradeRunning {
			continue
		}
		if key == masterKey {
			switch {
			case v.To != "" && !update.Newer(v.To, cur):
				v.Phase, v.Message, v.AtMs = upgradeDone, "已升级到 v"+cur+"，页面即将刷新", nowMs()
			case time.Since(time.UnixMilli(v.AtMs)) > masterRestartGrace:
				v.Phase, v.Message, v.AtMs = upgradeFailed, "升级未生效，Master 仍为 v"+cur, nowMs()
			default:
				v.Message = "Master 正在重启以完成升级…"
			}
		} else {
			if ver, ok := t.s.hub.AgentVersion(key); ok && ver != "" && (v.To == "" || !update.Newer(v.To, ver)) {
				v.Phase, v.Message, v.AtMs = upgradeDone, "已升级到 v"+ver, nowMs()
			}
		}
		t.targets[key] = v
		if v.Phase == upgradeDone {
			finished = append(finished, v)
		}
	}
	if len(finished) > 0 || len(t.targets) > 0 {
		t.saveLocked()
	}
	t.mu.Unlock()
	if len(finished) > 0 {
		t.notify()
	}
}

// sweep fails stalled upgrades and forgets old results; uiHub calls it.
func (t *upgradeTracker) sweep(now time.Time) {
	changed := false
	t.mu.Lock()
	for key, v := range t.targets {
		switch v.Phase {
		case upgradeRunning:
			if now.Sub(time.UnixMilli(v.AtMs)) > upgradeGiveUp {
				v.Phase, v.Message, v.AtMs = upgradeFailed, "等待超时：请到该机器查看升级日志", now.UnixMilli()
				t.targets[key] = v
				changed = true
			}
		default:
			if now.Sub(time.UnixMilli(v.AtMs)) > upgradeForget {
				delete(t.targets, key)
				changed = true
			}
		}
	}
	if changed {
		t.saveLocked()
	}
	t.mu.Unlock()
	if changed {
		t.notify()
	}
}

// load restores the previous process's state; a missing or broken file just
// means "nothing in flight".
func (t *upgradeTracker) load() {
	if t.path == "" {
		return
	}
	b, err := os.ReadFile(t.path)
	if err != nil {
		return
	}
	var f upgradeStateFile
	if json.Unmarshal(b, &f) != nil {
		return
	}
	for _, v := range f.Targets {
		if v.Key == "" || v.Phase == "" {
			continue
		}
		t.targets[v.Key] = v
	}
}

func (t *upgradeTracker) saveLocked() {
	if t.path == "" {
		return
	}
	f := upgradeStateFile{Targets: make([]upgradeTarget, 0, len(t.targets)), SavedAt: time.Now().UTC()}
	for _, v := range t.targets {
		f.Targets = append(f.Targets, v)
	}
	sort.Slice(f.Targets, func(i, j int) bool { return f.Targets[i].Key < f.Targets[j].Key })
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(t.path), 0o700)
	tmp := t.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, t.path)
	}
}

func nowMs() int64 { return time.Now().UnixMilli() }
