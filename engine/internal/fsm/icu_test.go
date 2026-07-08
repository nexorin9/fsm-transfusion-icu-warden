package fsm

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// loadICURules reads the canonical ICU default rules file.
func loadICURules(t *testing.T) *Rules {
	t.Helper()
	path := filepath.Join(repoRoot(t), "rules", "icu.default.json")
	r, err := LoadRules(path)
	if err != nil {
		t.Fatalf("load icu rules: %v", err)
	}
	return r
}

// icuEvent is a helper that builds a fully-populated ICU Event. Tests
// that need to introduce a blank field pass empty strings explicitly.
func icuEvent(et, patient, device string, ts time.Time) ingest.Event {
	return ingest.Event{
		Domain:    ingest.DomainICU,
		PatientPH: patient,
		EventType: et,
		Timestamp: ts,
		DevicePH:  device,
		ICU:       &ingest.ICUPayload{SampleType: "vital_sign", VitalSign: "hr", Value: 80, Unit: "bpm"},
	}
}

// TestICURulesLoad sanity-checks the JSON rule file loads with the
// expected stage chain and drift threshold.
func TestICURulesLoad(t *testing.T) {
	r := loadICURules(t)
	if r.Domain != "icu" {
		t.Errorf("domain: %s, want icu", r.Domain)
	}
	if r.ProvinceID != "DEFAULT" {
		t.Errorf("province_id: %s, want DEFAULT", r.ProvinceID)
	}
	wantStages := []string{"admit", "baseline_set", "monitoring_loop", "sample_collected", "alert_evaluated", "discharge"}
	if len(r.StageOrder) != len(wantStages) {
		t.Fatalf("stage order len: %d, want %d", len(r.StageOrder), len(wantStages))
	}
	for i, s := range wantStages {
		if r.StageOrder[i] != s {
			t.Errorf("stage[%d]: %s, want %s", i, r.StageOrder[i], s)
		}
	}
	if r.MaxDriftS != 30 {
		t.Errorf("max_drift_seconds: %d, want 30 (task #20 tightening from 300s to 30s)", r.MaxDriftS)
	}
}

// TestICUFSM_HappyPath: a clean legal stream produces zero violations.
func TestICUFSM_HappyPath(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	evs := []ingest.Event{
		icuEvent("admit", "<P-EX-001>", "<DEV-001>", base),
		icuEvent("baseline_set", "<P-EX-001>", "<DEV-001>", base.Add(1*time.Minute)),
		icuEvent("monitoring_loop", "<P-EX-001>", "<DEV-001>", base.Add(2*time.Minute)),
		icuEvent("sample_collected", "<P-EX-001>", "<DEV-001>", base.Add(3*time.Minute)),
		icuEvent("alert_evaluated", "<P-EX-001>", "<DEV-001>", base.Add(4*time.Minute)),
		icuEvent("sample_collected", "<P-EX-001>", "<DEV-001>", base.Add(5*time.Minute)),
		icuEvent("monitoring_loop", "<P-EX-001>", "<DEV-001>", base.Add(6*time.Minute)),
		icuEvent("discharge", "<P-EX-001>", "<DEV-001>", base.Add(7*time.Minute)),
	}
	for _, e := range evs {
		ok, _ := fsm.Accept(e)
		if !ok {
			t.Fatalf("legal event rejected: %s @ %s", e.EventType, e.Timestamp.Format(time.RFC3339))
		}
	}
	if v := fsm.Finalize(); len(v) != 0 {
		t.Errorf("happy path produced %d missing violations: %+v", len(v), v)
	}
	if got := fsm.State(); got != IStateDischarge {
		t.Errorf("final state: %s, want discharge", got)
	}
}

// TestICUFSM_FixtureMVP2 is the regression test for spec.md MVP story 2:
// 10 events → at least 1 violation of each of the 5 kinds
// (premature / out_of_order / missing / timestamp_drift / data_blank).
func TestICUFSM_FixtureMVP2(t *testing.T) {
	rules := loadICURules(t)
	evs := loadFixtureEvents(t, "icu.fsm_test.jsonl")
	fsm := NewICUFSM(rules, "")
	for _, e := range evs {
		_, _ = fsm.Accept(e)
	}
	fsm.Finalize()
	vs := fsm.Violations()

	counts := map[ViolationKind]int{}
	for _, v := range vs {
		counts[v.Kind]++
	}
	// Each kind must appear at least once in the MVP fixture.
	for _, k := range []ViolationKind{
		KindPremature, KindOutOfOrder, KindMissing, KindTimestampDrift, KindDataBlank,
	} {
		if counts[k] < 1 {
			t.Errorf("kind %s count: %d, want ≥ 1 (full viol list: %+v)", k, counts[k], vs)
		}
	}

	// Premature must point at sample_collected from admit.
	prem := vs[findKind(vs, KindPremature)]
	if prem.CurrentState != "admit" || prem.EventType != "sample_collected" {
		t.Errorf("premature attribution: cur=%s evt=%s, want admit/sample_collected", prem.CurrentState, prem.EventType)
	}
	if !strings.Contains(prem.Attribution, "sample_collected") || !strings.Contains(prem.Attribution, "admit") {
		t.Errorf("premature attribution missing keywords: %q", prem.Attribution)
	}

	// Out_of_order must be baseline_set coming after alert_evaluated
	// (stage 1 from stage 4).
	ooo := vs[findKind(vs, KindOutOfOrder)]
	if ooo.EventType != "baseline_set" || ooo.CurrentState != "alert_evaluated" {
		t.Errorf("out_of_order attribution: cur=%s evt=%s, want alert_evaluated/baseline_set", ooo.CurrentState, ooo.EventType)
	}

	// Missing must point at discharge (stream stopped at sample_collected).
	miss := vs[findKind(vs, KindMissing)]
	if miss.ExpectedState != "discharge" {
		t.Errorf("missing expected_state: %s, want discharge", miss.ExpectedState)
	}
	if miss.Severity != 3 {
		t.Errorf("missing severity: %d, want 3 (flying-inspection key)", miss.Severity)
	}

	// Timestamp_drift must mention gap and threshold in the attribution.
	// Task #20: ICU default drift threshold tightened to 30s, so the
	// attribution text says "30s" not "300s".
	td := vs[findKind(vs, KindTimestampDrift)]
	if !strings.Contains(td.Attribution, "gap=") || !strings.Contains(td.Attribution, "30s") {
		t.Errorf("timestamp_drift attribution missing gap/threshold keywords: %q", td.Attribution)
	}

	// Data_blank must point at event_type (the field that was missing).
	db := vs[findKind(vs, KindDataBlank)]
	if !strings.Contains(db.Attribution, "event_type") {
		t.Errorf("data_blank attribution missing field keyword: %q", db.Attribution)
	}
}

// TestICUFSM_Reset: a Reset clears state and violations.
func TestICUFSM_Reset(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	_, v := fsm.Accept(icuEvent("sample_collected", "<P-EX-001>", "<DEV-001>", base))
	if v == nil || v.Kind != KindPremature {
		t.Fatalf("first accept: want premature, got %+v", v)
	}
	fsm.Reset("<P-EX-002>")
	if fsm.State() != IStateAdmit {
		t.Errorf("after reset state: %s", fsm.State())
	}
	if fsm.Patient() != "<P-EX-002>" {
		t.Errorf("after reset patient: %s", fsm.Patient())
	}
	if v := fsm.Violations(); len(v) != 0 {
		t.Errorf("after reset violations: %d", len(v))
	}
}

// TestICUFSM_UnknownEvent: an event_type not in the rules.Events table
// produces an unknown_event violation (severity 0) and the FSM stays put.
func TestICUFSM_UnknownEvent(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	ok, v := fsm.Accept(icuEvent("precheck", "<P-EX-001>", "<DEV-001>", base)) // precheck is transfusion
	if ok {
		t.Errorf("unknown event was accepted")
	}
	if v == nil || v.Kind != KindUnknownEvent {
		t.Errorf("expected unknown_event violation, got %+v", v)
	}
	if fsm.State() != IStateAdmit {
		t.Errorf("FSM should stay in admit, got %s", fsm.State())
	}
}

// TestICUFSM_TimestampDrift_Threshold: an event whose gap from the
// previous exceeds the threshold yields exactly one timestamp_drift
// violation, severity 1. Note: drift is a side-channel check; when the
// event itself is legal, Accept returns (true, nil) and the drift is
// retrievable only via Violations().
//
// Task #20: ICU default drift threshold tightened from 300 s to 30 s
// (real ICU monitor sampling cadence). The test now exercises
// 25 s < threshold (no drift) and 60 s > threshold (drift) instead
// of the historical 4 min / 6 min pair.
func TestICUFSM_TimestampDrift_Threshold(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	// First event — initial state, no drift check.
	if _, v := fsm.Accept(icuEvent("admit", "<P-EX-001>", "<DEV-001>", base)); v != nil {
		t.Fatalf("first event: unexpected violation %+v", v)
	}
	// 25-second gap (< 30s threshold → no drift).
	if _, v := fsm.Accept(icuEvent("baseline_set", "<P-EX-001>", "<DEV-001>", base.Add(25*time.Second))); v != nil {
		t.Errorf("25s gap should not drift: %+v", v)
	}
	if got := fsm.Violations(); len(got) != 0 {
		t.Errorf("25s gap should not produce any violations, got %+v", got)
	}
	// 60-second gap (> 30s threshold → drift). The transition is legal
	// (we are in baseline_set, monitoring_loop is a valid forward step)
	// so Accept returns (true, nil) but the FSM has accumulated a drift
	// violation we must inspect via Violations().
	ok, v := fsm.Accept(icuEvent("monitoring_loop", "<P-EX-001>", "<DEV-001>", base.Add(85*time.Second)))
	if !ok {
		t.Errorf("monitoring_loop should be legal, got ok=%v v=%+v", ok, v)
	}
	vs := fsm.Violations()
	var drift *Violation
	for i := range vs {
		if vs[i].Kind == KindTimestampDrift {
			drift = &vs[i]
			break
		}
	}
	if drift == nil {
		t.Fatalf("60s gap should produce drift violation; got %+v", vs)
	}
	if drift.Severity != 1 {
		t.Errorf("drift severity: %d, want 1", drift.Severity)
	}
	if !strings.Contains(drift.Attribution, "60s") && !strings.Contains(drift.Attribution, "> 30s") {
		t.Errorf("drift attribution should mention gap / 30s threshold: %q", drift.Attribution)
	}
}

// TestICUFSM_DataBlank: events with missing required fields (event_type /
// timestamp / patient_placeholder) emit data_blank violations, with
// severity 1.
func TestICUFSM_DataBlank(t *testing.T) {
	rules := loadICURules(t)
	cases := []struct {
		name string
		ev   ingest.Event
	}{
		{
			"missing event_type",
			ingest.Event{Domain: ingest.DomainICU, PatientPH: "<P-EX-001>", EventType: "", Timestamp: time.Now(), DevicePH: "<DEV-001>"},
		},
		{
			"missing device_id",
			ingest.Event{Domain: ingest.DomainICU, PatientPH: "<P-EX-001>", EventType: "admit", Timestamp: time.Now(), DevicePH: ""},
		},
		{
			"missing patient_placeholder",
			ingest.Event{Domain: ingest.DomainICU, PatientPH: "", EventType: "admit", Timestamp: time.Now(), DevicePH: "<DEV-001>"},
		},
		{
			"missing timestamp",
			ingest.Event{Domain: ingest.DomainICU, PatientPH: "<P-EX-001>", EventType: "admit", Timestamp: time.Time{}, DevicePH: "<DEV-001>"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fsm := NewICUFSM(rules, "<P-EX-001>")
			_, v := fsm.Accept(c.ev)
			if v == nil || v.Kind != KindDataBlank {
				t.Fatalf("want data_blank, got %+v", v)
			}
			if v.Severity != 1 {
				t.Errorf("data_blank severity: %d, want 1", v.Severity)
			}
		})
	}
}

// TestICUFSM_ViolationsJSON ensures the violation record is JSON-serialisable
// with all the fields the React Flow render / JSON-LD export rely on.
func TestICUFSM_ViolationsJSON(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	_, _ = fsm.Accept(icuEvent("sample_collected", "<P-EX-001>", "<DEV-001>", base))
	vs := fsm.Violations()
	if len(vs) == 0 {
		t.Fatal("no violations produced")
	}
	for _, v := range vs {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		s := string(b)
		for _, k := range []string{"kind", "severity", "patient_placeholder", "attribution", "rule_version", "province_id", "domain"} {
			if !strings.Contains(s, k) {
				t.Errorf("JSON missing key %q: %s", k, s)
			}
		}
		if !strings.Contains(s, `"domain":"icu"`) {
			t.Errorf("JSON domain should be icu: %s", s)
		}
	}
}

// TestICUFSM_MultiplePatients: per-patient state separation. The
// cross-domain router (task #6) will own the dispatch; here we just check
// that constructing + Reset() + Accept() preserves per-patient violations.
func TestICUFSM_MultiplePatients(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "<P-EX-001>")
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	// Patient 1: legal chain.
	for _, e := range []ingest.Event{
		icuEvent("admit", "<P-EX-001>", "<DEV-001>", base),
		icuEvent("baseline_set", "<P-EX-001>", "<DEV-001>", base.Add(1*time.Minute)),
		icuEvent("monitoring_loop", "<P-EX-001>", "<DEV-001>", base.Add(2*time.Minute)),
		icuEvent("discharge", "<P-EX-001>", "<DEV-001>", base.Add(3*time.Minute)),
	} {
		if ok, _ := fsm.Accept(e); !ok {
			t.Fatalf("patient 1 legal rejected: %s", e.EventType)
		}
	}
	if got := fsm.State(); got != IStateDischarge {
		t.Errorf("patient 1 final state: %s", got)
	}
	fsm.Reset("<P-EX-002>")
	if got := fsm.State(); got != IStateAdmit {
		t.Errorf("after reset state: %s, want admit", got)
	}
	// Patient 2: only one event, then finalize → missing(alert_evaluated, discharge).
	_, _ = fsm.Accept(icuEvent("admit", "<P-EX-002>", "<DEV-001>", base.Add(5*time.Minute)))
	fsm.Finalize()
	vs := fsm.Violations()
	// Patient 2 should contribute missing violations only — patient 1's
	// violations are cleared by Reset.
	missCount := 0
	for _, v := range vs {
		if v.Kind == KindMissing {
			missCount++
		}
	}
	if missCount == 0 {
		t.Errorf("patient 2 should produce missing violations, got %+v", vs)
	}
	// All surviving violations must be tagged with patient 2.
	for _, v := range vs {
		if v.PatientPH != "<P-EX-002>" {
			t.Errorf("post-reset violation leaked from patient 1: %+v", v)
		}
	}
}