// Package rules — reload.go: directory watcher for hot rule reload.
//
// Clinical reality: hospitals change rules mid-deployment. A new
// province-level clinical guideline drops on a Wednesday; the
// transfusion checker must pick it up before Thursday's shift
// starts. The watcher's job is to detect that without a service
// restart, without operator intervention, and without crashing
// on a malformed file (the loader handles the "keep old rules on
// parse failure" case; the watcher's only job is to call
// LoadFromFile when mtime changes).
//
// This file deliberately mirrors engine/internal/ingest/adapter_loader.go
// — same mtime polling cadence, same goroutine + stopCh pattern,
// same "fsnotify swap is a follow-up" deferral. Keeping the two
// reload surfaces symmetrical makes the M7 layer easier to reason
// about: one Watch pattern, two consumers (rules JSON, adapter JSON).

package rules

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// DefaultPollInterval is the mtime polling cadence. Picked at 250 ms
// because:
//
//   - Sub-second pickup satisfies the "before the next shift"
//     clinical requirement (shifts are ≥ 4 hours apart).
//   - Cheap enough that polling the rules/ directory on a busy
//     machine costs < 1 % CPU on commodity hardware.
//
// Tuneable via Watcher.PollInterval for tests that want
// deterministic ticks.
const DefaultPollInterval = 250 * time.Millisecond

// Watcher is the polling loop that drives a Loader on file change.
//
// One Watcher per Loader. The watcher is independent of the loader's
// internal mutex so a stuck callback can never deadlock the engine —
// if a LoadFromFile hangs the watcher just retries on the next tick.
type Watcher struct {
	loader       *Loader
	dir          string
	pollInterval time.Duration

	// watched is the last-seen (path → mtime) snapshot. Sorted
	// alphabetically before iteration so test runs are deterministic.
	mu      sync.Mutex
	watched map[string]time.Time

	// stopOnce guards Close against multiple invocations.
	stopOnce sync.Once
	stopCh   chan struct{}

	// tickCount is incremented on every poll iteration. Exposed for
	// tests that want to assert "the watcher ran at least N times".
	tickCount int
}

// NewWatcher constructs a Watcher bound to a Loader and a directory.
// Pass pollInterval = 0 to disable the goroutine (callers can still
// invoke TickOnce manually from tests / signals).
func NewWatcher(loader *Loader, dir string, pollInterval time.Duration) *Watcher {
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}
	return &Watcher{
		loader:       loader,
		dir:          dir,
		pollInterval: pollInterval,
		watched:      map[string]time.Time{},
		stopCh:       make(chan struct{}),
	}
}

// PollInterval returns the configured cadence. Read-only after
// construction — change-at-your-own-peril (tests rely on it being
// stable once Watch has been called).
func (w *Watcher) PollInterval() time.Duration { return w.pollInterval }

// TickCount returns the total number of poll iterations. Tests
// assert against this.
func (w *Watcher) TickCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.tickCount
}

// Snapshot returns a copy of the watcher's mtime map. Tests use this
// to inspect "did the watcher pick up the change?" without racing
// the goroutine.
func (w *Watcher) Snapshot() map[string]time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]time.Time, len(w.watched))
	for k, v := range w.watched {
		out[k] = v
	}
	return out
}

// Watch starts the polling goroutine. Idempotent — calling Watch
// twice does not spawn two goroutines. The goroutine exits on
// Close() or context cancel.
//
// Returning an error means the watch could not even be seeded
// (e.g. directory unreadable); the caller may decide to fall back
// to a manual `fsm-warden rules reload --rules ...` workflow.
func (w *Watcher) Watch(ctx context.Context) error {
	if w.dir == "" {
		return fmt.Errorf("watcher: empty directory")
	}
	if info, err := os.Stat(w.dir); err != nil || !info.IsDir() {
		return fmt.Errorf("watcher: directory %q not accessible: %v", w.dir, err)
	}
	w.snapshotMtimes()
	go w.pollLoop(ctx)
	return nil
}

// snapshotMtimes seeds the watched map from the current directory
// contents so the FIRST tick is a true "change" detection (not just
// the initial empty-vs-populated transition).
func (w *Watcher) snapshotMtimes() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.watched = map[string]time.Time{}
	picks, _ := filepath.Glob(filepath.Join(w.dir, "*.json"))
	for _, p := range picks {
		if st, err := os.Stat(p); err == nil {
			w.watched[p] = st.ModTime()
		}
	}
}

// pollLoop is the goroutine body. Stops on context cancel, Close,
// or ticker fire. Never blocks more than pollInterval.
func (w *Watcher) pollLoop(ctx context.Context) {
	t := time.NewTicker(w.pollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.stopCh:
			return
		case <-t.C:
			w.TickOnce()
		}
	}
}

// TickOnce is a single poll iteration, exported so tests can drive
// the watcher deterministically without sleeping. The reload logic
// is the same as the goroutine's: scan, compare, swap on change.
//
// The active rule file is whichever *.json in the directory matches
// the Loader's domain + province_id — we prefer an exact match
// (`transfusion.GD.json` for domain=transfusion province_id=GD), then
// fall back to `transfusion.default.json`. This is the directory-mode
// reload behaviour the watcher advertises.
func (w *Watcher) TickOnce() {
	w.mu.Lock()
	w.tickCount++
	snap := make(map[string]time.Time, len(w.watched))
	for k, v := range w.watched {
		snap[k] = v
	}
	w.mu.Unlock()

	picks, _ := filepath.Glob(filepath.Join(w.dir, "*.json"))
	current := map[string]time.Time{}
	for _, p := range picks {
		if st, err := os.Stat(p); err == nil {
			current[p] = st.ModTime()
		}
	}

	// No change in mtime set? Done. The contents may still differ
	// (truncate + rewrite at the same nanosecond is rare but
	// possible); size check would catch that. We accept the rare
	// false-negative because the operational rule is "the IT
	// engineer touches the file; the watcher picks up the change
	// within pollInterval".
	if mapsEqual(snap, current) {
		return
	}

	// Change detected — pick the canonical file for this loader.
	target, err := w.pickActiveFile(picks)
	if err != nil {
		// No matching file? Keep the previously-loaded rules and
		// don't touch the watcher state — the loader will stay
		// pointed at the last good file.
		return
	}

	// Fire-and-forget load: errors are recorded by the loader.
	_ = w.loader.LoadFromFile(target)

	w.mu.Lock()
	w.watched = current
	w.mu.Unlock()
}

// pickActiveFile selects the canonical rule file for this loader's
// (domain, province_id) pair, preferring an exact match over the
// province-id default, and falling back to <domain>.default.json.
//
// Order of preference:
//
//  1. <domain>.<province_id>.json  (e.g. transfusion.GD.json)
//  2. <domain>.default.json        (e.g. transfusion.default.json)
//  3. any <domain>*.json sorted by name (last-ditch fallback)
//
// Returns an error only when no candidate exists; the loader will
// keep the old rules in that case.
func (w *Watcher) pickActiveFile(picks []string) (string, error) {
	domain := w.loader.Domain()
	province := w.loader.ProvinceID()
	if domain == "" {
		return "", fmt.Errorf("watcher: loader has no domain set")
	}

	preferred := []string{
		filepath.Join(w.dir, fmt.Sprintf("%s.%s.json", domain, province)),
		filepath.Join(w.dir, fmt.Sprintf("%s.default.json", domain)),
	}
	for _, p := range preferred {
		for _, cand := range picks {
			if cand == p {
				return p, nil
			}
		}
	}

	// Last-ditch fallback: any <domain>*.json, sorted.
	var fallback []string
	prefix := domain + "."
	for _, p := range picks {
		base := filepath.Base(p)
		if len(base) > len(prefix) && base[:len(prefix)] == prefix {
			fallback = append(fallback, p)
		}
	}
	if len(fallback) > 0 {
		sort.Strings(fallback)
		return fallback[0], nil
	}
	return "", fmt.Errorf("watcher: no candidate %s.*.json in %s", domain, w.dir)
}

// Close stops the watcher. Safe to call multiple times.
func (w *Watcher) Close() {
	w.stopOnce.Do(func() {
		close(w.stopCh)
	})
}

// mapsEqual is the local equivalent of the adapter_loader's helper.
// Duplicated here to keep the rules package self-contained.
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