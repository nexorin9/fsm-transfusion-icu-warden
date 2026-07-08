package fsm

import (
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// mkDoubleSignEvent constructs a transfusion event with a stable
// timestamp and the requested operator placeholder. Used by the
// sub-FSM tests below so we can pin timestamps and avoid drift
// noise (task #20 covers drift detection explicitly).
func mkDoubleSignEvent(eventType, patient, operator string) ingest.Event {
	return ingest.Event{
		EventType:  eventType,
		PatientPH:  patient,
		OperatorPH: operator,
		Domain:     ingest.DomainTransfusion,
		Timestamp:  time.Date(2026, 7, 8, 8, 0, 0, 0, time.UTC),
	}
}

// TestDoubleSignSubFSM_TwoDistinctOperatorsSatisfies is the happy
// path: after 2 distinct operators sign, the next double_sign_done
// event is accepted by the main FSM and the FSM advances to
// double_sign_done. Zero violations.
func TestDoubleSignSubFSM_TwoDistinctOperatorsSatisfies(t *testing.T) {
	rules := loadGDRules(t)
	fsm := NewTransfusionFSM(rules, "<P-EX-SUB-001>")

	// Walk to double_sign_pending.
	for _, ev := range []ingest.Event{
		mkEvent("precheck", "<P-EX-SUB-001>", "<OP-A>"),
		mkEvent("crossmatch_done", "<P-EX-SUB-001>", "<OP-A>"),
	} {
		allowed, v := fsm.Accept(ev)
		if !allowed || v != nil {
			t.Fatalf("setup: Accept(%s) allowed=%v v=%v", ev.EventType, allowed, v)
		}
	}

	// Two distinct double_sign events from different operators.
	for _, op := range []string{"<OP-NURSE-1>", "<OP-NURSE-2>"} {
		allowed, v := fsm.Accept(mkDoubleSignEvent(ingest.TransfusionDoubleSign, "<P-EX-SUB-001>", op))
		if !allowed || v != nil {
			t.Fatalf("double_sign by %s rejected: allowed=%v v=%v", op, allowed, v)
		}
	}

	// Now double_sign_done should be accepted.
	allowed, v := fsm.Accept(mkDoubleSignEvent(ingest.TransfusionDoubleSignDone, "<P-EX-SUB-001>", "<OP-NURSE-2>"))
	if !allowed {
		t.Fatalf("double_sign_done rejected after 2 distinct ops: v=%v", v)
	}
	if fsm.State() != TStateDoubleSignDone {
		t.Fatalf("state after satisfied double_sign_done: %s, want %s", fsm.State(), TStateDoubleSignDone)
	}
	if got := len(fsm.Violations()); got != 0 {
		t.Fatalf("happy-path violations: %d, want 0 (%v)", got, fsm.Violations())
	}
}

// TestDoubleSignSubFSM_OneOperatorTriggersMissing: only one operator
// signs before double_sign_done arrives. The main FSM rejects the
// done event with a KindMissing violation and stays in
// double_sign_pending. The structured attribution chain names the
// sub-FSM, the sub-state, and the operator tally.
func TestDoubleSignSubFSM_OneOperatorTriggersMissing(t *testing.T) {
	rules := loadGDRules(t)
	fsm := NewTransfusionFSM(rules, "<P-EX-SUB-002>")

	for _, ev := range []ingest.Event{
		mkEvent("precheck", "<P-EX-SUB-002>", "<OP-A>"),
		mkEvent("crossmatch_done", "<P-EX-SUB-002>", "<OP-A>"),
	} {
		_, _ = fsm.Accept(ev)
	}

	// Only one distinct operator signs.
	allowed, _ := fsm.Accept(mkDoubleSignEvent(ingest.TransfusionDoubleSign, "<P-EX-SUB-002>", "<OP-NURSE-1>"))
	if !allowed {
		t.Fatal("first double_sign rejected")
	}

	// double_sign_done arrives → should be rejected.
	allowed, v := fsm.Accept(mkDoubleSignEvent(ingest.TransfusionDoubleSignDone, "<P-EX-SUB-002>", "<OP-NURSE-1>"))
	if allowed {
		t.Fatal("double_sign_done should be rejected when only 1 distinct op has signed")
	}
	if v == nil {
		t.Fatal("expected violation pointer on rejected double_sign_done")
	}
	if v.Kind != KindMissing {
		t.Errorf("violation kind: %s, want %s", v.Kind, KindMissing)
	}
	if v.CurrentState != string(TStateDoubleSignPending) {
		t.Errorf("violation current_state: %s, want %s", v.CurrentState, TStateDoubleSignPending)
	}
	// Attribution chain must mention the sub-FSM and the operator tally.
	chainText := strings.Join(v.AttributionChain, "|")
	if !strings.Contains(chainText, "双人核对 sub-FSM") {
		t.Errorf("chain missing sub-FSM label: %v", v.AttributionChain)
	}
	if !strings.Contains(chainText, "1/2") {
		t.Errorf("chain missing tally 1/2: %v", v.AttributionChain)
	}
	if !strings.Contains(chainText, "缺第二操作者") {
		t.Errorf("chain missing '缺第二操作者' label: %v", v.AttributionChain)
	}
	if fsm.State() != TStateDoubleSignPending {
		t.Errorf("FSM should stay in double_sign_pending after rejection, got %s", fsm.State())
	}
}

// TestDoubleSignSubFSM_SameOperatorSignedTwice: when Distinct=true
// (GD rule), two signatures from the *same* operator still count as
// only 1 distinct operator — the second one does not advance the
// sub-FSM and the subsequent double_sign_done still gets a KindMissing
// violation attributed to "缺第二操作者".
func TestDoubleSignSubFSM_SameOperatorSignedTwice(t *testing.T) {
	rules := loadGDRules(t)
	if !rules.DoubleSign.Distinct {
		t.Fatal("GD rules should require distinct operators")
	}
	fsm := NewTransfusionFSM(rules, "<P-EX-SUB-003>")

	for _, ev := range []ingest.Event{
		mkEvent("precheck", "<P-EX-SUB-003>", "<OP-A>"),
		mkEvent("crossmatch_done", "<P-EX-SUB-003>", "<OP-A>"),
	} {
		_, _ = fsm.Accept(ev)
	}

	// Same operator signs twice (distinct mode: still 1 distinct).
	for i := 0; i < 2; i++ {
		allowed, _ := fsm.Accept(mkDoubleSignEvent(ingest.TransfusionDoubleSign, "<P-EX-SUB-003>", "<OP-NURSE-1>"))
		if !allowed {
			t.Fatalf("double_sign #%d rejected (should self-loop)", i+1)
		}
	}

	// The sub-FSM should report only 1 distinct operator collected.
	if got := len(fsm.SubFSM().Collected()); got != 1 {
		t.Fatalf("sub-FSM collected distinct count: %d, want 1", got)
	}

	// double_sign_done arrives → still rejected.
	allowed, v := fsm.Accept(mkDoubleSignEvent(ingest.TransfusionDoubleSignDone, "<P-EX-SUB-003>", "<OP-NURSE-1>"))
	if allowed {
		t.Fatal("double_sign_done should still be rejected with 1 distinct op")
	}
	if v == nil || v.Kind != KindMissing {
		t.Fatalf("expected KindMissing violation, got %+v", v)
	}
	// Attribution must mention operator placeholder to support audit.
	chainText := strings.Join(v.AttributionChain, "|")
	if !strings.Contains(chainText, "<OP-NURSE-1>") {
		t.Errorf("chain missing collected operator placeholder: %v", v.AttributionChain)
	}
}

// TestDoubleSignSubFSM_TimeMismatchedAndInterleavedOtherEvents:
// other events interleaved between the two signatures (e.g. an extra
// double_sign after a stray device_heartbeat) must not pollute the
// operator tally or the sub-FSM state. The two real signatures (with
// distinct operators) still satisfy the sub-FSM.
func TestDoubleSignSubFSM_TimeMismatchedAndInterleavedOtherEvents(t *testing.T) {
	rules := loadGDRules(t)
	fsm := NewTransfusionFSM(rules, "<P-EX-SUB-004>")

	for _, ev := range []ingest.Event{
		mkEvent("precheck", "<P-EX-SUB-004>", "<OP-A>"),
		mkEvent("crossmatch_done", "<P-EX-SUB-004>", "<OP-A>"),
	} {
		_, _ = fsm.Accept(ev)
	}

	// First sign, then an "out-of-band" event that does NOT contribute
	// to the operator tally (and is not in the rules → unknown_event),
	// then the second sign. Order matters: stray must not pollute.
	_, _ = fsm.Accept(mkDoubleSignEvent(ingest.TransfusionDoubleSign, "<P-EX-SUB-004>", "<OP-NURSE-1>"))
	stray := ingest.Event{
		EventType:  "device_heartbeat",
		PatientPH:  "<P-EX-SUB-004>",
		OperatorPH: "<OP-NURSE-1>",
		Domain:     ingest.DomainTransfusion,
		Timestamp:  time.Date(2026, 7, 8, 8, 0, 0, 0, time.UTC),
	}
	allowed, v := fsm.Accept(stray)
	if allowed || v == nil || v.Kind != KindUnknownEvent {
		t.Fatalf("stray event should produce unknown_event violation, got allowed=%v v=%+v", allowed, v)
	}

	_, _ = fsm.Accept(mkDoubleSignEvent(ingest.TransfusionDoubleSign, "<P-EX-SUB-004>", "<OP-NURSE-2>"))

	// After stray event, the main FSM must still be in double_sign_pending
	// (stray did NOT advance state) and the sub-FSM must still record 2 distinct.
	if fsm.State() != TStateDoubleSignPending {
		t.Fatalf("state after stray: %s, want %s", fsm.State(), TStateDoubleSignPending)
	}
	if got := len(fsm.SubFSM().Collected()); got != 2 {
		t.Fatalf("sub-FSM collected: %d, want 2 (stray event must not pollute)", got)
	}

	// double_sign_done is now allowed.
	allowed, v = fsm.Accept(mkDoubleSignEvent(ingest.TransfusionDoubleSignDone, "<P-EX-SUB-004>", "<OP-NURSE-2>"))
	if !allowed {
		t.Fatalf("double_sign_done rejected after 2 distinct ops + stray: v=%+v", v)
	}
	if fsm.State() != TStateDoubleSignDone {
		t.Fatalf("state after done: %s, want %s", fsm.State(), TStateDoubleSignDone)
	}
}

// TestDoubleSignSubFSM_MainFSMSkipsSubFSM: double_sign_done arrives
// after only ONE double_sign event has been recorded by the main FSM
// (just enough to push it into double_sign_pending). The sub-FSM has
// only one distinct operator, so the missing violation should
// attribute the empty second-operator slot and the awaiting_sign2
// sub-state (1/2 collected).
func TestDoubleSignSubFSM_MainFSMSkipsSubFSM(t *testing.T) {
	rules := loadGDRules(t)
	fsm := NewTransfusionFSM(rules, "<P-EX-SUB-005>")

	for _, ev := range []ingest.Event{
		mkEvent("precheck", "<P-EX-SUB-005>", "<OP-A>"),
		mkEvent("crossmatch_done", "<P-EX-SUB-005>", "<OP-A>"),
	} {
		_, _ = fsm.Accept(ev)
	}

	// Push the FSM into double_sign_pending with exactly ONE operator.
	// This is the "main FSM skipped the second operator" scenario.
	allowed, _ := fsm.Accept(mkDoubleSignEvent(ingest.TransfusionDoubleSign, "<P-EX-SUB-005>", "<OP-NURSE-1>"))
	if !allowed {
		t.Fatal("first double_sign rejected")
	}

	// Sanity: state should be double_sign_pending with 1 collected.
	if fsm.State() != TStateDoubleSignPending {
		t.Fatalf("pre-state: %s, want %s", fsm.State(), TStateDoubleSignPending)
	}
	if got := len(fsm.SubFSM().Collected()); got != 1 {
		t.Fatalf("sub-FSM should have 1 operator pre-event, got %d", got)
	}

	allowed, v := fsm.Accept(mkDoubleSignEvent(ingest.TransfusionDoubleSignDone, "<P-EX-SUB-005>", "<OP-NURSE-1>"))
	if allowed {
		t.Fatal("double_sign_done with only 1 distinct op must be rejected")
	}
	if v == nil || v.Kind != KindMissing {
		t.Fatalf("expected KindMissing, got %+v", v)
	}

	// The sub-state must read awaiting_sign2 (1/2 collected).
	chainText := strings.Join(v.AttributionChain, "|")
	if !strings.Contains(chainText, "awaiting_sign2") {
		t.Errorf("chain should mention awaiting_sign2, got: %v", v.AttributionChain)
	}
	if !strings.Contains(chainText, "1/2") {
		t.Errorf("chain should mention tally 1/2, got: %v", v.AttributionChain)
	}
	if !strings.Contains(chainText, "建议") {
		t.Errorf("chain should include the suggestion line, got: %v", v.AttributionChain)
	}
	if !strings.Contains(chainText, "<OP-NURSE-1>") {
		t.Errorf("chain should include the collected operator placeholder, got: %v", v.AttributionChain)
	}

	// After the rejection the sub-FSM must still hold the one
	// operator (not rolled back) and the main FSM must still be in
	// double_sign_pending.
	if got := len(fsm.SubFSM().Collected()); got != 1 {
		t.Errorf("sub-FSM should retain the 1 operator after rejection, got %d", got)
	}
	if fsm.State() != TStateDoubleSignPending {
		t.Errorf("main FSM should remain in double_sign_pending, got %s", fsm.State())
	}
}

// TestBuildSubFSMAttribution_KnownShape ensures the helper itself
// produces a stable 7-element chain and the short summary names the
// sub-FSM + tally. This is a contract test for the violation-package
// helper, independent of the FSM driver.
func TestBuildSubFSMAttribution_KnownShape(t *testing.T) {
	got := violation.BuildSubFSMAttribution(violation.SubFSMAttributionContext{
		Kind:           violation.SubFSMKindDoubleSign,
		SubState:       "awaiting_sign2",
		CurrentState:   "double_sign_pending",
		EventType:      "double_sign_done",
		ExpectedStates: []string{"double_sign_pending"},
		Collected:      []string{"<OP-A>", "<OP-B>"},
		Required:       2,
		Distinct:       true,
	})

	if len(got) < 6 {
		t.Fatalf("chain too short: %d elements, want ≥6 (%v)", len(got), got)
	}
	wantContains := []string{
		"双人核对 sub-FSM",
		"awaiting_sign2",
		"double_sign_pending",
		"2/2",
		"<OP-A>",
		"<OP-B>",
		"缺第二操作者",
		"建议",
	}
	for _, want := range wantContains {
		if !contains(got, want) {
			t.Errorf("chain missing %q: %v", want, got)
		}
	}

	short := violation.BuildSubFSMAttributionShort(violation.SubFSMAttributionContext{
		Kind:         violation.SubFSMKindDoubleSign,
		SubState:     "awaiting_sign1",
		CurrentState: "double_sign_pending",
		EventType:    "double_sign_done",
		Collected:    nil,
		Required:     2,
		Distinct:     true,
	})
	if !strings.Contains(short, "双人核对 sub-FSM") || !strings.Contains(short, "0/2") {
		t.Errorf("short summary wrong: %q", short)
	}
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

// TestTransfusionSubFSM_Fixture30 drives the 30-event fixture
// (samples/transfusion.subfsm.jsonl) through the CrossDomainRouter
// with the GD rules and asserts each of the four scenarios produces
// the expected violation counts and kinds:
//
//	A (2 distinct operators) → 0 violations  (clean happy path)
//	B (1 operator only)      → ≥1 missing
//	C (same operator × 2)    → ≥1 missing
//	D (time错位 + done early) → ≥1 missing
//
// The fixture is regenerated by samples/_gen_subfsm_fixture.py and
// lives under samples/ so the regression is end-to-end (file →
// decoder → FSM → router → violations).
func TestTransfusionSubFSM_Fixture30(t *testing.T) {
	rules := loadGDRules(t)
	events := loadFixtureEvents(t, "transfusion.subfsm.jsonl")
	if len(events) != 30 {
		t.Fatalf("fixture size: got %d events, want 30", len(events))
	}

	// Bucket violations by encounter_id (mirrors the CLI's bucketing
	// logic so the test stays faithful to end-to-end behaviour).
	buckets := map[string][]violation.Violation{}
	patients := map[string]*TransfusionFSM{}
	for _, ev := range events {
		f, ok := patients[ev.PatientPH]
		if !ok {
			f = NewTransfusionFSM(rules, ev.PatientPH)
			patients[ev.PatientPH] = f
		}
		allowed, v := f.Accept(ev)
		_ = allowed
		if v != nil {
			buckets[ev.PatientPH] = append(buckets[ev.PatientPH], *v)
		}
	}
	// Finalize each FSM to surface stage-skip missing violations.
	for _, f := range patients {
		for _, v := range f.Finalize() {
			buckets[f.Patient()] = append(buckets[f.Patient()], v)
		}
	}

	// Scenario A (P-EX-SUB-A): 2 distinct operators → 0 violations.
	if got := len(buckets["<P-EX-SUB-A>"]); got != 0 {
		t.Errorf("scenario A expected 0 violations, got %d: %+v", got, buckets["<P-EX-SUB-A>"])
	}

	// Scenarios B/C/D: ≥1 missing violation each, attributed via the
	// sub-FSM chain (the "双人核对 sub-FSM" label appears).
	for _, p := range []string{"<P-EX-SUB-B>", "<P-EX-SUB-C>", "<P-EX-SUB-D>"} {
		violations := buckets[p]
		if len(violations) == 0 {
			t.Fatalf("scenario %s expected ≥1 violation, got 0", p)
		}
		hasMissing := false
		hasSubFSMHint := false
		for _, v := range violations {
			if v.Kind == KindMissing {
				hasMissing = true
			}
			chainText := strings.Join(v.AttributionChain, "|")
			if strings.Contains(chainText, "双人核对 sub-FSM") {
				hasSubFSMHint = true
			}
		}
		if !hasMissing {
			t.Errorf("scenario %s missing KindMissing violation in: %+v", p, violations)
		}
		if !hasSubFSMHint {
			t.Errorf("scenario %s expected sub-FSM attribution hint in chain", p)
		}
	}
}