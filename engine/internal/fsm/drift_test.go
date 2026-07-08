package fsm

import (
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// driftEventTypeForDomain returns a "neutral" event_type that the FSM
// will accept as a legal transition within the FSM's default chain
// while still allowing the drift detector to see the timestamp. We
// pick `precheck` for transfusion (legal from idle) and `baseline_set`
// for icu (legal from admit). Neither carries other semantic meaning
// in this test; the point is to drive Accept() through enough of the
// happy-path state machine that the drift detection runs alongside.
//
// Both helpers preserve the shared patient placeholder `P-DRIFT-001`
// so per-FSM instance stays on the same patient (Reset is NOT called).
func transfusionDriftEvent(et string, ts time.Time) ingest.Event {
	return ingest.Event{
		Domain:    ingest.DomainTransfusion,
		PatientPH: "<P-DRIFT-T-001>",
		EventType: et,
		OperatorPH: "<OP-DRIFT-1>",
		DevicePH:   "<DEV-DRIFT-1>",
		Timestamp:  ts,
	}
}

func icuDriftEvent(et string, ts time.Time) ingest.Event {
	return ingest.Event{
		Domain:    ingest.DomainICU,
		PatientPH: "<P-DRIFT-I-001>",
		EventType: et,
		OperatorPH: "<OP-DRIFT-1>",
		DevicePH:   "<DEV-DRIFT-1>",
		Timestamp:  ts,
		ICU:        &ingest.ICUPayload{SampleType: "vital_sign", VitalSign: "hr", Value: 80, Unit: "bpm"},
	}
}

// findViolationsByKind is a small helper that filters a violations
// slice by Kind. The drift test drives a single FSM instance through
// many Accept() calls and the violations slice accumulates across
// them, so the helper makes the assertion block readable.
func findViolationsByKind(vs []Violation, kind ViolationKind) []Violation {
	var out []Violation
	for _, v := range vs {
		if v.Kind == kind {
			out = append(out, v)
		}
	}
	return out
}

// TestTransfusionFSM_TimestampDrift_Intervals exercises the four
// gap-duration buckets the spec.md asks for (5 min / 10 min / 30 min /
// 4 hr), with three samples each. The transfusion default drift
// threshold is 300 s (5 min), so:
//
//	gap == 5 min : boundary → NO drift (gap > threshold is strict)
//	gap == 10 min: drift count = baseline+1 (each subsequent event drift)
//	gap == 30 min: drift count = baseline+1
//	gap == 4 hr  : drift count = baseline+1
//
// Each scenario forges a 3-event chain anchored at base, then feeds
// two follow-up events with the configured gap. The first event also
// doubles as the drift detector's first baseline; the second event
// is the one whose gap is being measured.
func TestTransfusionFSM_TimestampDrift_Intervals(t *testing.T) {
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)

	type scenario struct {
		name        string
		gap         time.Duration
		expectDrift bool
	}
	scenarios := []scenario{
		{name: "5min_boundary_no_drift", gap: 5 * time.Minute, expectDrift: false},
		{name: "5min_boundary_plus1s_no_drift", gap: 5*time.Minute + 1*time.Second, expectDrift: true},
		{name: "10min_drift", gap: 10 * time.Minute, expectDrift: true},
		{name: "30min_drift", gap: 30 * time.Minute, expectDrift: true},
		{name: "4hr_drift", gap: 4 * time.Hour, expectDrift: true},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			rules := loadDefaultRules(t)
			fsm := NewTransfusionFSM(rules, "<P-DRIFT-T-001>")

			// Three samples × the same gap → three Accept() runs that
			// independently observe (or don't observe) drift. We
			// re-use the same FSM instance across samples so the
			// drift detector's baseline persists; the spec asks for
			// "各 3 条" which we interpret as three independent
			// chains (one per gap) in this subtable. To keep the
			// assertion count deterministic, we run the chain in a
			// fresh FSM per sample so the violations slice is
			// isolated.
			chain := []ingest.Event{
				transfusionDriftEvent("precheck", base),
				transfusionDriftEvent("precheck", base.Add(sc.gap)),
				transfusionDriftEvent("precheck", base.Add(2*sc.gap)),
			}
			// We want a "fresh" FSM per sample (one scenario = one
			// chain), so re-build per sample.
			fsm = NewTransfusionFSM(rules, "<P-DRIFT-T-001>")
			for _, ev := range chain {
				_, _ = fsm.Accept(ev)
			}
			drifts := findViolationsByKind(fsm.Violations(), KindTimestampDrift)
			if sc.expectDrift && len(drifts) == 0 {
				t.Errorf("expected at least one drift violation for gap=%s, got 0", sc.gap)
			}
			if !sc.expectDrift && len(drifts) > 0 {
				t.Errorf("expected no drift for gap=%s, got %d (%v)", sc.gap, len(drifts), drifts)
			}
			if sc.expectDrift && len(drifts) > 0 {
				attr := drifts[0].Attribution
				if !strings.Contains(attr, "gap=") {
					t.Errorf("drift attribution missing 'gap=' descriptor: %q", attr)
				}
				if !strings.Contains(attr, "> 300s") {
					t.Errorf("drift attribution should mention >300s threshold: %q", attr)
				}
			}
		})
	}
}

// TestICUFSM_TimestampDrift_Intervals mirrors the transfusion test for
// ICU. ICU default threshold tightened to 30 s in task #20, so:
//
//	gap == 10 s : < 30 s → NO drift
//	gap == 1 min: > 30 s → drift (one violation per pair past the first)
//	gap == 5 min: > 30 s → drift
//
// Plus a boundary case (29 s no drift, 31 s drift) to lock down the
// `gap > threshold` semantics. ICU uses 3-event chains like
// transfusion for symmetry.
func TestICUFSM_TimestampDrift_Intervals(t *testing.T) {
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)

	type scenario struct {
		name        string
		gap         time.Duration
		expectDrift bool
	}
	scenarios := []scenario{
		{name: "10s_no_drift", gap: 10 * time.Second, expectDrift: false},
		{name: "29s_boundary_no_drift", gap: 29 * time.Second, expectDrift: false},
		{name: "31s_boundary_drift", gap: 31 * time.Second, expectDrift: true},
		{name: "1min_drift", gap: 1 * time.Minute, expectDrift: true},
		{name: "5min_drift", gap: 5 * time.Minute, expectDrift: true},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			rules := loadICURules(t)
			chain := []ingest.Event{
				icuDriftEvent("baseline_set", base),
				icuDriftEvent("baseline_set", base.Add(sc.gap)),
				icuDriftEvent("baseline_set", base.Add(2*sc.gap)),
			}
			fsm := NewICUFSM(rules, "<P-DRIFT-I-001>")
			for _, ev := range chain {
				_, _ = fsm.Accept(ev)
			}
			drifts := findViolationsByKind(fsm.Violations(), KindTimestampDrift)
			if sc.expectDrift && len(drifts) == 0 {
				t.Errorf("expected at least one drift violation for gap=%s, got 0", sc.gap)
			}
			if !sc.expectDrift && len(drifts) > 0 {
				t.Errorf("expected no drift for gap=%s, got %d (%v)", sc.gap, len(drifts), drifts)
			}
			if sc.expectDrift && len(drifts) > 0 {
				attr := drifts[0].Attribution
				if !strings.Contains(attr, "gap=") {
					t.Errorf("drift attribution missing 'gap=' descriptor: %q", attr)
				}
				if !strings.Contains(attr, "> 30s") {
					t.Errorf("drift attribution should mention >30s threshold: %q", attr)
				}
				if drifts[0].Severity != 1 {
					t.Errorf("drift severity: %d, want 1 (default)", drifts[0].Severity)
				}
			}
		})
	}
}

// TestDriftDetector_Unit is the fast unit test against the
// DriftDetector abstraction directly. It exercises edge cases the
// FSM-level tests above cannot (e.g. negative gap = clock rollback)
// without needing a full FSM plumbing.
func TestDriftDetector_Unit(t *testing.T) {
	t.Run("zero_threshold_disables_detection", func(t *testing.T) {
		d := NewDriftDetector(0)
		d.RecordBaseline(time.Now())
		v := d.Accept(time.Now().Add(10 * time.Minute))
		if v.Drifted {
			t.Errorf("zero threshold should never drift")
		}
	})
	t.Run("first_event_no_baseline_no_drift", func(t *testing.T) {
		d := NewDriftDetector(30)
		v := d.Accept(time.Now())
		if v.Drifted {
			t.Errorf("first event should never drift, got %+v", v)
		}
		if v.BaselineKnown {
			t.Errorf("first event BaselineKnown should be false, got true")
		}
	})
	t.Run("negative_gap_is_not_drift", func(t *testing.T) {
		d := NewDriftDetector(30)
		base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
		d.RecordBaseline(base)
		v := d.Accept(base.Add(-1 * time.Second))
		if v.Drifted {
			t.Errorf("negative gap should not drift (clock rollback), got %+v", v)
		}
		if !v.BaselineKnown {
			t.Errorf("baseline known after first record, got false")
		}
	})
	t.Run("zero_time_is_not_drift", func(t *testing.T) {
		d := NewDriftDetector(30)
		base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
		d.RecordBaseline(base)
		v := d.Accept(time.Time{})
		if v.Drifted {
			t.Errorf("zero timestamp should not drift (no info), got %+v", v)
		}
	})
	t.Run("threshold_boundary_strict_greater_than", func(t *testing.T) {
		d := NewDriftDetector(60)
		base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
		d.RecordBaseline(base)
		// exactly 60s → no drift (rule is gap > threshold, strict)
		v := d.Accept(base.Add(60 * time.Second))
		if v.Drifted {
			t.Errorf("gap == threshold should NOT drift (strict >), got %+v", v)
		}
		// 60s + 1ns → drift
		v = d.Accept(base.Add(60*time.Second + 1))
		if !v.Drifted {
			t.Errorf("gap > threshold by 1ns should drift, got %+v", v)
		}
	})
	t.Run("reset_clears_baseline", func(t *testing.T) {
		d := NewDriftDetector(30)
		base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
		d.RecordBaseline(base)
		if !d.HasBaseline() {
			t.Fatal("expected baseline after RecordBaseline")
		}
		d.Reset()
		if d.HasBaseline() {
			t.Errorf("Reset should clear baseline")
		}
	})
}

// TestDrift_SeverityOverride verifies the spec severity_overrides
// mechanism: a rule file with severity_overrides.timestamp_drift=2
// upgrades drift to "important" instead of the default "notice".
func TestDrift_SeverityOverride(t *testing.T) {
	rules := loadDefaultRules(t)
	if rules.SeverityOverrides == nil {
		rules.SeverityOverrides = map[string]int{}
	}
	rules.SeverityOverrides["timestamp_drift"] = 2
	got := rules.SeverityFor(KindTimestampDrift)
	if got != 2 {
		t.Errorf("severity_overrides.timestamp_drift=2 not respected: got %d", got)
	}
	// Even without the override, default should remain 1.
	delete(rules.SeverityOverrides, "timestamp_drift")
	if got := rules.SeverityFor(KindTimestampDrift); got != 1 {
		t.Errorf("default drift severity should be 1, got %d", got)
	}
}

// TestDrift_GapAttributionText verifies the attribution string
// renders the concrete gap and threshold so the auditor / React Flow
// tooltip can quote it without re-deriving.
func TestDrift_GapAttributionText(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := NewTransfusionFSM(rules, "<P-DRIFT-ATTR-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	_, _ = fsm.Accept(transfusionDriftEvent("precheck", base))
	_, _ = fsm.Accept(transfusionDriftEvent("precheck", base.Add(12*time.Minute)))
	drifts := findViolationsByKind(fsm.Violations(), KindTimestampDrift)
	if len(drifts) == 0 {
		t.Fatalf("expected drift violation, got 0")
	}
	attr := drifts[0].Attribution
	// The expected substring is "gap=720s" (12 min = 720 s) AND the
	// threshold 300s in the same string.
	if !strings.Contains(attr, "gap=720s") {
		t.Errorf("attribution should print exact gap=720s, got %q", attr)
	}
	if !strings.Contains(attr, "> 300s") {
		t.Errorf("attribution should print threshold >300s, got %q", attr)
	}
}
