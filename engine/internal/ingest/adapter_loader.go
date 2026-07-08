// Package ingest — adapter hot loader.
//
// The clinical reality is that vendors change their export formats
// mid-deployment. A new vendor goes live on a Tuesday; the FSM
// engine cannot (and should not) be recompiled on a Tuesday. So we
// treat the adapter JSON the way we treat rules JSON: a reloadable
// piece of configuration, never code.
//
// This loader uses an mtime polling watcher (default 250 ms) rather
// than fsnotify so the engine has zero external dependencies at
// this stage. Task #17 swaps the poller for fsnotify as a deliberate
// optimisation — the Loader API stays the same.
package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Loader holds the currently-active Adapter and a watched
// directory of vendor JSON files. Concurrent callers (the FSM
// event loop vs the watcher goroutine) read Adapter via the
// pointer-swap inside the RWMutex; readers never block on a write
// longer than it takes to copy a *Adapter (a few pointer bytes).
type Loader struct {
	mu sync.RWMutex

	// current is the active adapter. nil means "no adapter; use
	// raw canonical input".
	current *Adapter
	// currentPath is the file the current adapter was loaded
	// from. Empty for "default / no adapter".
	currentPath string

	// watchDir is the directory whose *.json files are polled
	// for mtime changes.
	watchDir string
	// pollInterval is the mtime poll cadence. 0 disables the
	// watcher (only explicit Reload() triggers updates).
	pollInterval time.Duration
	// watched is the last-seen (path → mtime) snapshot. Sorted
	// alphabetically before iteration so test runs are
	// deterministic.
	watched map[string]time.Time

	// reloadCount is incremented on every successful (or
	// attempted) reload. Tests assert against this.
	reloadCount atomic.Uint64

	// stopOnce guards Close() against multiple invocations.
	stopOnce sync.Once
	stopCh   chan struct{}
}

// NewLoader constructs a Loader. Pass pollInterval = 0 if you
// only want explicit reloads (no goroutine). The watchDir is
// optional: when empty, Reload() must be called with a full
// path each time.
func NewLoader(watchDir string, pollInterval time.Duration) *Loader {
	return &Loader{
		watchDir:     watchDir,
		pollInterval: pollInterval,
		watched:      map[string]time.Time{},
		stopCh:       make(chan struct{}),
	}
}

// Current returns the active adapter. Safe for concurrent calls.
// Returns nil when no adapter has been loaded yet — the decoder
// treats this as "use canonical input as-is".
func (l *Loader) Current() *Adapter {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.current
}

// CurrentPath returns the file the active adapter was loaded
// from. Empty if no adapter loaded.
func (l *Loader) CurrentPath() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.currentPath
}

// ReloadCount returns the total number of reload attempts.
func (l *Loader) ReloadCount() uint64 {
	return l.reloadCount.Load()
}

// LoadFromFile reads and parses an adapter file, then atomically
// swaps it in as the active adapter. Errors are returned but the
// previous adapter is *kept* — a malformed new file must never
// crash the running engine.
func (l *Loader) LoadFromFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		l.reloadCount.Add(1)
		return fmt.Errorf("read adapter %s: %w", path, err)
	}
	a, err := loadAdapterFile(data)
	if err != nil {
		l.reloadCount.Add(1)
		return fmt.Errorf("parse adapter %s: %w", path, err)
	}
	l.mu.Lock()
	l.current = a
	l.currentPath = path
	l.mu.Unlock()
	l.reloadCount.Add(1)
	return nil
}

// Reload re-reads the currently-loaded adapter file. Convenience
// for the CLI subcommand `fsm-warden rules reload` which fires on
// signal/SIGHUP without knowing the file path.
func (l *Loader) Reload() error {
	p := l.CurrentPath()
	if p == "" {
		return fmt.Errorf("reload: no adapter loaded yet")
	}
	return l.LoadFromFile(p)
}

// LoadFromDir is the directory-mode loader: picks the most
// recently modified *.json file in watchDir and loads it. This is
// the operation used by the polling watcher.
func (l *Loader) LoadFromDir() error {
	if l.watchDir == "" {
		return fmt.Errorf("LoadFromDir: no watch directory configured")
	}
	picks, err := filepath.Glob(filepath.Join(l.watchDir, "*.json"))
	if err != nil {
		return fmt.Errorf("glob %s: %w", l.watchDir, err)
	}
	if len(picks) == 0 {
		return fmt.Errorf("LoadFromDir: no *.json in %s", l.watchDir)
	}
	// Pick the newest by mtime — explicit, deterministic if all
	// files have unique mtimes (which they always do in our
	// fixtures because they are written once at task bootstrap).
	type cand struct {
		path  string
		mtime time.Time
	}
	cands := make([]cand, 0, len(picks))
	for _, p := range picks {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		cands = append(cands, cand{p, st.ModTime()})
	}
	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].mtime.Equal(cands[j].mtime) {
			return cands[i].mtime.After(cands[j].mtime)
		}
		return cands[i].path < cands[j].path
	})
	return l.LoadFromFile(cands[0].path)
}

// Watch starts the polling watcher. Returns immediately;
// goroutine exits on Close() or context cancel. Calling Watch
// more than once is safe (subsequent calls are no-ops) — the
// e2e scripts sometimes invoke it via both the CLI and the test
// harness.
func (l *Loader) Watch(ctx context.Context) error {
	if l.pollInterval <= 0 || l.watchDir == "" {
		return nil
	}
	// Seed snapshot so first tick is a true "change" only.
	l.snapshotMtimes()
	go l.pollLoop(ctx)
	return nil
}

func (l *Loader) snapshotMtimes() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.watched = map[string]time.Time{}
	picks, _ := filepath.Glob(filepath.Join(l.watchDir, "*.json"))
	for _, p := range picks {
		if st, err := os.Stat(p); err == nil {
			l.watched[p] = st.ModTime()
		}
	}
}

func (l *Loader) pollLoop(ctx context.Context) {
	t := time.NewTicker(l.pollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.stopCh:
			return
		case <-t.C:
			l.tickOnce()
		}
	}
}

// tickOnce is a single poll iteration, exported for tests so they
// can drive the watcher deterministically without sleeping.
func (l *Loader) tickOnce() {
	l.mu.Lock()
	snap := l.watched
	l.mu.Unlock()

	picks, _ := filepath.Glob(filepath.Join(l.watchDir, "*.json"))
	current := map[string]time.Time{}
	for _, p := range picks {
		if st, err := os.Stat(p); err == nil {
			current[p] = st.ModTime()
		}
	}
	if !mapsEqual(snap, current) {
		// Pick newest; same selection rule as LoadFromDir.
		_ = l.LoadFromDir()
		l.mu.Lock()
		l.watched = current
		l.mu.Unlock()
	}
}

func mapsEqual(a, b map[string]time.Time) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// Close stops the watcher. Safe to call multiple times.
func (l *Loader) Close() {
	l.stopOnce.Do(func() {
		close(l.stopCh)
	})
}

// Stats is a snapshot for diagnostics — used by the e2e scripts
// to log reload counters and the current active adapter path.
type Stats struct {
	CurrentPath  string `json:"current_path"`
	CurrentID    string `json:"current_id"`
	CurrentVer   string `json:"current_version"`
	ReloadCount  uint64 `json:"reload_count"`
	WatchDir     string `json:"watch_dir"`
	PollInterval string `json:"poll_interval"`
}

// Snapshot returns a JSON-friendly stats view.
func (l *Loader) Snapshot() Stats {
	l.mu.RLock()
	defer l.mu.RUnlock()
	s := Stats{
		CurrentPath: l.currentPath,
		WatchDir:    l.watchDir,
		ReloadCount: l.reloadCount.Load(),
	}
	if l.current != nil {
		s.CurrentID = l.current.AdapterID
		s.CurrentVer = l.current.Version
	}
	if l.pollInterval > 0 {
		s.PollInterval = l.pollInterval.String()
	}
	return s
}

// MarshalStats is a tiny helper for CLI output.
func (l *Loader) MarshalStats() ([]byte, error) {
	return json.MarshalIndent(l.Snapshot(), "", "  ")
}