package fsm

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// repoRoot returns the absolute path to the project root (the directory
// holding rules/, samples/, engine/). It is computed relative to the test
// file's location so the test does not depend on the caller's working dir.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// thisFile = .../engine/internal/fsm/transfusion_test.go
	root, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	return root
}

func loadDefaultRules(t *testing.T) *Rules {
	t.Helper()
	path := filepath.Join(repoRoot(t), "rules", "transfusion.default.json")
	r, err := LoadRules(path)
	if err != nil {
		t.Fatalf("load default rules: %v", err)
	}
	return r
}

func loadGDRules(t *testing.T) *Rules {
	t.Helper()
	path := filepath.Join(repoRoot(t), "rules", "transfusion.GD.json")
	r, err := LoadRules(path)
	if err != nil {
		t.Fatalf("load GD rules: %v", err)
	}
	return r
}

// loadFixtureEvents reads a JSONL fixture into []ingest.Event. Bad lines
// fail the test (we expect a clean fixture file).
func loadFixtureEvents(t *testing.T, name string) []ingest.Event {
	t.Helper()
	path := filepath.Join(repoRoot(t), "samples", name)
	res, err := ingest.NewDecoder().DecodeFile(path)
	if err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if len(res.BadLines) != 0 {
		t.Fatalf("fixture has %d bad lines (expected 0)", len(res.BadLines))
	}
	return res.Events
}

// TestRulesLoad sanity-checks the JSON rule files load and have the
// expected stage chain.
func TestRulesLoad(t *testing.T) {
	d := loadDefaultRules(t)
	if d.Domain != "transfusion" {
		t.Errorf("domain: %s", d.Domain)
	}
	if d.ProvinceID != "DEFAULT" {
		t.Errorf("province_id: %s", d.ProvinceID)
	}
	wantStages := []string{"idle", "precheck_done", "crossmatch_done", "blood_issued", "transfusion_start", "double_sign_done", "transfusion_end"}
	if len(d.StageOrder) != len(wantStages) {
		t.Fatalf("stage order len: %d, want %d", len(d.StageOrder), len(wantStages))
	}
	for i, s := range wantStages {
		if d.StageOrder[i] != s {
			t.Errorf("stage[%d]: %s, want %s", i, d.StageOrder[i], s)
		}
	}
	if d.MaxDriftS != 300 {
		t.Errorf("max_drift_seconds: %d", d.MaxDriftS)
	}
}

// TestTransfusionFSM_HappyPath: a clean legal stream produces zero violations.
func TestTransfusionFSM_HappyPath(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := NewTransfusionFSM(rules, "<P-EX-001>")
	evs := []ingest.Event{
		mkEvent("precheck", "<P-EX-001>", "<OP-001>"),
		mkEvent("crossmatch_done", "<P-EX-001>", "<OP-002>"),
		mkEvent("blood_issued", "<P-EX-001>", "<OP-003>"),
		mkEvent("transfusion_start", "<P-EX-001>", "<OP-004>"),
		mkEvent("double_sign_done", "<P-EX-001>", "<OP-005>"),
		mkEvent("transfusion_end", "<P-EX-001>", "<OP-006>"),
	}
	for _, e := range evs {
		ok, _ := fsm.Accept(e)
		if !ok {
			t.Fatalf("legal event rejected: %s", e.EventType)
		}
	}
	if v := fsm.Finalize(); len(v) != 0 {
		t.Errorf("happy path produced %d missing violations: %+v", len(v), v)
	}
	if got := fsm.State(); got != TStateTransfusionEnd {
		t.Errorf("final state: %s", got)
	}
}

// TestTransfusionFSM_FixtureMVP1 is the regression test for spec.md MVP
// story 1: 7 events → 3 violations (1 premature, 1 out_of_order, 1 missing).
func TestTransfusionFSM_FixtureMVP1(t *testing.T) {
	rules := loadDefaultRules(t)
	evs := loadFixtureEvents(t, "transfusion.fsm_test.jsonl")
	fsm := NewTransfusionFSM(rules, "")
	for _, e := range evs {
		_, _ = fsm.Accept(e)
	}
	fsm.Finalize()
	vs := fsm.Violations()

	// Count by kind.
	counts := map[ViolationKind]int{}
	for _, v := range vs {
		counts[v.Kind]++
	}
	if counts[KindPremature] != 1 {
		t.Errorf("premature count: %d, want 1; vs=%+v", counts[KindPremature], vs)
	}
	if counts[KindOutOfOrder] != 1 {
		t.Errorf("out_of_order count: %d, want 1; vs=%+v", counts[KindOutOfOrder], vs)
	}
	if counts[KindMissing] != 1 {
		t.Errorf("missing count: %d, want 1; vs=%+v", counts[KindMissing], vs)
	}
	// The missing must point at transfusion_end (stream stopped at
	// double_sign_done, only one step remaining).
	missing := vs[findKind(vs, KindMissing)]
	if missing.ExpectedState != "transfusion_end" {
		t.Errorf("missing expected_state: %s, want transfusion_end", missing.ExpectedState)
	}
	if missing.Severity != 3 {
		t.Errorf("missing severity: %d, want 3 (flying-inspection key)", missing.Severity)
	}
	// Premature must point at blood_issued from precheck_done state.
	prem := vs[findKind(vs, KindPremature)]
	if prem.CurrentState != "precheck_done" || prem.EventType != "blood_issued" {
		t.Errorf("premature attribution: cur=%s evt=%s, want precheck_done/blood_issued", prem.CurrentState, prem.EventType)
	}
	// Attribution text must mention both placeholders so the LLM/UI layer
	// can quote it without re-deriving the chain.
	if !strings.Contains(prem.Attribution, "blood_issued") || !strings.Contains(prem.Attribution, "precheck_done") {
		t.Errorf("premature attribution missing keywords: %q", prem.Attribution)
	}
}

// TestTransfusionFSM_Reset: a Reset moves the FSM back to idle and clears
// the violation history.
func TestTransfusionFSM_Reset(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := NewTransfusionFSM(rules, "<P-EX-001>")
	_, v := fsm.Accept(mkEvent("blood_issued", "<P-EX-001>", "<OP-001>"))
	if v == nil || v.Kind != KindPremature {
		t.Fatalf("first accept: want premature, got %+v", v)
	}
	fsm.Reset("<P-EX-002>")
	if fsm.State() != TStateIdle {
		t.Errorf("after reset state: %s", fsm.State())
	}
	if fsm.Patient() != "<P-EX-002>" {
		t.Errorf("after reset patient: %s", fsm.Patient())
	}
	if v := fsm.Violations(); len(v) != 0 {
		t.Errorf("after reset violations: %d", len(v))
	}
}

// TestTransfusionFSM_UnknownEvent: an event_type not in the rules.Events
// table produces a "unknown_event" violation (severity 0) and the FSM
// stays in its current state.
func TestTransfusionFSM_UnknownEvent(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := NewTransfusionFSM(rules, "<P-EX-001>")
	ok, v := fsm.Accept(mkEvent("vital_sign_collected", "<P-EX-001>", "<OP-001>"))
	if ok {
		t.Errorf("unknown event was accepted")
	}
	if v == nil || v.Kind != KindUnknownEvent {
		t.Errorf("expected unknown_event violation, got %+v", v)
	}
	if fsm.State() != TStateIdle {
		t.Errorf("FSM should stay in idle, got %s", fsm.State())
	}
}

// TestTransfusionFSM_GD_DoubleSignDistinct: GD rules require ≥2 distinct
// operators before double_sign_done can transition. Single-operator stream
// gets a missing violation.
func TestTransfusionFSM_GD_DoubleSignDistinct(t *testing.T) {
	rules := loadGDRules(t)
	fsm := NewTransfusionFSM(rules, "<P-EX-001>")
	// In GD, the legal sequence is:
	//   precheck → crossmatch_done → (double_sign events) → double_sign_done
	//                                                  → blood_issued → transfusion_start → transfusion_end
	events := []ingest.Event{
		mkEvent("precheck", "<P-EX-001>", "<OP-001>"),
		mkEvent("crossmatch_done", "<P-EX-001>", "<OP-002>"),
		mkEvent("double_sign", "<P-EX-001>", "<OP-001>"),         // operator 1
		mkEvent("double_sign_done", "<P-EX-001>", "<OP-001>"),    // only 1 distinct operator → missing
	}
	for _, e := range events {
		_, _ = fsm.Accept(e)
	}
	vs := fsm.Violations()
	missingCount := 0
	for _, v := range vs {
		if v.Kind == KindMissing {
			missingCount++
		}
	}
	if missingCount == 0 {
		t.Errorf("expected missing violation when distinct operator count < required, got %+v", vs)
	}
}

// TestTransfusionFSM_GD_DoubleSignSatisfied: GD rules with 2 distinct
// operators pass.
func TestTransfusionFSM_GD_DoubleSignSatisfied(t *testing.T) {
	rules := loadGDRules(t)
	fsm := NewTransfusionFSM(rules, "<P-EX-001>")
	events := []ingest.Event{
		mkEvent("precheck", "<P-EX-001>", "<OP-001>"),
		mkEvent("crossmatch_done", "<P-EX-001>", "<OP-002>"),
		mkEvent("double_sign", "<P-EX-001>", "<OP-001>"),
		mkEvent("double_sign", "<P-EX-001>", "<OP-002>"),
		mkEvent("double_sign_done", "<P-EX-001>", "<OP-003>"),
		mkEvent("blood_issued", "<P-EX-001>", "<OP-004>"),
		mkEvent("transfusion_start", "<P-EX-001>", "<OP-005>"),
		mkEvent("transfusion_end", "<P-EX-001>", "<OP-006>"),
	}
	for _, e := range events {
		ok, v := fsm.Accept(e)
		if !ok && v != nil && v.Kind == KindMissing {
			t.Errorf("unexpected missing violation at %s: %s", e.EventType, v.Attribution)
		}
	}
	if fsm.State() != TStateTransfusionEnd {
		t.Errorf("final state: %s", fsm.State())
	}
}

// TestTransfusionFSM_ViolationsJSON ensures the violation record is
// JSON-serialisable with the documented fields. (The React Flow render
// and JSON-LD export both rely on this.)
func TestTransfusionFSM_ViolationsJSON(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := NewTransfusionFSM(rules, "<P-EX-001>")
	_, _ = fsm.Accept(mkEvent("blood_issued", "<P-EX-001>", "<OP-001>"))
	if v := fsm.Violations(); len(v) == 0 {
		t.Fatal("no violations produced")
	}
	for _, v := range fsm.Violations() {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		s := string(b)
		for _, k := range []string{"kind", "severity", "patient_placeholder", "attribution", "rule_version", "province_id"} {
			if !strings.Contains(s, k) {
				t.Errorf("JSON missing key %q: %s", k, s)
			}
		}
	}
}

func mkEvent(et, patient, operator string) ingest.Event {
	return ingest.Event{
		Domain:     ingest.DomainTransfusion,
		PatientPH:  patient,
		EventType:  et,
		OperatorPH: operator,
		DevicePH:   "<DEV-001>",
		// Set a default timestamp (task #21: data_blank validator requires it).
		// Tests that want to exercise the missing-timestamp branch build the
		// Event struct directly without going through mkEvent.
		Timestamp: time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC),
	}
}

func findKind(vs []Violation, k ViolationKind) int {
	for i, v := range vs {
		if v.Kind == k {
			return i
		}
	}
	return -1
}
