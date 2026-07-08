// Package ingest — reload signal helpers.
//
// The hot-reload path is shared between two triggers:
//
//  1. fsnotify filesystem events (adapter_hotload.go)
//  2. Explicit CLI subcommand `fsm-warden rules reload --adapter ...`
//
// Both must atomically swap the Loader's current *Adapter without
// blocking the FSM event loop. The contract here:
//
//   - ReloadAdapter(path) re-reads a specific adapter file, swaps it
//     in under the Loader's RWMutex, and returns the wall-clock
//     duration of the swap.
//   - GetAdapter() returns the active *Adapter for the FSM event
//     loop. The pointer-swap inside the RWMutex means the hot path
//     is a few pointer bytes, never an unbounded read.
//   - NewReloadChannel() returns a buffered channel that the CLI
//     can use to ask the watcher to force an immediate reload
//     (used by `fsm-warden rules reload --adapter <path>` when the
//     user wants the new file applied right now rather than waiting
//     for the next fsnotify event).
//
// These helpers are decoupled from the Loader struct so they can
// be unit-tested with a tempdir adapter file and a deterministic
// signal — no fsnotify goroutine required.
package ingest

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// Reloadable is the minimal interface a hot-reload consumer must
// satisfy. Both *Loader (polling-based) and *FsHotLoader
// (fsnotify-based) implement it, which lets the CLI call
// ReloadAdapter on either type without an import-time cycle.
type Reloadable interface {
	LoadFromFile(path string) error
}

// ReloadAdapter is the public entry point used by both fsnotify
// and the CLI. It wraps Loader.LoadFromFile and stamps the swap
// duration so callers (e2e scripts, tests) can assert "hot reload
// took < 100ms" — the spec.md MVP target for vendor-format changes
// during a live transfusion.
//
// Returns the wall-clock duration of the swap. If the loader is
// nil the call returns an error.
func ReloadAdapter(l Reloadable, path string) (time.Duration, error) {
	if l == nil {
		return 0, fmt.Errorf("reload: nil loader")
	}
	t0 := time.Now()
	err := l.LoadFromFile(path)
	dur := time.Since(t0)
	if err != nil {
		return dur, err
	}
	return dur, nil
}

// GetAdapter is the hot-path accessor. The event loop calls this
// once per event (or once per bucket) and reads the returned
// pointer — which is safe because we never mutate an *Adapter
// after publishing it, only swap the pointer under the Loader's
// RWMutex.
//
// The returned pointer is non-nil iff at least one adapter file
// has been loaded. A nil return means "no adapter; use canonical
// input as-is", which is the same contract as Loader.Current().
func GetAdapter(l *Loader) *Adapter {
	if l == nil {
		return nil
	}
	return l.Current()
}

// ReloadRequest is the unit of work passed from the CLI to the
// running watcher goroutine. The Path field is required; Reason
// is a free-text tag written to logs and the WORM journal (so the
// flying-inspection audit can tell "fsnotify triggered reload"
// from "operator manually reloaded").
type ReloadRequest struct {
	Path   string
	Reason string
}

// ReloadChannel is the buffered channel that the CLI uses to
// "kick" the watcher. Capacity 1: at most one pending reload
// request; additional kicks coalesce (we don't queue redundant
// reloads of the same file).
//
// The channel is owned by the watcher goroutine. Closing it
// signals shutdown.
type ReloadChannel chan ReloadRequest

// NewReloadChannel returns a buffered channel with capacity 1.
func NewReloadChannel() ReloadChannel {
	return make(ReloadChannel, 1)
}

// TrySend is a non-blocking send. Returns true if the request
// was queued, false if the channel was already full and the
// caller gave up. The watcher will pick up the latest queued
// request on its next iteration; intermediate requests coalesce.
func (c ReloadChannel) TrySend(req ReloadRequest) bool {
	if c == nil {
		return false
	}
	select {
	case c <- req:
		return true
	default:
		return false
	}
}

// HotLoadStats is a snapshot of the hot-reload subsystem for
// the diagnostics surface (e2e logs, status JSON).
type HotLoadStats struct {
	ReloadCount      uint64 `json:"reload_count"`
	LastReloadAt     string `json:"last_reload_at,omitempty"`
	LastReloadPath   string `json:"last_reload_path,omitempty"`
	LastReloadReason string `json:"last_reload_reason,omitempty"`
	LastReloadMs     int64  `json:"last_reload_ms,omitempty"`
}

// HotLoadRecorder is a thread-safe accumulator for hot-load
// metrics. The watcher writes on every reload; readers (e2e,
// status JSON) Snapshot() the current state without locking
// contention against the event loop.
//
// Embedding the mutex by value alongside the atomic counter is
// safe in Go 1.22+ as long as the struct is not copied after
// first use; we return *HotLoadRecorder from the constructor so
// copies are not an issue at the API boundary.
type HotLoadRecorder struct {
	count atomic.Uint64

	mu     sync.Mutex
	at     time.Time
	path   string
	reason string
	ms     int64
}

// NewHotLoadRecorder constructs an empty recorder.
func NewHotLoadRecorder() *HotLoadRecorder {
	return &HotLoadRecorder{}
}

// Record stamps a new reload. Safe for concurrent calls.
func (r *HotLoadRecorder) Record(dur time.Duration, path, reason string) {
	if r == nil {
		return
	}
	r.count.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.at = time.Now()
	r.path = path
	r.reason = reason
	r.ms = dur.Milliseconds()
}

// Snapshot returns the current state.
func (r *HotLoadRecorder) Snapshot() HotLoadStats {
	if r == nil {
		return HotLoadStats{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s := HotLoadStats{
		ReloadCount:      r.count.Load(),
		LastReloadPath:   r.path,
		LastReloadReason: r.reason,
		LastReloadMs:     r.ms,
	}
	if !r.at.IsZero() {
		s.LastReloadAt = r.at.UTC().Format(time.RFC3339Nano)
	}
	return s
}

// ReloadTrigger is the public enum used to label the source of
// a reload in the WORM journal. Three values:
//
//   - TriggerFsnotify  — filesystem event from inotify/FSEvents/ReadDirectoryChangesW.
//   - TriggerCLI       — explicit `fsm-warden rules reload --adapter ...`.
//   - TriggerPolling   — fallback when fsnotify is unavailable (e.g. network FS).
type ReloadTrigger string

const (
	TriggerFsnotify ReloadTrigger = "fsnotify"
	TriggerCLI      ReloadTrigger = "cli"
	TriggerPolling  ReloadTrigger = "polling"
)
