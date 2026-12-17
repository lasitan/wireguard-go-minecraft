// Package updatefeed keeps one copy of a release's packages on the Master and
// hands it to agents, so hosts that cannot reach GitHub still upgrade and a
// fleet-wide upgrade only pulls each package off the internet once.
//
// Agents never authenticate here with their node token: they receive a ticket
// bound to one release (and only that release's assets) through the control
// channel, which lets a short-lived shell argument carry the permission without
// leaking the token into process listings.
package updatefeed

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/src/update"
)

const (
	// ticketTTL bounds how long an agent may fetch its package after the
	// upgrade was requested.
	ticketTTL = 30 * time.Minute
	// pkgIdle is how long an unused package stays on disk. Packages are removed
	// as soon as every expected agent fetched them (plus pkgSettle), so this is
	// only the backstop for agents that never came back.
	pkgIdle = 20 * time.Minute
	// pkgSettle delays removal after the last expected fetch: retries and
	// overlapping Range requests would otherwise race with the delete.
	pkgSettle  = 2 * time.Minute
	sweepEvery = time.Minute
)

// ErrNotReady means the requested asset is not part of any live ticket.
var ErrNotReady = errors.New("package not available")

// Service is the Master-side package cache.
type Service struct {
	dir string
	now func() time.Time

	mu      sync.Mutex
	entries map[string]*entry  // asset name -> cached file
	tickets map[string]*ticket // ticket id -> release binding
}

type entry struct {
	name string
	// ready is closed once the download finished (path or err is set). Callers
	// that find an entry in progress wait on it instead of downloading again:
	// this is what makes a many-machine upgrade cost a single download.
	ready      chan struct{}
	path       string
	err        error
	served     int
	lastServed time.Time
}

type ticket struct {
	version string
	assets  map[string]update.Asset
	refs    int // machines that were told to use this ticket
	served  int
	issued  time.Time
	expires time.Time
}

// New returns a cache rooted at dir (created on demand).
func New(dir string) *Service {
	return &Service{dir: dir, now: time.Now, entries: map[string]*entry{}, tickets: map[string]*ticket{}}
}

// Dir is the cache directory.
func (s *Service) Dir() string { return s.dir }

// Issue binds a ticket to one release. refs is the number of machines expected
// to fetch through it (0 is treated as 1).
func (s *Service) Issue(rel *update.Release, refs int) string {
	if rel == nil || len(rel.Assets) == 0 {
		return ""
	}
	id := randomID()
	if id == "" {
		return ""
	}
	assets := make(map[string]update.Asset, len(rel.Assets))
	for _, a := range rel.Assets {
		assets[a.Name] = a
	}
	if refs < 1 {
		refs = 1
	}
	now := s.now()
	s.mu.Lock()
	s.tickets[id] = &ticket{version: rel.Version, assets: assets, refs: refs, issued: now, expires: now.Add(ticketTTL)}
	s.mu.Unlock()
	return id
}

// Ensure returns a local path holding the asset, downloading it at most once
// even when many callers ask concurrently.
func (s *Service) Ensure(ctx context.Context, a update.Asset) (string, error) {
	s.mu.Lock()
	e := s.entries[a.Name]
	if e != nil && e.path != "" {
		path := e.path
		s.mu.Unlock()
		return path, nil
	}
	if e != nil && e.err == nil {
		ready := e.ready
		s.mu.Unlock()
		if err := waitFor(ready, ctx); err != nil {
			return "", err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if e.err != nil {
			return "", e.err
		}
		return e.path, nil
	}
	e = &entry{name: a.Name, ready: make(chan struct{})}
	s.entries[a.Name] = e
	s.mu.Unlock()

	path, err := s.fetch(ctx, a)

	s.mu.Lock()
	if err != nil {
		delete(s.entries, a.Name)
		e.err = err
		close(e.ready)
		s.mu.Unlock()
		return "", err
	}
	e.path = path
	e.lastServed = s.now()
	close(e.ready)
	s.mu.Unlock()
	return path, nil
}

// fetch downloads a into the cache and moves it to its final name. update.Download
// verifies the size and sha256 digest the release advertises.
func (s *Service) fetch(ctx context.Context, a update.Asset) (string, error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := update.Download(ctx, a, s.dir, nil)
	if err != nil {
		return "", err
	}
	final := filepath.Join(s.dir, filepath.Base(a.Name))
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return final, nil
}

// ServeHTTP answers GET /api/agent/update/pkg?t=<ticket>&name=<asset>.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("t"))
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if id == "" || name == "" {
		http.Error(w, "ticket and name are required", http.StatusBadRequest)
		return
	}
	asset, err := s.authorise(id, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	path, err := s.Ensure(r.Context(), asset)
	if err != nil {
		http.Error(w, "package download failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "package unavailable", http.StatusBadGateway)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "package unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, asset.Name, st.ModTime(), f)
	s.markServed(id, name)
}

func (s *Service) authorise(id, name string) (update.Asset, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tickets[id]
	if t == nil || s.now().After(t.expires) {
		return update.Asset{}, ErrNotReady
	}
	a, ok := t.assets[name]
	if !ok {
		return update.Asset{}, fmt.Errorf("asset %s is not part of release %s", name, t.version)
	}
	return a, nil
}

func (s *Service) markServed(id, name string) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.tickets[id]; t != nil {
		t.served++
	}
	if e := s.entries[name]; e != nil {
		e.served++
		e.lastServed = now
	}
}

// Sweep drops expired tickets and idle packages. It returns the names removed.
func (s *Service) Sweep(now time.Time) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, t := range s.tickets {
		if now.After(t.expires) {
			delete(s.tickets, id)
		}
	}
	var removed []string
	for name, e := range s.entries {
		if e.path == "" {
			continue
		}
		if !s.done(e, now) {
			continue
		}
		if err := os.Remove(e.path); err != nil && !os.IsNotExist(err) {
			continue
		}
		delete(s.entries, name)
		removed = append(removed, e.path)
	}
	return removed
}

// done reports whether a cached package has outlived its usefulness: every
// expected agent fetched it and the settle delay passed, or nobody touched it
// for pkgIdle.
func (s *Service) done(e *entry, now time.Time) bool {
	if now.Sub(e.lastServed) > pkgIdle {
		return true
	}
	if now.Sub(e.lastServed) < pkgSettle {
		return false
	}
	for _, t := range s.tickets {
		if t.served < t.refs {
			return false // some machine has not fetched yet
		}
	}
	return true
}

// Run sweeps until stop closes.
func (s *Service) Run(stop <-chan struct{}) {
	t := time.NewTicker(sweepEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-t.C:
			for _, p := range s.Sweep(now) {
				fmt.Fprintf(os.Stderr, "lasitan-cluster master: 已删除升级安装包 %s\n", p)
			}
		}
	}
}

// Prune removes leftovers from a previous run, whose tickets are gone.
func (s *Service) Prune() {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		_ = os.Remove(filepath.Join(s.dir, e.Name()))
	}
}

// LocalPackages downloads the packages this host could install (its standalone
// binary and, on Linux, the .deb) and returns their paths. The updater picks
// the one it needs, so a host that turns out to be dpkg-managed still upgrades
// without a second network round trip.
func (s *Service) LocalPackages(ctx context.Context, rel *update.Release) ([]string, error) {
	if rel == nil {
		return nil, errors.New("no release")
	}
	var names []string
	if n, err := update.BinaryAssetName(rel.Version); err == nil {
		names = append(names, n)
	}
	if n, err := update.DebAssetName(rel.Version); err == nil {
		names = append(names, n)
	}
	var paths []string
	var firstErr error
	for _, name := range names {
		a, ok := rel.Asset(name)
		if !ok {
			continue
		}
		p, err := s.Ensure(ctx, a)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		if firstErr == nil {
			firstErr = fmt.Errorf("release %s has no package for this host", rel.Tag)
		}
		return nil, firstErr
	}
	return paths, nil
}

func waitFor(ready <-chan struct{}, ctx context.Context) error {
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}
