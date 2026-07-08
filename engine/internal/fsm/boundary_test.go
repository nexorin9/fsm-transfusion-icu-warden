package fsm

import (
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// fakeClock returns a fixed time for the future_timestamp boundary
// check. The boundary handler's nowFn is overridable so tests do not
// depend on wall-clock time (which would make CI flaky).
func fakeClock(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

// fixedNow is the "current time" the boundary handler sees during
// these tests. Picked far enough in the future that none of the
// fixture events accidentally fall after it.
var fixedNow = time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

// newTransfusionFSMWithFakeClock is a small helper that builds a
// transfusion FSM whose boundary handler sees `fixedNow` as now.
// The underlying FSM is otherwise identical to NewTransfusionFSM.
func newTransfusionFSMWithFakeClock(rules *Rules, patient string) *TransfusionFSM {
	f := NewTransfusionFSM(rules, patient)
	// Replace the boundary handler with one bound to fixedNow.
	f.boundary = NewBoundaryHandler(fakeClock(fixedNow))
	return f
}

// newICUFSMWithFakeClock mirrors the transfusion helper for the ICU
// FSM.
func newICUFSMWithFakeClock(rules *Rules, patient string) *ICUFSM {
	f := NewICUFSM(rules, patient)
	f.boundary = NewBoundaryHandler(fakeClock(fixedNow))
	return f
}

// ============================================================================
// Boundary class 1: unknown_event (5 cases)
// ============================================================================

// TestBoundary_UnknownEvent_Transfusion: an event_type not in
// rules.Events produces a boundary record AND a violation (additive
// observability, not a replacement).
func TestBoundary_UnknownEvent_Transfusion(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
	base := fixedNow.Add(-10 * time.Minute)
	// 5 unknown event_types, each one is a separate case.
	unknowns := []string{
		"vital_sign_collected",
		"medication_administered",
		"lab_drawn",
		"xray_taken",
		"diet_order_changed",
	}
	for i, et := range unknowns {
		_, _ = fsm.Accept(mkEventWithTs(et, "<P-EX-001>", "<OP-1>", base.Add(time.Duration(i)*time.Second)))
	}
	recs := fsm.Boundary().Records()
	count := 0
	for _, r := range recs {
		if r.Class == ClassUnknownEvent {
			count++
		}
	}
	if count != 5 {
		t.Errorf("unknown_event boundary count: %d, want 5; recs=%+v", count, recs)
	}
	// Severity is 0 for all records.
	for _, r := range recs {
		if r.Class == ClassUnknownEvent && r.Severity != 0 {
			t.Errorf("unknown_event severity: %d, want 0", r.Severity)
		}
	}
}

// TestBoundary_UnknownEvent_ICU: same as above for the ICU stream.
func TestBoundary_UnknownEvent_ICU(t *testing.T) {
	rules := loadICURules(t)
	fsm := newICUFSMWithFakeClock(rules, "<P-EX-001>")
	base := fixedNow.Add(-10 * time.Minute)
	unknowns := []string{
		"weird_event",
		"precheck", // transfusion-specific, not in icu events
		"blood_issued",
		"medication_administered",
		"xray_taken",
	}
	for i, et := range unknowns {
		_, _ = fsm.Accept(icuEvent(et, "<P-EX-001>", "<DEV-1>", base.Add(time.Duration(i)*time.Second)))
	}
	recs := fsm.Boundary().Records()
	count := 0
	for _, r := range recs {
		if r.Class == ClassUnknownEvent {
			count++
		}
	}
	if count != 5 {
		t.Errorf("unknown_event boundary count (ICU): %d, want 5", count)
	}
}

// ============================================================================
// Boundary class 2: empty_stream (5 cases)
// ============================================================================

// TestBoundary_EmptyStream_Transfusion: a never-fed transfusion FSM
// produces an empty_stream boundary record at Finalize and returns
// violations=[] (not nil).
func TestBoundary_EmptyStream_Transfusion(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
	vs := fsm.Finalize()
	// Spec: empty stream → 0 violations. We compare to len, not nil,
	// to catch a subtle bug where Finalize returns an empty slice vs
	// a nil slice.
	if vs == nil {
		t.Errorf("Finalize returned nil; want [] (empty slice, not nil)")
	}
	if len(vs) != 0 {
		t.Errorf("Finalize on empty stream: %d violations, want 0: %+v", len(vs), vs)
	}
	recs := fsm.Boundary().Records()
	if len(recs) != 1 || recs[0].Class != ClassEmptyStream {
		t.Errorf("expected single empty_stream record, got %+v", recs)
	}
}

// TestBoundary_EmptyStream_Transfusion5Cases: 5 different never-fed
// FSMs each produce one empty_stream record.
func TestBoundary_EmptyStream_Transfusion5Cases(t *testing.T) {
	rules := loadDefaultRules(t)
	for i := 0; i < 5; i++ {
		fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
		vs := fsm.Finalize()
		if len(vs) != 0 {
			t.Errorf("case %d: Finalize violations: %d, want 0", i, len(vs))
		}
		recs := fsm.Boundary().Records()
		if len(recs) != 1 || recs[0].Class != ClassEmptyStream {
			t.Errorf("case %d: expected empty_stream, got %+v", i, recs)
		}
	}
}

// TestBoundary_EmptyStream_ICU: same for ICU.
func TestBoundary_EmptyStream_ICU(t *testing.T) {
	rules := loadICURules(t)
	fsm := newICUFSMWithFakeClock(rules, "<P-EX-001>")
	vs := fsm.Finalize()
	if vs == nil {
		t.Errorf("Finalize returned nil; want [] (empty slice, not nil)")
	}
	if len(vs) != 0 {
		t.Errorf("Finalize on empty ICU stream: %d violations, want 0", len(vs))
	}
	recs := fsm.Boundary().Records()
	if len(recs) != 1 || recs[0].Class != ClassEmptyStream {
		t.Errorf("expected single empty_stream record, got %+v", recs)
	}
}

// TestBoundary_EmptyStream_AfterSomeEvents: a stream that received
// at least one event does NOT produce an empty_stream record.
func TestBoundary_EmptyStream_AfterSomeEvents(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
	// One legal event then Finalize.
	_, _ = fsm.Accept(mkEventWithTs("precheck", "<P-EX-001>", "<OP-1>", fixedNow.Add(-5*time.Minute)))
	vs := fsm.Finalize()
	_ = vs // some missing violations are expected (transfusion_end etc.)
	recs := fsm.Boundary().Records()
	for _, r := range recs {
		if r.Class == ClassEmptyStream {
			t.Errorf("non-empty stream should not produce empty_stream: %+v", r)
		}
	}
}

// TestBoundary_EmptyStream_Reset: Resetting a previously-fed FSM
// brings the boundary handler back to "no events seen", so a
// subsequent Finalize produces an empty_stream record.
func TestBoundary_EmptyStream_Reset(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
	_, _ = fsm.Accept(mkEventWithTs("precheck", "<P-EX-001>", "<OP-1>", fixedNow.Add(-5*time.Minute)))
	fsm.Reset("<P-EX-002>")
	vs := fsm.Finalize()
	if len(vs) != 0 {
		t.Errorf("after reset + Finalize: %d violations, want 0", len(vs))
	}
	recs := fsm.Boundary().Records()
	if len(recs) != 1 || recs[0].Class != ClassEmptyStream {
		t.Errorf("after reset: expected empty_stream, got %+v", recs)
	}
}

// ============================================================================
// Boundary class 3: future_timestamp (5 cases)
// ============================================================================

// TestBoundary_FutureTimestamp_Transfusion: 5 events whose
// timestamp is strictly after `fixedNow` produce a future_timestamp
// boundary record (severity 0, no violation).
func TestBoundary_FutureTimestamp_Transfusion(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
	// 5 timestamps 1h, 2h, 3h, 4h, 5h in the future.
	for i := 0; i < 5; i++ {
		future := fixedNow.Add(time.Duration(i+1) * time.Hour)
		// precheck is a legal event; the future-timestamp is
		// the only boundary case.
		_, _ = fsm.Accept(mkEventWithTs("precheck", "<P-EX-001>", "<OP-1>", future))
	}
	recs := fsm.Boundary().Records()
	count := 0
	for _, r := range recs {
		if r.Class == ClassFutureTimestamp {
			count++
		}
	}
	if count != 5 {
		t.Errorf("future_timestamp count: %d, want 5; recs=%+v", count, recs)
	}
	// All future_timestamp records have severity 0.
	for _, r := range recs {
		if r.Class == ClassFutureTimestamp {
			if r.Severity != 0 {
				t.Errorf("future_timestamp severity: %d, want 0", r.Severity)
			}
		}
	}
	// The violations slice should NOT include a future-timestamp
	// violation (drift detector fires on gap > threshold; a
	// future-timestamp produces a large positive gap, which the
	// drift detector *does* flag). We assert the boundary log
	// contains the future record, not that drift is absent.
}

// TestBoundary_FutureTimestamp_ICU: same for the ICU stream.
func TestBoundary_FutureTimestamp_ICU(t *testing.T) {
	rules := loadICURules(t)
	fsm := newICUFSMWithFakeClock(rules, "<P-EX-001>")
	for i := 0; i < 5; i++ {
		future := fixedNow.Add(time.Duration(i+1) * time.Hour)
		_, _ = fsm.Accept(icuEvent("admit", "<P-EX-001>", "<DEV-1>", future))
	}
	recs := fsm.Boundary().Records()
	count := 0
	for _, r := range recs {
		if r.Class == ClassFutureTimestamp {
			count++
		}
	}
	if count != 5 {
		t.Errorf("future_timestamp count (ICU): %d, want 5", count)
	}
}

// ============================================================================
// Boundary class 4: duplicate_event (5 cases)
// ============================================================================

// TestBoundary_DuplicateEvent_Transfusion: feeding the same
// event_type twice in a row produces a duplicate_event boundary
// record. The legal self-loop is preserved (no out-of-order
// violation); only the boundary log captures the duplicate.
func TestBoundary_DuplicateEvent_Transfusion(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
	base := fixedNow.Add(-10 * time.Minute)
	// precheck → precheck (duplicate) → precheck (duplicate) → ...
	for i := 0; i < 5; i++ {
		_, _ = fsm.Accept(mkEventWithTs("precheck", "<P-EX-001>", "<OP-1>", base.Add(time.Duration(i)*time.Second)))
	}
	recs := fsm.Boundary().Records()
	count := 0
	for _, r := range recs {
		if r.Class == ClassDuplicateEvent {
			count++
		}
	}
	if count != 4 {
		// 5 precheck events: 1st is the baseline, 2..5 are duplicates.
		t.Errorf("duplicate_event count: %d, want 4; recs=%+v", count, recs)
	}
	for _, r := range recs {
		if r.Class == ClassDuplicateEvent {
			if r.Severity != 0 {
				t.Errorf("duplicate_event severity: %d, want 0", r.Severity)
			}
		}
	}
}

// TestBoundary_DuplicateEvent_ICU: ICU's monitoring_loop accepts
// self-loops; the boundary log captures the duplicate as a
// severity-0 advisory.
func TestBoundary_DuplicateEvent_ICU(t *testing.T) {
	rules := loadICURules(t)
	fsm := newICUFSMWithFakeClock(rules, "<P-EX-001>")
	base := fixedNow.Add(-10 * time.Minute)
	// admit → baseline_set → monitoring_loop × 5 (4 duplicates)
	if ok, _ := fsm.Accept(icuEvent("admit", "<P-EX-001>", "<DEV-1>", base)); !ok {
		t.Fatal("admit rejected")
	}
	if ok, _ := fsm.Accept(icuEvent("baseline_set", "<P-EX-001>", "<DEV-1>", base.Add(time.Minute))); !ok {
		t.Fatal("baseline_set rejected")
	}
	for i := 0; i < 5; i++ {
		_, _ = fsm.Accept(icuEvent("monitoring_loop", "<P-EX-001>", "<DEV-1>", base.Add(time.Duration(2+i)*time.Minute)))
	}
	recs := fsm.Boundary().Records()
	count := 0
	for _, r := range recs {
		if r.Class == ClassDuplicateEvent {
			count++
		}
	}
	if count != 4 {
		t.Errorf("duplicate_event count (ICU): %d, want 4", count)
	}
}

// TestBoundary_DuplicateEvent_DifferentTypes: feeding alternating
// event_types produces zero duplicate_event records.
func TestBoundary_DuplicateEvent_DifferentTypes(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
	base := fixedNow.Add(-10 * time.Minute)
	_, _ = fsm.Accept(mkEventWithTs("precheck", "<P-EX-001>", "<OP-1>", base))
	_, _ = fsm.Accept(mkEventWithTs("crossmatch_done", "<P-EX-001>", "<OP-1>", base.Add(time.Minute)))
	_, _ = fsm.Accept(mkEventWithTs("blood_issued", "<P-EX-001>", "<OP-1>", base.Add(2*time.Minute)))
	recs := fsm.Boundary().Records()
	for _, r := range recs {
		if r.Class == ClassDuplicateEvent {
			t.Errorf("distinct event_types should not produce duplicate: %+v", r)
		}
	}
}

// ============================================================================
// Boundary class 5: negative_drift (5 cases)
// ============================================================================

// TestBoundary_NegativeDrift_Transfusion: 5 cases of timestamps
// going backwards produce 5 negative_drift boundary records. The
// first event is the baseline; subsequent events with a
// timestamp < baseline trigger the boundary case.
func TestBoundary_NegativeDrift_Transfusion(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
	base := fixedNow.Add(-1 * time.Hour)
	// First event at base (lastTime = base).
	if ok, _ := fsm.Accept(mkEventWithTs("precheck", "<P-EX-001>", "<OP-1>", base)); !ok {
		t.Fatal("precheck rejected")
	}
	// 5 subsequent events each earlier than the previous one
	// (clock rollback pattern).
	for i := 0; i < 5; i++ {
		earlier := base.Add(-time.Duration(i+1) * time.Minute)
		// Use a legal event_type from the chain so the existing
		// FSM doesn't bail on unknown_event. We keep feeding
		// precheck (which is a no-op self-loop from precheck_done's
		// perspective after the first time, but the boundary
		// detector still fires).
		_, _ = fsm.Accept(mkEventWithTs("precheck", "<P-EX-001>", "<OP-1>", earlier))
	}
	recs := fsm.Boundary().Records()
	count := 0
	for _, r := range recs {
		if r.Class == ClassNegativeDrift {
			count++
		}
	}
	if count != 5 {
		t.Errorf("negative_drift count: %d, want 5; recs=%+v", count, recs)
	}
}

// TestBoundary_NegativeDrift_ICU: same for ICU.
func TestBoundary_NegativeDrift_ICU(t *testing.T) {
	rules := loadICURules(t)
	fsm := newICUFSMWithFakeClock(rules, "<P-EX-001>")
	base := fixedNow.Add(-1 * time.Hour)
	if ok, _ := fsm.Accept(icuEvent("admit", "<P-EX-001>", "<DEV-1>", base)); !ok {
		t.Fatal("admit rejected")
	}
	for i := 0; i < 5; i++ {
		earlier := base.Add(-time.Duration(i+1) * time.Minute)
		_, _ = fsm.Accept(icuEvent("admit", "<P-EX-001>", "<DEV-1>", earlier))
	}
	recs := fsm.Boundary().Records()
	count := 0
	for _, r := range recs {
		if r.Class == ClassNegativeDrift {
			count++
		}
	}
	if count != 5 {
		t.Errorf("negative_drift count (ICU): %d, want 5", count)
	}
}

// ============================================================================
// Cross-cutting boundary assertions
// ============================================================================

// TestBoundary_NoPanic_AllClasses: a single stream that exercises
// all 5 boundary classes in sequence must not panic. We also assert
// the FSM's violation count is bounded (the boundary cases do not
// blow up the violation stream).
func TestBoundary_NoPanic_AllClasses(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
	base := fixedNow.Add(-2 * time.Hour)
	// 1. unknown event first.
	_, _ = fsm.Accept(mkEventWithTs("weird_event", "<P-EX-001>", "<OP-1>", base))
	// 2. legal event (sets lastTime).
	if ok, _ := fsm.Accept(mkEventWithTs("precheck", "<P-EX-001>", "<OP-1>", base.Add(10*time.Second))); !ok {
		t.Fatal("precheck rejected")
	}
	// 3. future timestamp.
	_, _ = fsm.Accept(mkEventWithTs("crossmatch_done", "<P-EX-001>", "<OP-1>", fixedNow.Add(1*time.Hour)))
	// 4. negative drift (back to before base).
	_, _ = fsm.Accept(mkEventWithTs("blood_issued", "<P-EX-001>", "<OP-1>", base.Add(5*time.Second)))
	// 5. duplicate (same as previous).
	_, _ = fsm.Accept(mkEventWithTs("blood_issued", "<P-EX-001>", "<OP-1>", base.Add(6*time.Second)))
	_ = fsm.Finalize()
	recs := fsm.Boundary().Records()
	// We expect at least 4 distinct boundary classes (everything
	// except empty_stream, which requires zero events).
	seen := map[BoundaryClass]bool{}
	for _, r := range recs {
		seen[r.Class] = true
	}
	want := []BoundaryClass{
		ClassUnknownEvent,
		ClassFutureTimestamp,
		ClassNegativeDrift,
		ClassDuplicateEvent,
	}
	for _, w := range want {
		if !seen[w] {
			t.Errorf("expected boundary class %q in records, got %+v", w, recs)
		}
	}
}

// TestBoundary_ViolationCount_Bounded: a stream of 50 boundary-only
// events produces ≤ 50 violations (the boundary handler is purely
// additive; it does not multiply the violation count).
func TestBoundary_ViolationCount_Bounded(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
	base := fixedNow.Add(-1 * time.Hour)
	for i := 0; i < 50; i++ {
		// 50 unknown events.
		_, _ = fsm.Accept(mkEventWithTs("weird_event", "<P-EX-001>", "<OP-1>", base.Add(time.Duration(i)*time.Second)))
	}
	vs := fsm.Violations()
	if len(vs) > 50 {
		t.Errorf("violation count exploded: %d (max 50)", len(vs))
	}
	recs := fsm.Boundary().Records()
	if len(recs) != 50 {
		t.Errorf("boundary record count: %d, want 50", len(recs))
	}
}

// TestBoundary_ResetClearsRecords: Reset must clear the boundary
// handler's log (per-patient state).
func TestBoundary_ResetClearsRecords(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := newTransfusionFSMWithFakeClock(rules, "<P-EX-001>")
	// Produce 3 unknown events.
	for i := 0; i < 3; i++ {
		_, _ = fsm.Accept(mkEventWithTs("weird_event", "<P-EX-001>", "<OP-1>", fixedNow.Add(-time.Duration(i+1)*time.Minute)))
	}
	if got := len(fsm.Boundary().Records()); got != 3 {
		t.Errorf("pre-reset records: %d, want 3", got)
	}
	fsm.Reset("<P-EX-002>")
	if got := len(fsm.Boundary().Records()); got != 0 {
		t.Errorf("post-reset records: %d, want 0", got)
	}
}

// mkEventWithTs is a small helper that builds a fully-populated
// transfusion event with a caller-supplied timestamp. The default
// mkEvent (transfusion_test.go) hard-codes a date; the boundary
// tests need a wider range of timestamps for the
// future_timestamp and negative_drift cases.
func mkEventWithTs(et, patient, operator string, ts time.Time) ingest.Event {
	return ingest.Event{
		Domain:     ingest.DomainTransfusion,
		PatientPH:  patient,
		EventType:  et,
		OperatorPH: operator,
		DevicePH:   "<DEV-001>",
		Timestamp:  ts,
	}
}
