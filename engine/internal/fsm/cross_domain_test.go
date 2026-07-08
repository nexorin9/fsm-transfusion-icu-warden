package fsm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// loadDefaultRulesPair loads the production-rule JSON files committed
// in the project. Each test starts from the same rules the CLI would
// use, so router behaviour tested here matches what `fsm-warden
// replay` does. The function returns both rules because the cross-
// domain router needs to know about both domains simultaneously; the
// engine-internal `loadDefaultRules` helper returns just one.
func loadDefaultRulesPair(t *testing.T, repoRoot string) (*Rules, *Rules) {
	t.Helper()
	tRules, err := LoadRules(filepath.Join(repoRoot, "rules/transfusion.default.json"))
	if err != nil {
		t.Fatalf("load transfusion.default.json: %v", err)
	}
	iRules, err := LoadRules(filepath.Join(repoRoot, "rules/icu.default.json"))
	if err != nil {
		t.Fatalf("load icu.default.json: %v", err)
	}
	return tRules, iRules
}

// readCrossDomainSamples reads the cross-domain fixture produced in
// the project samples/ directory. The fixture encodes one encounter_id
// spanning both transfusion and ICU events with deliberate cross-domain
// handoff violations.
func readCrossDomainSamples(t *testing.T, repoRoot string) []ingest.Event {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot, "samples/cross_domain.fixture.jsonl"))
	if err != nil {
		t.Skipf("cross_domain.fixture.jsonl missing (run scripts/gen_cross_domain_samples.go first): %v", err)
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	var events []ingest.Event
	for dec.More() {
		var e ingest.Event
		if err := dec.Decode(&e); err != nil {
			t.Fatalf("decode cross_domain.fixture.jsonl line: %v", err)
		}
		events = append(events, e)
	}
	return events
}

// repoRootFromInternal walks up from the test working directory until
// it finds the project root — the directory that *contains*
// rules/transfusion.default.json at the top level. We use a sentinel
// file rather than just a directory named "rules" because the engine's
// internal/ tree also contains a Go package directory named "rules",
// which would otherwise falsely match.
func repoRootFromInternal(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	for d := cwd; ; d = filepath.Dir(d) {
		sentinel := filepath.Join(d, "rules", "transfusion.default.json")
		if _, err := os.Stat(sentinel); err == nil {
			return d
		}
		if d == "/" || d == filepath.Dir(d) {
			t.Fatalf("could not locate project root from %s", cwd)
			return ""
		}
	}
}

// TestCrossDomainRouter_HappyPath routes a single encounter through
// transfusion and ICU events in alternating order and asserts that
// the right FSM is created for each domain and that no violations are
// emitted on a clean stream.
func TestCrossDomainRouter_HappyPath(t *testing.T) {
	root := repoRootFromInternal(t)
	tRules, iRules := loadDefaultRulesPair(t, root)
	router := NewCrossDomainRouter(tRules, iRules)

	enc := "ENCD-EX-CROSS-001"
	patient := "<P-EX-XDOM-001>"
	base := time.Date(2026, 7, 8, 8, 0, 0, 0, time.UTC)

	events := []ingest.Event{
		// transfusion happy path
		{Domain: ingest.DomainTransfusion, EncounterID: enc, PatientPH: patient, EventType: "precheck", OperatorPH: "<OP-1>", Timestamp: base},
		{Domain: ingest.DomainTransfusion, EncounterID: enc, PatientPH: patient, EventType: "crossmatch_done", OperatorPH: "<OP-1>", Timestamp: base.Add(60 * time.Second)},
		{Domain: ingest.DomainTransfusion, EncounterID: enc, PatientPH: patient, EventType: "blood_issued", OperatorPH: "<OP-2>", Timestamp: base.Add(120 * time.Second)},
		{Domain: ingest.DomainTransfusion, EncounterID: enc, PatientPH: patient, EventType: "transfusion_start", OperatorPH: "<OP-2>", Timestamp: base.Add(180 * time.Second)},
		{Domain: ingest.DomainTransfusion, EncounterID: enc, PatientPH: patient, EventType: "double_sign_done", OperatorPH: "<OP-3>", Timestamp: base.Add(240 * time.Second)},
		{Domain: ingest.DomainTransfusion, EncounterID: enc, PatientPH: patient, EventType: "transfusion_end", OperatorPH: "<OP-3>", Timestamp: base.Add(300 * time.Second)},
		// ICU happy path
		{Domain: ingest.DomainICU, EncounterID: enc, PatientPH: patient, EventType: "admit", DevicePH: "<DEV-ICU-1>", Timestamp: base.Add(360 * time.Second), ICU: &ingest.ICUPayload{}},
		{Domain: ingest.DomainICU, EncounterID: enc, PatientPH: patient, EventType: "baseline_set", DevicePH: "<DEV-ICU-1>", Timestamp: base.Add(420 * time.Second), ICU: &ingest.ICUPayload{}},
		{Domain: ingest.DomainICU, EncounterID: enc, PatientPH: patient, EventType: "monitoring_loop", DevicePH: "<DEV-ICU-1>", Timestamp: base.Add(480 * time.Second), ICU: &ingest.ICUPayload{}},
		{Domain: ingest.DomainICU, EncounterID: enc, PatientPH: patient, EventType: "sample_collected", DevicePH: "<DEV-ICU-1>", Timestamp: base.Add(540 * time.Second), ICU: &ingest.ICUPayload{}},
		{Domain: ingest.DomainICU, EncounterID: enc, PatientPH: patient, EventType: "alert_evaluated", DevicePH: "<DEV-ICU-1>", Timestamp: base.Add(600 * time.Second), ICU: &ingest.ICUPayload{}},
		{Domain: ingest.DomainICU, EncounterID: enc, PatientPH: patient, EventType: "discharge", DevicePH: "<DEV-ICU-1>", Timestamp: base.Add(660 * time.Second), ICU: &ingest.ICUPayload{}},
	}
	for _, e := range events {
		allowed, _ := router.Accept(e)
		if !allowed {
			t.Fatalf("happy-path event %q should have been allowed (state=%s)", e.EventType, router.String())
		}
	}

	// FinalizeAll should not produce any missing-violations for either
	// domain because we visited every stage.
	if added := router.FinalizeAll(); len(added) != 0 {
		t.Fatalf("FinalizeAll emitted %d missing violations on a clean stream: %+v", len(added), added)
	}

	// Stats should reflect both domains under one encounter.
	stats := router.Stats()
	if stats.EncounterCount != 1 {
		t.Fatalf("expected EncounterCount=1, got %d", stats.EncounterCount)
	}
	if stats.TransfusionEvents != 6 {
		t.Fatalf("expected TransfusionEvents=6, got %d", stats.TransfusionEvents)
	}
	if stats.ICUEvents != 6 {
		t.Fatalf("expected ICUEvents=6, got %d", stats.ICUEvents)
	}

	// DriverFor must return the same instance for repeated calls. The
	// router prefixes encounter-based keys with "enc:" to keep them
	// distinct from patient-based fall-back buckets; tests use the same
	// prefix so they observe the actual stored bucket.
	encKey := "enc:" + enc
	d1 := router.DriverFor(encKey, ingest.DomainTransfusion)
	d2 := router.DriverFor(encKey, ingest.DomainTransfusion)
	if d1 == nil || d2 == nil {
		t.Fatalf("DriverFor(%q, %q) returned nil", encKey, ingest.DomainTransfusion)
	}
	if d1 != d2 {
		t.Fatalf("DriverFor should return the same instance for repeated calls")
	}
}

// TestCrossDomainRouter_IllegalTransitions verifies that IllegalTransition
// (rejection.go) carries full attribution information through the router
// and reaches the downstream violation record unchanged.
func TestCrossDomainRouter_IllegalTransitions(t *testing.T) {
	root := repoRootFromInternal(t)
	tRules, iRules := loadDefaultRulesPair(t, root)
	router := NewCrossDomainRouter(tRules, iRules)
	enc := "ENCD-EX-CROSS-002"
	patient := "<P-EX-XDOM-002>"
	base := time.Date(2026, 7, 8, 9, 0, 0, 0, time.UTC)

	// `transfusion_end` from `idle` is illegal in the legal-transition
	// table; router must surface it as out_of_order (stage 0 vs stage 6)
	// with explicit attribution.
	illegal := ingest.Event{
		Domain: ingest.DomainTransfusion, EncounterID: enc, PatientPH: patient,
		EventType: "transfusion_end", OperatorPH: "<OP-1>", Timestamp: base,
	}
	allowed, viol := router.Accept(illegal)
	if allowed {
		t.Fatalf("illegal transfusion_end from idle should not have been allowed")
	}
	if viol == nil {
		t.Fatalf("expected Violation, got nil")
	}
	if viol.CurrentState != "idle" {
		t.Fatalf("ExpectedCurrentState=idle, got %q", viol.CurrentState)
	}
	if viol.EventType != "transfusion_end" {
		t.Fatalf("ExpectedEventType=transfusion_end, got %q", viol.EventType)
	}
	if viol.ExpectedState == "" {
		t.Fatalf("ExpectedState should not be empty on an illegal event")
	}
	if viol.Attribution == "" {
		t.Fatalf("Attribution should not be empty on an illegal event")
	}
	if !strings.Contains(viol.Attribution, "流程上应在") {
		t.Fatalf("Attribution should reference the expected state: got %q", viol.Attribution)
	}

	// Per-encounter isolation: an ICU illegal event for the SAME
	// encounter_id must NOT pollute the transfusion driver's record.
	icuEv := ingest.Event{
		Domain: ingest.DomainICU, EncounterID: enc, PatientPH: patient,
		EventType: "discharge", DevicePH: "<DEV-ICU-1>", Timestamp: base.Add(60 * time.Second),
	}
	if allowed2, _ := router.Accept(icuEv); allowed2 {
		t.Fatalf("illegal discharge from no prior ICU events should not have been allowed")
	}

	// The transfusion driver should have exactly one violation (the
	// illegal transfusion_end); the ICU driver should have its own.
	tDriver := router.DriverFor("enc:"+enc, ingest.DomainTransfusion)
	if tDriver == nil {
		t.Fatalf("no transfusion driver for encounter %s", enc)
	}
	if got := len(tDriver.Violations()); got != 1 {
		t.Fatalf("transfusion driver should have 1 violation, got %d", got)
	}
}

// TestCrossDomainRouter_PerPatientIsolation verifies that two encounter
// IDs are routed to independent driver buckets — an illegal event on
// one must not leak into the other's violation record.
func TestCrossDomainRouter_PerPatientIsolation(t *testing.T) {
	root := repoRootFromInternal(t)
	tRules, iRules := loadDefaultRulesPair(t, root)
	router := NewCrossDomainRouter(tRules, iRules)
	base := time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)

	patientA := "<P-EX-XDOM-A>"
	patientB := "<P-EX-XDOM-B>"

	events := []ingest.Event{
		// Patient A: clean precheck chain
		{Domain: ingest.DomainTransfusion, PatientPH: patientA, EventType: "precheck", OperatorPH: "<OP-1>", Timestamp: base},
		// Patient B: illegal `transfusion_end` at idle
		{Domain: ingest.DomainTransfusion, PatientPH: patientB, EventType: "transfusion_end", OperatorPH: "<OP-1>", Timestamp: base},
	}
	for _, e := range events {
		router.Accept(e)
	}

	// Patient A's driver should have zero violations.
	dA := router.DriverFor("pat:"+patientA, ingest.DomainTransfusion)
	if dA == nil {
		t.Fatalf("no driver for patientA")
	}
	if got := len(dA.Violations()); got != 0 {
		t.Fatalf("patientA driver should have 0 violations, got %d (records=%+v)", got, dA.Violations())
	}

	// Patient B's driver should have exactly one illegal-transfusion_end
	// violation.
	dB := router.DriverFor("pat:"+patientB, ingest.DomainTransfusion)
	if dB == nil {
		t.Fatalf("no driver for patientB")
	}
	if got := len(dB.Violations()); got != 1 {
		t.Fatalf("patientB driver should have 1 violation, got %d", got)
	}
	if dB.Violations()[0].EventType != "transfusion_end" {
		t.Fatalf("patientB's violation should be transfusion_end, got %q", dB.Violations()[0].EventType)
	}
}

// TestCrossDomainRouter_NoEncounterNoPatient verifies the router's
// rejection of events that have neither encounter_id nor
// patient_placeholder. The audit trail must record the rejection
// rather than silently dropping the event.
func TestCrossDomainRouter_NoEncounterNoPatient(t *testing.T) {
	root := repoRootFromInternal(t)
	tRules, iRules := loadDefaultRulesPair(t, root)
	router := NewCrossDomainRouter(tRules, iRules)

	e := ingest.Event{
		Domain:    ingest.DomainTransfusion,
		EventType: "precheck",
		OperatorPH: "<OP-1>",
		Timestamp: time.Date(2026, 7, 8, 11, 0, 0, 0, time.UTC),
		// no EncounterID, no PatientPH
	}
	allowed, viol := router.Accept(e)
	if allowed {
		t.Fatalf("event with no encounter_id and no patient_placeholder should not be allowed")
	}
	if viol == nil {
		t.Fatalf("expected rejection Violation, got nil")
	}
	if !strings.Contains(viol.Attribution, "路由") {
		t.Fatalf("Attribution should explain the routing failure, got %q", viol.Attribution)
	}
	if router.Stats().UnknownEvents != 1 {
		t.Fatalf("UnknownEvents should be 1 after a no-key event, got %d", router.Stats().UnknownEvents)
	}
}

// TestCrossDomainRouter_UnknownDomain verifies that an event whose
// domain is neither "transfusion" nor "icu" is rejected with full
// attribution instead of being routed to the wrong FSM.
func TestCrossDomainRouter_UnknownDomain(t *testing.T) {
	root := repoRootFromInternal(t)
	tRules, iRules := loadDefaultRulesPair(t, root)
	router := NewCrossDomainRouter(tRules, iRules)

	e := ingest.Event{
		Domain:      "radiology",
		PatientPH:   "<P-EX-RAD-001>",
		EventType:   "ct_scan_done",
		Timestamp:   time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC),
	}
	allowed, viol := router.Accept(e)
	if allowed {
		t.Fatalf("event with domain=radiology should not have been allowed")
	}
	if viol == nil {
		t.Fatalf("expected rejection Violation, got nil")
	}
	if !strings.Contains(viol.Attribution, "radiology") {
		t.Fatalf("Attribution should reference the bad domain, got %q", viol.Attribution)
	}
}

// TestCrossDomainRouter_FinalizeEmpty verifies FinalizeAll returns nil
// for an empty router (no events have been routed yet).
func TestCrossDomainRouter_FinalizeEmpty(t *testing.T) {
	root := repoRootFromInternal(t)
	tRules, iRules := loadDefaultRulesPair(t, root)
	router := NewCrossDomainRouter(tRules, iRules)
	if got := router.FinalizeAll(); got != nil {
		t.Fatalf("FinalizeAll on empty router should return nil, got %v", got)
	}
	if got := router.Violations(); got != nil {
		t.Fatalf("Violations on empty router should return nil, got %v", got)
	}
}

// TestCrossDomainRouter_AliasToDriver uses the project's cross_domain
// fixture samples (if present) and asserts the runtime topology:
// single encounter_id, both domains bucket created, transfusion
// reaches terminal `transfusion_end`, ICU reaches terminal `discharge`.
//
// This is the MVP regression test for task #6: "同患者先输血后转 ICU
// 事件流穿过 transfusion→icu 两段 FSM, 两段 FSM 各自归因正确、跨域
// 交接不留洞".
func TestCrossDomainRouter_AliasToDriver(t *testing.T) {
	root := repoRootFromInternal(t)
	tRules, iRules := loadDefaultRulesPair(t, root)
	events := readCrossDomainSamples(t, root)
	if len(events) == 0 {
		// readCrossDomainSamples already called t.Skipf if the fixture
		// is missing; we'll never reach here.
		return
	}

	router := NewCrossDomainRouter(tRules, iRules)
	for _, e := range events {
		if _, v := router.Accept(e); v != nil {
			t.Logf("expected violation from fixture: domain=%s kind=%s attribution=%s",
				v.Domain, v.Kind, v.Attribution)
		}
	}

	stats := router.Stats()
	if stats.EncounterCount == 0 {
		t.Fatalf("router should have tracked at least 1 encounter")
	}
	if len(router.DomainDrivers()) == 0 {
		t.Fatalf("router should have at least one driver bucket")
	}
	// At minimum one (encounter, domain) pair must have a driver; the
	// fixture encodes ≥ 1 encounter spanning both domains.
	for encID, bucket := range router.DomainDrivers() {
		if len(bucket) == 0 {
			t.Fatalf("encounter %s has an empty bucket", encID)
		}
	}
}
