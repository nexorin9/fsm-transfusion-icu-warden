// Tests for the fsnotify-based hot-reload watcher.
//
// These tests live in the `ingest` package (not `ingest_test`)
// so we can drive the watcher's internal loop deterministically
// without exposing its goroutine plumbing. The fsnotify
// integration is tested end-to-end with a real tempdir + real
// filesystem events — no mocking — because the contract we care
// about ("the OS told us about a file change; we re-read it
// within 100 ms") is fundamentally a property of the OS + the
// fsnotify library, not of our code.
package ingest

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

// TestFsHotLoader_BasicReload — write v1, start the watcher,
// write v2, wait for the swap. Asserts:
//
//   - v1 was loaded at start (Current().AdapterID == "v1").
//   - After v2 is on disk, Current().AdapterID flips to "v2"
//     within 1 second.
//   - ReloadCount() == 2 (initial + fsnotify-driven).
//   - Stats().LastReloadMs < 100 (spec target).
func TestFsHotLoader_BasicReload(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "vendor_x.json")
	if err := os.WriteFile(path, []byte(`{"adapter_id":"v1","version":"v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	stats := NewHotLoadRecorder()
	hot := NewFsHotLoader(tmp, path, stats)
	defer hot.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := hot.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if got := hot.Current().AdapterID; got != "v1" {
		t.Fatalf("initial id = %q want v1", got)
	}

	// Sleep > 1s to guarantee mtime bumps even on coarse
	// filesystems. The fsnotify event itself is independent of
	// mtime, but on some platforms fsnotify coalesces events
	// that arrive within ~50ms of each other.
	time.Sleep(1100 * time.Millisecond)
	if err := os.WriteFile(path, []byte(`{"adapter_id":"v2","version":"v2"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Poll up to 1.5s for the swap. fsnotify latency on Linux
	// is sub-millisecond; on macOS FSEvents can take up to ~30ms
	// in the worst case. We give it 50x headroom.
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if hot.Current().AdapterID == "v2" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if got := hot.Current().AdapterID; got != "v2" {
		t.Fatalf("fsnotify did not pick up v2: got %q (reload_count=%d)",
			got, hot.ReloadCount())
	}

	if rc := hot.ReloadCount(); rc < 2 {
		t.Errorf("ReloadCount = %d (want >= 2: initial + fsnotify-driven)", rc)
	}

	// Stats() must record the fsnotify reload, with a duration
	// below the spec.md 100ms target.
	s := stats.Snapshot()
	if s.LastReloadMs >= 100 {
		t.Errorf("LastReloadMs = %d (want < 100ms; spec.md MVP)", s.LastReloadMs)
	}
	if s.LastReloadReason == "" {
		t.Errorf("LastReloadReason empty (expected fsnotify:* prefix)")
	}
}

// TestFsHotLoader_FiltersUnrelatedFiles — only the explicitPath
// file should be reloaded; other *.json files in the same
// directory must be ignored. This protects against
// "vendor dropped a swap file in the same directory and we
// picked it up by accident".
func TestFsHotLoader_FiltersUnrelatedFiles(t *testing.T) {
	tmp := t.TempDir()
	primary := filepath.Join(tmp, "primary.json")
	other := filepath.Join(tmp, "decoy.json")
	if err := os.WriteFile(primary, []byte(`{"adapter_id":"primary_v1","version":"v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte(`{"adapter_id":"decoy_v1","version":"v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	stats := NewHotLoadRecorder()
	hot := NewFsHotLoader(tmp, primary, stats)
	defer hot.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := hot.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Bump decoy file. The watcher should ignore it.
	time.Sleep(1100 * time.Millisecond)
	if err := os.WriteFile(other, []byte(`{"adapter_id":"decoy_v2","version":"v2"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Give the watcher a chance to (incorrectly) reload.
	time.Sleep(200 * time.Millisecond)

	if got := hot.Current().AdapterID; got != "primary_v1" {
		t.Errorf("decoy file leaked into primary loader: got %q", got)
	}

	// Now bump the primary file and assert the swap.
	time.Sleep(1100 * time.Millisecond)
	if err := os.WriteFile(primary, []byte(`{"adapter_id":"primary_v2","version":"v2"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if hot.Current().AdapterID == "primary_v2" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if got := hot.Current().AdapterID; got != "primary_v2" {
		t.Fatalf("primary file did not reload: got %q", got)
	}
}

// TestFsHotLoader_BadFileKeepsPrevious — a malformed file must
// NOT blank the running adapter. The watcher must keep serving
// the last good version.
func TestFsHotLoader_BadFileKeepsPrevious(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "vendor_y.json")
	if err := os.WriteFile(path, []byte(`{"adapter_id":"good","version":"v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	stats := NewHotLoadRecorder()
	hot := NewFsHotLoader(tmp, path, stats)
	defer hot.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := hot.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if got := hot.Current().AdapterID; got != "good" {
		t.Fatalf("initial id = %q", got)
	}

	time.Sleep(1100 * time.Millisecond)
	if err := os.WriteFile(path, []byte(`{not-valid-json`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Allow the watcher to (try to) reload.
	time.Sleep(300 * time.Millisecond)

	if got := hot.Current().AdapterID; got != "good" {
		t.Errorf("bad file clobbered previous adapter: got %q", got)
	}
}

// TestFsHotLoader_VendorSwapProducesSameCanonical — the spec.md
// MVP story for the schema-adapter hot load: write vendor_a,
// load it, normalise a sample, write vendor_b (same business
// event, different field names), let fsnotify swap, normalise
// the same sample, and assert both normalisations agree on
// patient_placeholder, event_type, timestamp.
func TestFsHotLoader_VendorSwapProducesSameCanonical(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "vendor.json")

	v1 := []byte(`{
		"adapter_id": "vendor_a",
		"version": "v1",
		"field_map": {
			"patientId": "patient_placeholder",
			"evtType":  "event_type",
			"evtTime":  "timestamp"
		},
		"enum_map": {
			"event_type": { "PRECHECK": "precheck" }
		}
	}`)
	v2 := []byte(`{
		"adapter_id": "vendor_b",
		"version": "v1",
		"field_map": {
			"PatientId":  "patient_placeholder",
			"EventCode":  "event_type",
			"EventTime":  "timestamp"
		},
		"enum_map": {
			"event_type": { "pre-check": "precheck" }
		}
	}`)

	// Start with vendor_a on disk.
	if err := os.WriteFile(path, v1, 0o644); err != nil {
		t.Fatal(err)
	}

	stats := NewHotLoadRecorder()
	hot := NewFsHotLoader(tmp, path, stats)
	defer hot.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := hot.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Sample row in vendor_a naming.
	rowA := []byte(`{"patientId":"<P-EXAMPLE-001>","evtType":"PRECHECK","evtTime":"2026-07-01T08:30:00+08:00"}`)

	cur := hot.Current()
	if cur == nil {
		t.Fatal("nil adapter after start")
	}
	outA, err := cur.Apply(rowA)
	if err != nil {
		t.Fatalf("vendor_a apply: %v", err)
	}

	// Switch the on-disk file to vendor_b. Same logical event
	// in different field naming.
	time.Sleep(1100 * time.Millisecond)
	if err := os.WriteFile(path, v2, 0o644); err != nil {
		t.Fatal(err)
	}

	// Sample row in vendor_b naming.
	rowB := []byte(`{"PatientId":"<P-EXAMPLE-001>","EventCode":"pre-check","EventTime":"2026-07-01T08:30:00+08:00"}`)

	// Wait for the swap.
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if hot.Current().AdapterID == "vendor_b" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if got := hot.Current().AdapterID; got != "vendor_b" {
		t.Fatalf("vendor_b not loaded: got %q", got)
	}

	outB, err := hot.Current().Apply(rowB)
	if err != nil {
		t.Fatalf("vendor_b apply: %v", err)
	}

	// The two canonical outputs must be byte-identical: that
	// is the whole point of the adapter layer.
	if !bytes.Equal(outA, outB) {
		t.Fatalf("vendor_a and vendor_b canonical outputs differ:\n  A: %s\n  B: %s", outA, outB)
	}
}

// TestFsHotLoader_ReloadChanForceReload — the CLI uses the
// reload channel to force an immediate reload. This path is
// independent of fsnotify and works even when the file on disk
// hasn't changed (the CLI uses it to confirm a successful
// "rules reload --adapter" without waiting for the kernel).
func TestFsHotLoader_ReloadChanForceReload(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "vendor_z.json")
	if err := os.WriteFile(path, []byte(`{"adapter_id":"z_v1","version":"v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	stats := NewHotLoadRecorder()
	hot := NewFsHotLoader(tmp, path, stats)
	defer hot.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := hot.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	preCount := hot.ReloadCount()

	// Kick the reload channel directly.
	hot.ReloadChan() <- path

	// Wait briefly for the goroutine to drain.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if hot.ReloadCount() > preCount {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if got := hot.ReloadCount(); got <= preCount {
		t.Errorf("reload channel did not trigger reload: count=%d (was %d)", got, preCount)
	}

	if got := stats.Snapshot().LastReloadReason; got != "cli" {
		t.Errorf("LastReloadReason = %q (want \"cli\")", got)
	}
}

// TestFsHotLoader_StartIdempotent — calling Start twice must not
// spawn a second watcher goroutine.
func TestFsHotLoader_StartIdempotent(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "vendor_w.json")
	if err := os.WriteFile(path, []byte(`{"adapter_id":"w_v1","version":"v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	stats := NewHotLoadRecorder()
	hot := NewFsHotLoader(tmp, path, stats)
	defer hot.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := hot.Start(ctx); err != nil {
		t.Fatalf("first Start: %v", err)
	}
	if err := hot.Start(ctx); err != nil {
		t.Errorf("second Start returned error: %v", err)
	}
	if err := hot.Start(ctx); err != nil {
		t.Errorf("third Start returned error: %v", err)
	}
}

// TestFsHotLoader_StopIsSafe — calling Stop multiple times
// must not panic.
func TestFsHotLoader_StopIsSafe(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "vendor_stop.json")
	if err := os.WriteFile(path, []byte(`{"adapter_id":"stop_v1","version":"v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	stats := NewHotLoadRecorder()
	hot := NewFsHotLoader(tmp, path, stats)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := hot.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	hot.Stop()
	hot.Stop() // must not panic
	hot.Stop() // ditto
}

// TestReloadSignal_ReloadAdapterRecordsDuration — the ReloadAdapter
// helper must return a non-negative duration.
func TestReloadSignal_ReloadAdapterRecordsDuration(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "vendor_signal.json")
	if err := os.WriteFile(path, []byte(`{"adapter_id":"sig_v1","version":"v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	ldr := NewLoader("", 0)
	defer ldr.Close()
	if err := ldr.LoadFromFile(path); err != nil {
		t.Fatal(err)
	}

	dur, err := ReloadAdapter(ldr, path)
	if err != nil {
		t.Fatalf("ReloadAdapter: %v", err)
	}
	if dur < 0 {
		t.Errorf("negative duration: %v", dur)
	}
}

// TestReloadSignal_NilLoader — ReloadAdapter on a nil loader
// must return an error and zero duration, not panic.
func TestReloadSignal_NilLoader(t *testing.T) {
	dur, err := ReloadAdapter(nil, "anything.json")
	if err == nil {
		t.Errorf("expected error from nil loader")
	}
	if dur != 0 {
		t.Errorf("nil loader duration = %v, want 0", dur)
	}
}

// TestReloadSignal_TrySendCoalesces — TrySend on a full channel
// returns false but does not block.
func TestReloadSignal_TrySendCoalesces(t *testing.T) {
	ch := NewReloadChannel()
	if !ch.TrySend(ReloadRequest{Path: "/tmp/a", Reason: "first"}) {
		t.Errorf("first TrySend should succeed")
	}
	// Channel is now full. Second send should fail (return
	// false) but not block.
	done := make(chan bool, 1)
	go func() {
		ok := ch.TrySend(ReloadRequest{Path: "/tmp/b", Reason: "second"})
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Errorf("second TrySend on full channel returned true")
		}
	case <-time.After(100 * time.Millisecond):
		t.Errorf("TrySend blocked on full channel")
	}
}

// TestFsnotifyLibrarySmokeTest — guard against an fsnotify
// upgrade silently breaking the watcher. We just verify that
// the library is importable and that a basic watcher can
// observe a write on a tempdir.
func TestFsnotifyLibrarySmokeTest(t *testing.T) {
	tmp := t.TempDir()
	w, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	defer w.Close()
	if err := w.Add(tmp); err != nil {
		t.Fatalf("Add: %v", err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = os.WriteFile(filepath.Join(tmp, "smoke.txt"), []byte("ok"), 0o644)
	}()
	var fired atomic.Bool
	select {
	case ev := <-w.Events:
		fired.Store(true)
		t.Logf("smoke event: name=%s op=%s", ev.Name, ev.Op)
	case err := <-w.Errors:
		t.Errorf("watcher error: %v", err)
	case <-time.After(2 * time.Second):
		t.Errorf("fsnotify did not fire within 2s")
	}
	if !fired.Load() {
		t.Errorf("event flag not set")
	}
}
