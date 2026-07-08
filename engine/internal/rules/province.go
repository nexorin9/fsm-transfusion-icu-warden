// Package rules — province.go: the ProvinceRouter resolves which
// rule file to load for a given (domain, province_id) pair, with a
// well-defined fallback ladder.
//
// Why a router and not just `if province_id == "GD" { ... }`? Because
// the rules ship as data, not code. Adding a new province (广西 / 山东 /
// ...) must NOT require recompiling the engine. The router expresses
// the resolution algorithm in one place — adding a province is then
// "drop a JSON file in rules/", which is exactly the operational
// shape hospitals want.
//
// Resolution order (mirrors reload.go's pickActiveFile):
//
//  1. <rulesDir>/<domain>.<province_id>.json  (e.g. rules/transfusion.GD.json)
//  2. <rulesDir>/<domain>.default.json        (e.g. rules/transfusion.default.json)
//
// If neither exists, the router returns a sentinel error so the
// caller can decide whether to fail fast (CLI: error + exit code 2)
// or fall back to "no rules; pass everything through" (lib: warning).

package rules

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ErrNoRulesFound is returned when no candidate rule file exists
// for the requested (domain, province_id) pair.
var ErrNoRulesFound = errors.New("rules: no rule file found for domain+province")

// ProvinceRouter maintains a one-Loader-per-(domain, province_id)
// cache and exposes the resolution logic used by both the CLI and
// the engine.
//
// Thread-safety: the router holds a sync.RWMutex around the loaders
// map. Reads (Get) take RLock; the loader inside takes its own
// internal lock for the *fsm.Rules pointer swap. Writes (Load /
// Reload) take Lock and create-or-replace a Loader.
//
// The router does NOT own the watcher — callers construct a
// Watcher per Loader if they want hot reload. Splitting the two
// keeps the CLI's `fsm-warden replay` (no watcher) and the long-
// running daemon (with watcher) on the same code path.
type ProvinceRouter struct {
	mu sync.RWMutex

	// rulesDir is the base directory in which <domain>.<province>.json
	// files live. Typically "rules" relative to the project root.
	rulesDir string

	// loaders caches one Loader per (domain, province_id). Lazily
	// created on first Get.
	loaders map[string]*Loader // key = domain + "|" + province_id

	// defaultPoll is the polling cadence applied to Watchers the
	// router spawns via WatchAll. 0 disables polling.
	defaultPoll time.Duration
}

// NewProvinceRouter constructs a router with no loaders yet.
// rulesDir is the directory the router searches for <domain>.<province>.json
// files; pass an absolute path if the CLI's working directory
// cannot be relied on.
func NewProvinceRouter(rulesDir string) *ProvinceRouter {
	return &ProvinceRouter{
		rulesDir:    rulesDir,
		loaders:     map[string]*Loader{},
		defaultPoll: DefaultPollInterval,
	}
}

// RulesDir returns the configured directory.
func (r *ProvinceRouter) RulesDir() string {
	return r.rulesDir
}

// SetPollInterval overrides the default poll cadence used by WatchAll.
// Tests set it to a few ms so the e2e suite can verify "reload fires
// within ≤ 100ms" without sleeping.
func (r *ProvinceRouter) SetPollInterval(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.defaultPoll = d
}

// ResolvePath returns the rule file path that would be loaded for
// the given (domain, province_id) without actually loading it.
// Useful for CLI `fsm-warden rules which` queries.
func (r *ProvinceRouter) ResolvePath(domain, provinceID string) (string, error) {
	if domain == "" {
		return "", fmt.Errorf("rules: domain is required")
	}
	candidates := []string{
		filepath.Join(r.rulesDir, fmt.Sprintf("%s.%s.json", domain, provinceID)),
		filepath.Join(r.rulesDir, fmt.Sprintf("%s.default.json", domain)),
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("%w: domain=%s province=%s dir=%s",
		ErrNoRulesFound, domain, provinceID, r.rulesDir)
}

// Get returns the Loader for the (domain, province_id) pair, loading
// the rule file from disk if this is the first call. Subsequent
// calls return the cached Loader so hot reloads remain in effect.
//
// If the province_id is empty, the router falls back to "DEFAULT".
// This matches the convention in the JSON files where
// province_id="DEFAULT" denotes the 全国 baseline.
func (r *ProvinceRouter) Get(domain, provinceID string) (*Loader, error) {
	if provinceID == "" {
		provinceID = "DEFAULT"
	}
	key := domain + "|" + provinceID

	r.mu.RLock()
	if l, ok := r.loaders[key]; ok {
		r.mu.RUnlock()
		return l, nil
	}
	r.mu.RUnlock()

	path, err := r.ResolvePath(domain, provinceID)
	if err != nil {
		return nil, err
	}

	l := NewLoader(domain, provinceID)
	if err := l.LoadFromFile(path); err != nil {
		return nil, err
	}

	r.mu.Lock()
	// Double-check after acquiring write lock — another goroutine
	// may have raced us.
	if existing, ok := r.loaders[key]; ok {
		r.mu.Unlock()
		return existing, nil
	}
	r.loaders[key] = l
	r.mu.Unlock()
	return l, nil
}

// ReloadAll walks every Loader the router has handed out and calls
// Reload on it. Used by the CLI `fsm-warden rules reload` without a
// specific path — refresh everything that's currently in memory.
func (r *ProvinceRouter) ReloadAll() map[string]error {
	r.mu.RLock()
	out := make(map[string]error, len(r.loaders))
	loaders := make([]*Loader, 0, len(r.loaders))
	for _, l := range r.loaders {
		loaders = append(loaders, l)
	}
	r.mu.RUnlock()

	for _, l := range loaders {
		out[l.Domain()+"|"+l.ProvinceID()] = l.Reload()
	}
	return out
}

// Snapshot returns the JSON-friendly state of every Loader the
// router knows about. Used by the CLI's `fsm-warden rules status`.
type RouterSnapshot struct {
	RulesDir string                    `json:"rules_dir"`
	Loaders  map[string]LoaderSnapshot `json:"loaders"`
}

// LoaderSnapshot is the per-loader view inside RouterSnapshot.
type LoaderSnapshot struct {
	Domain        string    `json:"domain"`
	ProvinceID    string    `json:"province_id"`
	Path          string    `json:"path"`
	Version       string    `json:"version"`
	ActiveVersion string    `json:"active_version"`
	ReloadCount   uint64    `json:"reload_count"`
	LastReloadAt  time.Time `json:"last_reload_at"`
}

// Snapshot returns the JSON-friendly state of every Loader the
// router knows about.
func (r *ProvinceRouter) Snapshot() RouterSnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := RouterSnapshot{
		RulesDir: r.rulesDir,
		Loaders:  make(map[string]LoaderSnapshot, len(r.loaders)),
	}
	for k, l := range r.loaders {
		cur, path := l.Current()
		ver, _ := l.CurrentVersion()
		snap := LoaderSnapshot{
			Domain:        l.Domain(),
			ProvinceID:    l.ProvinceID(),
			Path:          path,
			Version:       ver,
			ActiveVersion: ver,
			ReloadCount:   l.ReloadCount(),
			LastReloadAt:  l.LastReloadAt(),
		}
		if cur != nil {
			snap.ProvinceID = cur.ProvinceID
			snap.ActiveVersion = cur.Version
		}
		out.Loaders[k] = snap
	}
	return out
}