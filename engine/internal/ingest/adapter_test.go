package ingest

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// vendorARowOne is the *Vendor A* (camelCase / uppercase enum) shape
// for the spec transfusion sample event. Same business event as
// vendorBRowOne, different field names + enum spellings.
//
// NOTE: domain is set explicitly so the adapter's per-vendor
// defaults ("transfusion" for vendor_a, "icu" for vendor_b) do
// not poison the byte-equality assertion. Defaults only matter
// in the wild where the vendor sometimes omits domain — they are
// not part of the canonicalisation contract for this test.
const vendorARowOne = `{"domain":"transfusion","patientId":"<P-EXAMPLE-001>","opId":"<OP-001>","devId":"<DEV-001>","evtType":"PRECHECK","evtTime":"2026-07-01T08:30:00+08:00","transfusion":{"BloodType":"A","RhFactor":"+","LotNo":"<EXAMPLE_LOT>"}}`

// vendorBRowOne is the *Vendor B* (PascalCase / hyphen-enum) shape
// for the same business event.
const vendorBRowOne = `{"domain":"transfusion","PatientId":"<P-EXAMPLE-001>","PractId":"<OP-001>","DevId":"<DEV-001>","EventCode":"pre-check","EventTime":"2026-07-01T08:30:00+08:00","transfusion":{"ABOType":"A","Rhesus":"+","LotNumber":"<EXAMPLE_LOT>"}}`

// Two ICU events with the same logical content.
const vendorARowICU = `{"domain":"icu","patientId":"<P-EXAMPLE-001>","devId":"<DEV-002>","evtType":"SAMPLE_COLLECTED","evtTime":"2026-07-01T08:35:00+08:00","icu":{"SampleKind":"vital_sign","VitalKey":"hr","VitalValue":78,"UnitName":"bpm"}}`
const vendorBRowICU = `{"domain":"icu","PatientId":"<P-EXAMPLE-001>","DevId":"<DEV-002>","EventCode":"sample-collected","EventTime":"2026-07-01T08:35:00+08:00","icu":{"SampleClass":"vital_sign","VitalName":"hr","Measured":78,"UnitText":"bpm"}}`

// loadAdapter is a small helper for tests — reads adapter JSON from
// the repo-root rules/ tree.
func loadAdapter(t *testing.T, vendor string) *Adapter {
	t.Helper()
	root := findRepoRoot(t)
	path := filepath.Join(root, "rules", "schema_adapter", "vendor_"+vendor+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	a, err := loadAdapterFile(data)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return a
}

// findRepoRoot walks up from the test binary's CWD until it finds
// go.mod — keeps the tests hermetic regardless of which package
// runs them.
func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Dir(dir) // engine/ → repo root
		}
		p := filepath.Dir(dir)
		if p == dir {
			break
		}
		dir = p
	}
	t.Fatalf("could not find repo root from %s", dir)
	return ""
}

// TestAdapter_Apply_NormalisesToSameCanonical asserts the contract
// that makes the whole adapter layer worthwhile: vendor_a and
// vendor_b, given the *same business event* in their respective
// field-naming conventions, normalise to byte-identical canonical
// JSON.
func TestAdapter_Apply_NormalisesToSameCanonical(t *testing.T) {
	a := loadAdapter(t, "a")
	b := loadAdapter(t, "b")

	// Apply each adapter to its respective vendor-flavoured row.
	outA, err := a.Apply([]byte(vendorARowOne))
	if err != nil {
		t.Fatalf("vendor_a apply: %v", err)
	}
	outB, err := b.Apply([]byte(vendorBRowOne))
	if err != nil {
		t.Fatalf("vendor_b apply: %v", err)
	}

	if !bytes.Equal(outA, outB) {
		t.Fatalf("vendor_a and vendor_b canonical outputs differ:\n  A: %s\n  B: %s", outA, outB)
	}

	// The canonical output must be parseable back into Event.
	var ev Event
	if err := jsonUnmarshal(outA, &ev); err != nil {
		t.Fatalf("canonical not parseable as Event: %v\nraw=%s", err, outA)
	}
	if ev.PatientPH != "<P-EXAMPLE-001>" {
		t.Errorf("patient_placeholder: %q", ev.PatientPH)
	}
	if ev.EventType != "precheck" {
		t.Errorf("event_type: %q", ev.EventType)
	}
	if ev.OperatorPH != "<OP-001>" {
		t.Errorf("operator_id_placeholder: %q", ev.OperatorPH)
	}
	if ev.Transfusion == nil || ev.Transfusion.ABO != "A" {
		t.Errorf("transfusion payload: %+v", ev.Transfusion)
	}
}

// TestAdapter_Apply_ICUFlowEquivalence is the same equality
// assertion for ICU events — important because the nested_map path
// is structurally different from the top-level rename path.
func TestAdapter_Apply_ICUFlowEquivalence(t *testing.T) {
	a := loadAdapter(t, "a")
	b := loadAdapter(t, "b")

	outA, err := a.Apply([]byte(vendorARowICU))
	if err != nil {
		t.Fatalf("vendor_a apply icu: %v", err)
	}
	outB, err := b.Apply([]byte(vendorBRowICU))
	if err != nil {
		t.Fatalf("vendor_b apply icu: %v", err)
	}
	if !bytes.Equal(outA, outB) {
		t.Fatalf("ICU canonical differ:\n  A: %s\n  B: %s", outA, outB)
	}
	var ev Event
	if err := jsonUnmarshal(outA, &ev); err != nil {
		t.Fatalf("icu canonical parse: %v", err)
	}
	if ev.Domain != DomainICU {
		t.Errorf("icu domain: %q", ev.Domain)
	}
	if ev.ICU == nil || ev.ICU.Value != 78 || ev.ICU.VitalSign != "hr" {
		t.Errorf("icu payload: %+v", ev.ICU)
	}
}

// TestAdapter_Apply_DefaultsFillsMissingButNotEmpty verifies the
// "presence vs absence" distinction in Apply(): defaults only fire
// when the canonical key is entirely missing.
func TestAdapter_Apply_DefaultsFillsMissingButNotEmpty(t *testing.T) {
	a := loadAdapter(t, "a")
	// Vendor A defines `defaults.domain = "transfusion"`.
	// Case 1: no domain field at all → default kicks in.
	out, err := a.Apply([]byte(`{"patientId":"<P>","opId":"<OP>","evtType":"PRECHECK","evtTime":"2026-07-01T08:30:00+08:00"}`))
	if err != nil {
		t.Fatalf("apply no-domain: %v", err)
	}
	if !bytes.Contains(out, []byte(`"domain":"transfusion"`)) {
		t.Errorf("default domain not injected: %s", out)
	}
	// Case 2: explicit empty domain → default MUST NOT overwrite.
	out, err = a.Apply([]byte(`{"domain":"","patientId":"<P>","opId":"<OP>","evtType":"PRECHECK","evtTime":"2026-07-01T08:30:00+08:00"}`))
	if err != nil {
		t.Fatalf("apply empty-domain: %v", err)
	}
	if !bytes.Contains(out, []byte(`"domain":""`)) {
		t.Errorf("empty domain was overwritten by default: %s", out)
	}
}

// TestAdapter_Apply_CollisionDetected — two source fields mapping
// to the same canonical key must fail loud, not silently lose data.
func TestAdapter_Apply_CollisionDetected(t *testing.T) {
	a := &Adapter{
		AdapterID: "test-collision",
		FieldMap:  map[string]string{"foo": "patient_placeholder", "bar": "patient_placeholder"},
	}
	_, err := a.Apply([]byte(`{"foo":"<P1>","bar":"<P2>","evtType":"X","evtTime":"2026-07-01T08:30:00+08:00"}`))
	if err == nil {
		t.Fatalf("expected collision error, got nil")
	}
	if !strings.Contains(err.Error(), "collision") {
		t.Errorf("error did not mention collision: %v", err)
	}
}

// TestAdapter_Apply_NilIsNoop protects the common "no adapter loaded
// yet" path used by tests and early-boot.
func TestAdapter_Apply_NilIsNoop(t *testing.T) {
	var a *Adapter
	out, err := a.Apply([]byte(`{"patient_placeholder":"<P>"}`))
	if err != nil {
		t.Fatalf("nil adapter: %v", err)
	}
	if !bytes.Equal(out, []byte(`{"patient_placeholder":"<P>"}`)) {
		t.Errorf("nil adapter changed input: %s", out)
	}
}

// TestLoader_LoadFromFile picks up the on-disk adapter file and
// makes Current() return a non-nil, well-formed Adapter.
func TestLoader_LoadFromFile(t *testing.T) {
	root := findRepoRoot(t)
	path := filepath.Join(root, "rules", "schema_adapter", "vendor_a.json")
	ldr := NewLoader("", 0)
	defer ldr.Close()
	if err := ldr.LoadFromFile(path); err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	cur := ldr.Current()
	if cur == nil || cur.AdapterID != "vendor_a" {
		t.Fatalf("Current() = %v", cur)
	}
	if ldr.CurrentPath() != path {
		t.Errorf("CurrentPath() = %q want %q", ldr.CurrentPath(), path)
	}
	if ldr.ReloadCount() != 1 {
		t.Errorf("ReloadCount = %d want 1", ldr.ReloadCount())
	}
}

// TestLoader_HotReload_TickOnceDetectsMtimeChange exercises the
// hot-reload primitive directly: write a file, snapshot mtimes,
// write the same file with a different adapter_id, then drive
// tickOnce() once. We use tickOnce instead of Watch() so the
// test is deterministic — Watch() spawns a goroutine whose
// snapshot timing races with the test's own WriteFile.
func TestLoader_HotReload_TickOnceDetectsMtimeChange(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "vendor_watch.json")
	v1 := []byte(`{"adapter_id":"watch_v1","version":"v1","field_map":{"foo":"patient_placeholder"}}`)
	if err := os.WriteFile(path, v1, 0o644); err != nil {
		t.Fatal(err)
	}
	ldr := NewLoader(tmp, 0) // polling disabled — we drive tickOnce manually
	defer ldr.Close()
	if err := ldr.LoadFromFile(path); err != nil {
		t.Fatal(err)
	}
	if got := ldr.Current().AdapterID; got != "watch_v1" {
		t.Fatalf("initial id = %q", got)
	}
	ldr.snapshotMtimes()

	// Sleep > 1s to guarantee mtime bumps even on coarse-resolution
	// filesystems (some platforms round mtime to the nearest second).
	time.Sleep(1100 * time.Millisecond)
	v2 := []byte(`{"adapter_id":"watch_v2","version":"v2","field_map":{"bar":"patient_placeholder"}}`)
	if err := os.WriteFile(path, v2, 0o644); err != nil {
		t.Fatal(err)
	}
	ldr.tickOnce() // drives exactly one poll iteration

	if got := ldr.Current().AdapterID; got != "watch_v2" {
		t.Fatalf("tickOnce did not pick up v2: got %q (reload_count=%d)",
			got, ldr.ReloadCount())
	}
}

// TestLoader_HotReload_WatcherGoroutine exercises the goroutine
// path end-to-end. It is slower (relies on Watch's polling loop)
// but is the safety net for the production use case.
func TestLoader_HotReload_WatcherGoroutine(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "vendor_watch.json")
	if err := os.WriteFile(path, []byte(`{"adapter_id":"gv1","version":"v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ldr := NewLoader(tmp, 30*time.Millisecond)
	defer ldr.Close()
	if err := ldr.LoadFromFile(path); err != nil {
		t.Fatal(err)
	}
	if got := ldr.Current().AdapterID; got != "gv1" {
		t.Fatalf("initial id = %q", got)
	}
	// Start Watch FIRST so its internal snapshot captures the v1 mtime.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := ldr.Watch(ctx); err != nil {
		t.Fatal(err)
	}
	// Now bump mtime and write v2.
	time.Sleep(1100 * time.Millisecond)
	if err := os.WriteFile(path, []byte(`{"adapter_id":"gv2","version":"v2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Poll up to ~3s for the swap (loader poll interval is 30ms).
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ldr.Current().AdapterID == "gv2" {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("watcher goroutine did not pick up v2: got %q", ldr.Current().AdapterID)
}

// TestLoader_BadFileKeepsPrevious — a malformed adapter file must
// not blank the running adapter. This is the safety property.
func TestLoader_BadFileKeepsPrevious(t *testing.T) {
	root := findRepoRoot(t)
	good := filepath.Join(root, "rules", "schema_adapter", "vendor_a.json")
	ldr := NewLoader("", 0)
	defer ldr.Close()
	if err := ldr.LoadFromFile(good); err != nil {
		t.Fatal(err)
	}
	if ldr.Current() == nil {
		t.Fatal("nil before bad load")
	}
	// Write a deliberately broken JSON to a sibling path.
	tmp := t.TempDir()
	bad := filepath.Join(tmp, "broken.json")
	if err := os.WriteFile(bad, []byte(`{not-json`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ldr.LoadFromFile(bad); err == nil {
		t.Fatal("expected error from broken file")
	}
	if ldr.Current() == nil || ldr.Current().AdapterID != "vendor_a" {
		t.Fatalf("previous adapter lost after bad load: %v", ldr.Current())
	}
}

// TestLoader_LoadFromDir_PicksNewest ensures the dir-mode picker
// resolves to the most-recently-modified *.json file.
func TestLoader_LoadFromDir_PicksNewest(t *testing.T) {
	tmp := t.TempDir()
	old := filepath.Join(tmp, "old.json")
	newer := filepath.Join(tmp, "newer.json")
	if err := os.WriteFile(old, []byte(`{"adapter_id":"old","version":"v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := os.WriteFile(newer, []byte(`{"adapter_id":"newer","version":"v2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ldr := NewLoader(tmp, 0)
	defer ldr.Close()
	if err := ldr.LoadFromDir(); err != nil {
		t.Fatal(err)
	}
	if got := ldr.Current().AdapterID; got != "newer" {
		t.Fatalf("LoadFromDir picked %q want newer", got)
	}
}

// TestAdapter_Apply_EnumRewritesUnknownsStaysAsIs verifies the
// enum_map behaviour: only values in the enum table are rewritten;
// everything else passes through unchanged. This is the contract
// that lets us safely add new enum values to a vendor without
// breaking unknown values on the engine side.
func TestAdapter_Apply_EnumRewritesUnknownsStaysAsIs(t *testing.T) {
	a := &Adapter{
		AdapterID: "test-enum",
		EnumMap: map[string]map[string]string{
			"event_type": {"PRECHECK": "precheck"},
		},
	}
	out, err := a.Apply([]byte(`{"event_type":"PRECHECK"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte(`"event_type":"precheck"`)) {
		t.Errorf("enum rewrite failed: %s", out)
	}
	out, err = a.Apply([]byte(`{"event_type":"new_unknown_kind"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte(`"event_type":"new_unknown_kind"`)) {
		t.Errorf("unknown enum was rewritten: %s", out)
	}
}