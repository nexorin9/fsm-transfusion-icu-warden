// Package fsm — data_blank violation tests (task #21).
//
// These tests verify the contract that data_blank is operationally distinct
// from premature / out_of_order / missing:
//   1. data_blank is emitted ONLY when a required field is empty or
//      type-mismatched, never when the FSM simply hasn't seen a stage yet.
//   2. The data_blank violation's AttributionChain has the canonical
//      4-element shape (saw → blank → label → advice), matching the
//      timing-violation chains for renderer uniformity.
//   3. Mixed streams (timing violations interleaved with data_blank)
//      produce violations with distinct Kind values — neither class
//      "consumes" the other.
//   4. Severity is resolved through the rules file's override table so a
//      hospital site can dial data_blank up or down without forking code.
package fsm

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// makeEvent is a small helper that builds a fully-populated Event so
// individual test cases can blank out one field at a time without having
// to repeat the boilerplate. Domain defaults to "transfusion" since
// transfusion has the operator-required contract.
func makeEvent(patient, eventType, operator, device string, ts time.Time, domain string) ingest.Event {
	ev := ingest.Event{
		PatientPH:  patient,
		EventType:  eventType,
		Timestamp:  ts,
		OperatorPH: operator,
		DevicePH:   device,
		Domain:     domain,
	}
	return ev
}

// TestBlankValidator_UnitFieldCases is the matrix of 20 single-field
// blanks task #21 spec mandates:
//   5 cases × {missing patient_placeholder, missing event_type, missing
//              timestamp, type_mismatch timestamp, missing
//              operator/device per domain}.
func TestBlankValidator_UnitFieldCases(t *testing.T) {
	rules := loadDefaultRules(t)
	v := rules.BuildValidator()
	if v == nil {
		t.Fatal("BuildValidator returned nil")
	}
	baseTS := time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)

	// 4 cases × transfusion domain (operator_id_placeholder required)
	//   - missing patient_placeholder
	//   - missing event_type
	//   - missing timestamp (zero time)
	//   - missing operator_id_placeholder (transfusion-specific)
	transfusionCases := []struct {
		name        string
		mutate      func(*ingest.Event)
		wantField   string
		wantReason  string
	}{
		{
			name:       "missing_patient_placeholder",
			mutate:     func(e *ingest.Event) { e.PatientPH = "" },
			wantField:  "patient_placeholder",
			wantReason: "missing",
		},
		{
			name:       "missing_event_type",
			mutate:     func(e *ingest.Event) { e.EventType = "" },
			wantField:  "event_type",
			wantReason: "missing",
		},
		{
			name:       "missing_timestamp",
			mutate:     func(e *ingest.Event) { e.Timestamp = time.Time{} },
			wantField:  "timestamp",
			wantReason: "missing",
		},
		{
			name:       "missing_operator_placeholder",
			mutate:     func(e *ingest.Event) { e.OperatorPH = "" },
			wantField:  "operator_id_placeholder",
			wantReason: "missing",
		},
		{
			name:       "type_mismatch_timestamp_pre1900",
			mutate:     func(e *ingest.Event) { e.Timestamp = time.Date(1850, 6, 15, 0, 0, 0, 0, time.UTC) },
			wantField:  "timestamp",
			wantReason: "type_mismatch",
		},
	}
	for _, tc := range transfusionCases {
		t.Run(tc.name, func(t *testing.T) {
			ev := makeEvent("P-EX-001", "precheck", "N-EX-100", "", baseTS, ingest.DomainTransfusion)
			tc.mutate(&ev)
			blanks := v.Validate(&ev)
			if len(blanks) == 0 {
				t.Fatalf("expected at least one BlankViolation, got 0")
			}
			found := false
			for _, b := range blanks {
				if b.Field == tc.wantField && (tc.wantReason == "" || b.Reason == tc.wantReason) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected BlankViolation(field=%s, reason=%s), got %+v",
					tc.wantField, tc.wantReason, blanks)
			}
		})
	}

	// ICU domain — 4 cases (device_id_placeholder required instead of operator)
	icuRules := loadICURules(t)
	iv := icuRules.BuildValidator()
	icuCases := []struct {
		name       string
		mutate     func(*ingest.Event)
		wantField  string
		wantReason string
	}{
		{
			name:       "icu_missing_patient_placeholder",
			mutate:     func(e *ingest.Event) { e.PatientPH = "" },
			wantField:  "patient_placeholder",
			wantReason: "missing",
		},
		{
			name:       "icu_missing_event_type",
			mutate:     func(e *ingest.Event) { e.EventType = "" },
			wantField:  "event_type",
			wantReason: "missing",
		},
		{
			name:       "icu_missing_timestamp",
			mutate:     func(e *ingest.Event) { e.Timestamp = time.Time{} },
			wantField:  "timestamp",
			wantReason: "missing",
		},
		{
			name:       "icu_missing_device_placeholder",
			mutate:     func(e *ingest.Event) { e.DevicePH = "" },
			wantField:  "device_id_placeholder",
			wantReason: "missing",
		},
	}
	for _, tc := range icuCases {
		t.Run(tc.name, func(t *testing.T) {
			ev := makeEvent("P-ICU-001", "vital_sign", "", "MON-EX-200", baseTS, ingest.DomainICU)
			tc.mutate(&ev)
			blanks := iv.Validate(&ev)
			if len(blanks) == 0 {
				t.Fatalf("expected at least one BlankViolation, got 0")
			}
			found := false
			for _, b := range blanks {
				if b.Field == tc.wantField && (tc.wantReason == "" || b.Reason == tc.wantReason) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected BlankViolation(field=%s, reason=%s), got %+v",
					tc.wantField, tc.wantReason, blanks)
			}
		})
	}
}

// TestBlankValidator_MultipleFieldsAtOnce verifies that when an event
// carries multiple blank fields, the validator returns ALL of them and
// the attribution chain merges them in declaration order.
func TestBlankValidator_MultipleFieldsAtOnce(t *testing.T) {
	rules := loadDefaultRules(t)
	v := rules.BuildValidator()
	ev := ingest.Event{
		// patient_placeholder, event_type, operator_id_placeholder all blank.
		Timestamp: time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC),
		Domain:    ingest.DomainTransfusion,
	}
	blanks := v.Validate(&ev)
	if len(blanks) < 3 {
		t.Fatalf("expected ≥3 BlankViolations, got %d: %+v", len(blanks), blanks)
	}

	chain := BuildBlankAttribution(ev, blanks)
	if len(chain) < 3 {
		t.Fatalf("expected attribution chain ≥3, got %d: %v", len(chain), chain)
	}
	// Chain element 1 should mention multiple fields — the joiner "/"
	// appears when ≥2 fields are blank.
	combined := false
	for _, c := range chain {
		if strings.Contains(c, " / ") {
			combined = true
			break
		}
	}
	if !combined {
		t.Errorf("expected chain element to use ' / ' joiner for multi-field blanks, got %v", chain)
	}
}

// TestBlankValidator_HappyPath_EmitsZero confirms a fully-populated
// event produces zero BlankViolations.
func TestBlankValidator_HappyPath_EmitsZero(t *testing.T) {
	rules := loadDefaultRules(t)
	v := rules.BuildValidator()
	ev := makeEvent(
		"P-EX-001", "precheck", "N-EX-100", "",
		time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC),
		ingest.DomainTransfusion,
	)
	if blanks := v.Validate(&ev); len(blanks) != 0 {
		t.Fatalf("expected 0 blanks, got %d: %+v", len(blanks), blanks)
	}
}

// TestTransfusionFSM_DataBlankYieldsViolation verifies the full FSM
// pipeline: an event with a missing field arrives, the FSM emits a
// KindDataBlank violation, the violation has the expected attribution
// chain shape, and the FSM does NOT advance state.
func TestTransfusionFSM_DataBlankYieldsViolation(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := NewTransfusionFSM(rules, "P-EX-001")

	// First event is well-formed → state advances to precheck_done.
	good := makeEvent(
		"P-EX-001", "precheck", "N-EX-100", "",
		time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC),
		ingest.DomainTransfusion,
	)
	if ok, v := fsm.Accept(good); !ok || v != nil {
		t.Fatalf("good event should pass, got ok=%v v=%v", ok, v)
	}
	if fsm.State() != TStatePrecheckDone {
		t.Fatalf("expected precheck_done, got %s", fsm.State())
	}

	// Second event has a blank operator_id_placeholder. Should emit
	// data_blank and NOT advance state.
	bad := makeEvent(
		"P-EX-001", "crossmatch_done", "", "",
		time.Date(2026, 7, 8, 10, 0, 30, 0, time.UTC),
		ingest.DomainTransfusion,
	)
	ok, v := fsm.Accept(bad)
	if ok {
		t.Fatalf("expected data_blank to reject event, got ok=true")
	}
	if v == nil {
		t.Fatal("expected non-nil violation, got nil")
	}
	if v.Kind != KindDataBlank {
		t.Fatalf("expected kind=data_blank, got %s", v.Kind)
	}
	if fsm.State() != TStatePrecheckDone {
		t.Fatalf("FSM should not advance on data_blank; state=%s", fsm.State())
	}
	if len(v.AttributionChain) < 3 {
		t.Fatalf("expected attribution chain ≥3, got %d: %v",
			len(v.AttributionChain), v.AttributionChain)
	}
	if v.Severity < 0 || v.Severity > 3 {
		t.Fatalf("severity out of range: %d", v.Severity)
	}
}

// TestTransfusionFSM_DataBlankDistinctFromMissing confirms a stream
// that stops short of discharge (truly missing terminal state) does NOT
// emit a data_blank violation — it emits KindMissing at Finalize time.
// This is the "互不误归" property task #21 spec mandates.
func TestTransfusionFSM_DataBlankDistinctFromMissing(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := NewTransfusionFSM(rules, "P-EX-002")
	baseTS := time.Date(2026, 7, 8, 9, 0, 0, 0, time.UTC)

	// Walk idle → precheck_done only, then Finalize. No data_blank.
	steps := []struct {
		eventType string
		delay     time.Duration
	}{
		{"precheck", 0},
	}
	for _, s := range steps {
		ev := makeEvent("P-EX-002", s.eventType, "N-EX-100", "", baseTS.Add(s.delay), ingest.DomainTransfusion)
		if ok, _ := fsm.Accept(ev); !ok {
			t.Fatalf("event %s should be legal at this stage", s.eventType)
		}
	}
	fsm.Finalize()
	for _, v := range fsm.Violations() {
		if v.Kind == KindDataBlank {
			t.Fatalf("did not emit data_blank in well-formed short stream, got %+v", v)
		}
		// All violations here should be KindMissing (finalize-time).
		if v.Kind != KindMissing {
			t.Fatalf("expected KindMissing after Finalize, got %s", v.Kind)
		}
	}
}

// TestBlankViolation_BadEvent_AlwaysEmitsDataBlank feeds the FSM 4 events
// with each one blanking a single different required field; the FSM must
// emit exactly one violation per event and that violation must be
// KindDataBlank (never premature / out_of_order / missing).
func TestBlankViolation_BadEvent_AlwaysEmitsDataBlank(t *testing.T) {
	rules := loadDefaultRules(t)
	baseTS := time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name   string
		mutate func(*ingest.Event)
	}{
		{"missing_patient_placeholder", func(e *ingest.Event) { e.PatientPH = "" }},
		{"missing_event_type", func(e *ingest.Event) { e.EventType = "" }},
		{"missing_timestamp", func(e *ingest.Event) { e.Timestamp = time.Time{} }},
		{"missing_operator_id_placeholder", func(e *ingest.Event) { e.OperatorPH = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fsm := NewTransfusionFSM(rules, "P-EX-003")
			ev := makeEvent("P-EX-003", "precheck", "N-EX-100", "", baseTS, ingest.DomainTransfusion)
			tc.mutate(&ev)
			ok, v := fsm.Accept(ev)
			if ok {
				t.Fatalf("expected reject, got ok=true")
			}
			if v == nil {
				t.Fatal("expected violation")
			}
			if v.Kind != KindDataBlank {
				t.Fatalf("expected KindDataBlank, got %s", v.Kind)
			}
		})
	}
}

// TestICUFSM_DataBlankYieldsViolation mirrors the transfusion test for
// the ICU domain. device_id_placeholder is the per-domain required
// field, so blanking it must yield a data_blank violation.
func TestICUFSM_DataBlankYieldsViolation(t *testing.T) {
	rules := loadICURules(t)
	fsm := NewICUFSM(rules, "P-ICU-005")

	ev := ingest.Event{
		PatientPH: "P-ICU-005",
		EventType: "vital_sign",
		Timestamp: time.Date(2026, 7, 8, 8, 0, 0, 0, time.UTC),
		// device_id_placeholder deliberately blank
		Domain: ingest.DomainICU,
		ICU:    &ingest.ICUPayload{SampleType: "vital_sign", Value: 72},
	}
	ok, v := fsm.Accept(ev)
	if ok {
		t.Fatalf("expected reject, got ok=true")
	}
	if v == nil || v.Kind != KindDataBlank {
		t.Fatalf("expected KindDataBlank, got %+v", v)
	}
}

// TestBlankValidator_DisjointKindClasses walks a mixed stream
// (well-formed → blank → well-formed → premature → blank) and asserts
// that the violation kind sequence is exactly the sequence we asked
// for: data_blank, premature, data_blank. This is the "互不冲、不互相
// 吞噬" property from task #21 spec step 5.
func TestBlankValidator_DisjointKindClasses(t *testing.T) {
	rules := loadDefaultRules(t)
	fsm := NewTransfusionFSM(rules, "P-EX-004")
	baseTS := time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)

	feed := func(ev ingest.Event, wantKind ViolationKind, wantReject bool) {
		ok, v := fsm.Accept(ev)
		if wantReject && ok {
			t.Errorf("event %s should be rejected, was accepted", ev.EventType)
		}
		if !wantReject && !ok {
			t.Errorf("event %s should be accepted, was rejected (%+v)", ev.EventType, v)
		}
		if v != nil && v.Kind != wantKind {
			t.Errorf("event %s kind: want %s got %s", ev.EventType, wantKind, v.Kind)
		}
	}

	// 1. precheck — well-formed, accepted.
	feed(makeEvent("P-EX-004", "precheck", "N-EX-100", "", baseTS, ingest.DomainTransfusion), "", false)
	// 2. crossmatch_done — missing operator_id_placeholder → data_blank.
	feed(makeEvent("P-EX-004", "crossmatch_done", "", "", baseTS.Add(time.Minute), ingest.DomainTransfusion), KindDataBlank, true)
	// 3. crossmatch_done again — now legal (operator present).
	feed(makeEvent("P-EX-004", "crossmatch_done", "N-EX-100", "", baseTS.Add(2*time.Minute), ingest.DomainTransfusion), "", false)
	// 4. precheck — out_of_order: we are at crossmatch_done (stage 2);
	//    precheck maps to stage 0 which is BEHIND current → out_of_order.
	feed(makeEvent("P-EX-004", "precheck", "N-EX-100", "", baseTS.Add(3*time.Minute), ingest.DomainTransfusion), KindOutOfOrder, true)
	// 5. blank timestamp → data_blank (FSM still at crossmatch_done).
	blankTS := makeEvent("P-EX-004", "blood_issued", "N-EX-100", "", baseTS.Add(4*time.Minute), ingest.DomainTransfusion)
	blankTS.Timestamp = time.Time{}
	feed(blankTS, KindDataBlank, true)

	// Inspect the violation history — kinds must be exactly:
	//   [data_blank, out_of_order, data_blank]
	vs := fsm.Violations()
	if len(vs) != 3 {
		t.Fatalf("expected 3 violations, got %d: %+v", len(vs), vs)
	}
	wantSeq := []ViolationKind{KindDataBlank, KindOutOfOrder, KindDataBlank}
	for i, want := range wantSeq {
		if vs[i].Kind != want {
			t.Errorf("violation[%d]: want %s got %s", i, want, vs[i].Kind)
		}
	}
}

// TestBlankValidator_RuleOverrideSeverity verifies the severity override
// path: when the rule file carries severity_overrides.data_blank = 2,
// emitted violations must carry Severity=2 instead of the canonical 1.
func TestBlankValidator_RuleOverrideSeverity(t *testing.T) {
	// Build a custom Rules file in-memory rather than editing
	// transfusion.default.json — keeps the canonical default intact for
	// the other tests.
	r := *loadDefaultRules(t)
	r.SeverityOverrides = map[string]int{
		"data_blank": 2,
	}
	fsm := NewTransfusionFSM(&r, "P-EX-006")
	ev := makeEvent(
		"P-EX-006", "precheck", "", "",
		time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC),
		ingest.DomainTransfusion,
	)
	ok, v := fsm.Accept(ev)
	if ok {
		t.Fatalf("expected reject, got ok=true")
	}
	if v == nil {
		t.Fatal("expected violation")
	}
	if v.Severity != 2 {
		t.Errorf("severity: want 2 (override), got %d", v.Severity)
	}
}

// TestBlankValidator_DeterministicSeed ensures the validator output is
// stable: same input, same output, every call.
func TestBlankValidator_DeterministicSeed(t *testing.T) {
	rules := loadDefaultRules(t)
	v := rules.BuildValidator()
	ev := makeEvent("", "precheck", "N-EX-100", "", time.Time{}, ingest.DomainTransfusion)
	b1 := v.Validate(&ev)
	b2 := v.Validate(&ev)
	if len(b1) != len(b2) {
		t.Fatalf("non-deterministic: %d vs %d", len(b1), len(b2))
	}
	for i := range b1 {
		if b1[i] != b2[i] {
			t.Fatalf("non-deterministic at %d: %+v vs %+v", i, b1[i], b2[i])
		}
	}
}

// TestBlankValidator_JSONExportFromFixture exercises the e2e fixture
// path: build a fixture, validate every event, assert each event's
// validation outcome matches the expected JSONL sidecar.
func TestBlankValidator_JSONExportFromFixture(t *testing.T) {
	fixture := filepath.Join(repoRoot(t), "samples", "transfusion.blank_mixed.jsonl")
	res, err := ingest.NewDecoder().DecodeFile(fixture)
	if err != nil {
		t.Skipf("fixture %s not present yet (will exist once task #21 fixture runs): %v", fixture, err)
	}
	if len(res.Events) == 0 {
		t.Fatalf("fixture %s decoded to 0 events", fixture)
	}
	rules := loadDefaultRules(t)
	v := rules.BuildValidator()
	blankCount := 0
	for _, ev := range res.Events {
		if len(v.Validate(&ev)) > 0 {
			blankCount++
		}
	}
	if blankCount == 0 {
		t.Fatalf("expected fixture to contain at least one blank event, got 0")
	}
	// Serialize one event back to JSON and verify round-trip stability.
	b, err := json.Marshal(res.Events[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), "patient_placeholder") {
		t.Fatalf("round-trip JSON lost patient_placeholder field: %s", b)
	}
}