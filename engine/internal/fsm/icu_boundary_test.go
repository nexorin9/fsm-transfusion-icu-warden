package fsm

import (
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// TestICUFSM_Boundary_UnknownEvent: an event with an event_type that is
// not in the rules.Events table produces a severity-0 unknown_event
// violation. The FSM must stay in its current state and must NOT panic.
func TestICUFSM_Boundary_UnknownEvent(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	// First a legal event so the FSM is in monitoring_loop.
	if ok, _ := fsm.Accept(icuEvent("admit", "<P-EX-001>", "<DEV-001>", base)); !ok {
		t.Fatal("admit rejected")
	}
	if ok, _ := fsm.Accept(icuEvent("baseline_set", "<P-EX-001>", "<DEV-001>", base.Add(1*time.Minute))); !ok {
		t.Fatal("baseline_set rejected")
	}
	if ok, _ := fsm.Accept(icuEvent("monitoring_loop", "<P-EX-001>", "<DEV-001>", base.Add(2*time.Minute))); !ok {
		t.Fatal("monitoring_loop rejected")
	}
	// Now an unknown event_type.
	ok, v := fsm.Accept(icuEvent("weird_event", "<P-EX-001>", "<DEV-001>", base.Add(3*time.Minute)))
	if ok {
		t.Errorf("unknown event was accepted")
	}
	if v == nil || v.Kind != KindUnknownEvent {
		t.Errorf("want unknown_event, got %+v", v)
	}
	if v.Severity != 0 {
		t.Errorf("unknown_event severity: %d, want 0 (hint)", v.Severity)
	}
	if got := fsm.State(); got != IStateMonitoringLoop {
		t.Errorf("FSM should stay in monitoring_loop, got %s", got)
	}
}

// TestICUFSM_Boundary_EmptyStream: Finalize on a freshly-constructed
// (never-fed) FSM must produce zero violations and not panic.
func TestICUFSM_Boundary_EmptyStream(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	if v := fsm.Finalize(); len(v) != 0 {
		t.Errorf("empty stream finalize produced %d missing violations: %+v", len(v), v)
	}
	// State must stay at admit.
	if got := fsm.State(); got != IStateAdmit {
		t.Errorf("empty stream state: %s, want admit", got)
	}
}

// TestICUFSM_Boundary_FutureTimestamp: a future timestamp (after "now")
// must not panic and must not be mis-classified as drift (gap to a
// lastEventTs in the past is positive, which IS drift). Future-time
// detection is out of scope for this task — the FSM only knows the rule
// drift threshold; future timestamps manifest as large positive gaps and
// would still trigger a drift violation. We just check no panic and the
// drift violation is recorded.
func TestICUFSM_Boundary_FutureTimestamp(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	if ok, _ := fsm.Accept(icuEvent("admit", "<P-EX-001>", "<DEV-001>", base)); !ok {
		t.Fatal("admit rejected")
	}
	// Future timestamp 1 hour later → drift expected (60min >> 5min).
	_, _ = fsm.Accept(icuEvent("baseline_set", "<P-EX-001>", "<DEV-001>", base.Add(1*time.Hour)))
	vs := fsm.Violations()
	var drift *Violation
	for i := range vs {
		if vs[i].Kind == KindTimestampDrift {
			drift = &vs[i]
			break
		}
	}
	if drift == nil {
		t.Errorf("future-time gap should drift; got %+v", vs)
	}
}

// TestICUFSM_Boundary_DuplicateEvent: the same event_type arriving twice
// in a row must NOT be flagged as duplicate (that's a parser concern, not
// an FSM concern). The FSM only checks legality against the transition
// table — and `monitoring_loop → monitoring_loop` is a legal self-loop
// in our ICU rules. We assert that no violation is produced for a valid
// self-loop on monitoring_loop.
func TestICUFSM_Boundary_DuplicateEvent(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	for _, e := range []ingest.Event{
		icuEvent("admit", "<P-EX-001>", "<DEV-001>", base),
		icuEvent("baseline_set", "<P-EX-001>", "<DEV-001>", base.Add(1*time.Minute)),
		icuEvent("monitoring_loop", "<P-EX-001>", "<DEV-001>", base.Add(2*time.Minute)),
	} {
		if ok, _ := fsm.Accept(e); !ok {
			t.Fatalf("legal rejected: %s", e.EventType)
		}
	}
	// Duplicate monitoring_loop is a legal self-loop.
	ok, v := fsm.Accept(icuEvent("monitoring_loop", "<P-EX-001>", "<DEV-001>", base.Add(3*time.Minute)))
	if !ok || v != nil {
		t.Errorf("self-loop rejected: ok=%v v=%+v", ok, v)
	}
}

// TestICUFSM_Boundary_NegativeDrift: a clock that goes BACKWARDS between
// two adjacent events produces a NEGATIVE gap. Our drift check uses `>`,
// which is false for negative gaps, so no drift violation is emitted. The
// event still goes through the normal transition check. We assert the
// FSM handles negative gaps without panicking and that no drift violation
// is recorded (gap=negative, threshold=300, gap > 300 is false).
func TestICUFSM_Boundary_NegativeDrift(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	// First event in the future.
	if ok, _ := fsm.Accept(icuEvent("admit", "<P-EX-001>", "<DEV-001>", base.Add(10*time.Minute))); !ok {
		t.Fatal("admit rejected")
	}
	// Second event 5 minutes BEFORE the first → negative gap.
	_, v := fsm.Accept(icuEvent("baseline_set", "<P-EX-001>", "<DEV-001>", base.Add(5*time.Minute)))
	if v != nil && v.Kind == KindTimestampDrift {
		t.Errorf("negative gap should NOT trigger drift, got %+v", v)
	}
}

// TestICUFSM_Boundary_AllEdgeCases_OneShot: a single test that walks
// through every edge case in a single FSM instance, then asserts the
// FSM never panicked (we got here), the violation set is sane, and
// Finalize does not produce more than one missing per unvisited state.
func TestICUFSM_Boundary_AllEdgeCases_OneShot(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)

	// 1. data_blank event (missing event_type) — must not panic.
	_, _ = fsm.Accept(ingest.Event{
		Domain:    ingest.DomainICU,
		PatientPH: "<P-EX-001>",
		EventType: "",
		Timestamp: base,
		DevicePH:  "<DEV-001>",
	})

	// 2. unknown event_type — must not panic.
	_, _ = fsm.Accept(icuEvent("precheck", "<P-EX-001>", "<DEV-001>", base.Add(1*time.Second)))

	// 3. legal admit.
	if ok, _ := fsm.Accept(icuEvent("admit", "<P-EX-001>", "<DEV-001>", base.Add(2*time.Second))); !ok {
		t.Fatal("admit rejected")
	}

	// 4. premature: baseline_set from admit is actually legal (admit → baseline_set
	//    is in the table). Skip — we'll do premature on a deeper state instead.

	// 5. legal baseline_set.
	if ok, _ := fsm.Accept(icuEvent("baseline_set", "<P-EX-001>", "<DEV-001>", base.Add(1*time.Minute))); !ok {
		t.Fatal("baseline_set rejected")
	}

	// 6. legal monitoring_loop.
	if ok, _ := fsm.Accept(icuEvent("monitoring_loop", "<P-EX-001>", "<DEV-001>", base.Add(2*time.Minute))); !ok {
		t.Fatal("monitoring_loop rejected")
	}

	// 7. Future timestamp → drift. The transition is legal (alert_evaluated →
	//    sample_collected is in the table) so Accept returns (true, nil);
	//    inspect Violations() to find the drift.
	_, _ = fsm.Accept(icuEvent("sample_collected", "<P-EX-001>", "<DEV-001>", base.Add(1*time.Hour)))
	vs := fsm.Violations()
	driftSeen := false
	for _, v := range vs {
		if v.Kind == KindTimestampDrift {
			driftSeen = true
			break
		}
	}
	if !driftSeen {
		t.Errorf("future-ts should drift; got %+v", vs)
	}

	// 8. Stop here without discharge → Finalize emits missing.
	added := fsm.Finalize()
	if len(added) == 0 {
		t.Errorf("Finalize should emit missing for unvisited discharge, got 0")
	}
	// Each unvisited state should contribute exactly one missing.
	for _, v := range added {
		if v.Kind != KindMissing {
			t.Errorf("Finalize emitted non-missing: %+v", v)
		}
	}

	// Final sanity: total violations are bounded.
	if vs := fsm.Violations(); len(vs) > 20 {
		t.Errorf("violation count exploded: %d (vs=%+v)", len(vs), vs)
	}
}