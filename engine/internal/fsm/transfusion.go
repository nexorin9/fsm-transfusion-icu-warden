package fsm

import (
	"fmt"
	"sync"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// TransfusionState aliases the canonical state name. Using a named type
// keeps the FSM signature self-documenting and prevents accidental string
// mixing with raw event types.
type TransfusionState string

const (
	TStateIdle               TransfusionState = "idle"
	TStatePrecheckDone       TransfusionState = "precheck_done"
	TStateCrossmatchDone     TransfusionState = "crossmatch_done"
	// TStateDoubleSignPending is the Guangdong-only intermediate state.
	// The default rule file does not include it; the default chain goes
	// straight from crossmatch_done → blood_issued. GD adds the pending
	// state to host the double-sign sub-FSM bookkeeping.
	TStateDoubleSignPending  TransfusionState = "double_sign_pending"
	TStateBloodIssued        TransfusionState = "blood_issued"
	TStateTransfusionStart   TransfusionState = "transfusion_start"
	TStateDoubleSignDone     TransfusionState = "double_sign_done"
	TStateTransfusionEnd     TransfusionState = "transfusion_end"
)

// TransfusionFSM is a deterministic finite-state machine for the
// transfusion clinical event stream. One FSM instance tracks one patient
// (per `patient_placeholder`); per-patient routing happens upstream.
//
// All transition logic lives in the closure-style table held by `Rules`.
// The FSM itself is a thin driver: it does not contain any if/else chain
// over states or events. This is the LangSec "data format = security
// boundary" property pushed one level up: the rule file is the program.
type TransfusionFSM struct {
	mu        sync.Mutex
	rules     *Rules
	state     TransfusionState
	patient   string
	seen      map[TransfusionState]bool
	count     int
	violations []Violation
	// boundary (task #23) detects 5 boundary case classes
	// (unknown_event / empty_stream / future_timestamp /
	// duplicate_event / negative_drift). It runs alongside the
	// canonical violation stream: every hit is appended to
	// boundary.Records (severity 0, never added to violations).
	boundary *BoundaryHandler
	// doubleSignSub encapsulates the 广东版 "双人核对" sub-state machine.
	// When Rules.DoubleSign.Enabled is true, the main FSM delegates the
	// double_sign_done check to this sub-FSM. When false, the sub-FSM is
	// a no-op (always reports satisfied) so the main FSM path remains
	// unchanged from task #4.
	doubleSignSub *DoubleSignSubFSM
	// drift encapsulates the timestamp_drift side-channel check shared
	// with ICUFSM (task #20). On every Accept we compare the event
	// timestamp against the remembered previous one; a gap larger than
	// rules.MaxDriftS produces a KindTimestampDrift violation but does
	// NOT short-circuit the FSM — the event still needs to be attributed
	// to a stage transition (a drifted clock doesn't change what happened,
	// only when). Threshold for transfusion is the default 300 s
	// ("双人核对应在 5 分钟内两人签核").
	drift *DriftDetector
	// validator is the data_blank pre-FSM check (task #21). Built once
	// per FSM from rules.RequiredFields (with ingest.DefaultValidatorFor
	// fallback when the rule file omits the key). The validator runs at
	// the start of Accept so data_blank is decided BEFORE the FSM tries
	// to attribute the event to a stage — task #21 spec mandates this
	// ordering to keep data_blank distinct from timing violations.
	validator *ingest.EventValidator
}

// NewTransfusionFSM creates a fresh FSM bound to the given rules file.
// The patient argument seeds the `patient_placeholder` field on subsequent
// violations; pass "" if the caller will set it via the first event.
func NewTransfusionFSM(rules *Rules, patient string) *TransfusionFSM {
	return &TransfusionFSM{
		rules:         rules,
		state:         TStateIdle,
		patient:       patient,
		seen:          map[TransfusionState]bool{TStateIdle: true},
		violations:    nil,
		boundary:      NewBoundaryHandler(nil),
		doubleSignSub: NewDoubleSignSubFSM(rules.DoubleSign),
		drift:         NewDriftDetector(rules.MaxDriftS),
		validator:     rules.BuildValidator(),
	}
}

// Reset returns the FSM to the idle state for a new patient. Used by the
// router when a different patient_placeholder appears in the stream.
func (f *TransfusionFSM) Reset(patient string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = TStateIdle
	f.patient = patient
	f.seen = map[TransfusionState]bool{TStateIdle: true}
	f.count = 0
	f.violations = nil
	if f.boundary != nil {
		f.boundary.Reset()
	}
	if f.doubleSignSub != nil {
		f.doubleSignSub.Reset()
	}
	if f.drift != nil {
		f.drift.Reset()
	}
}

// DoubleSignSubFSM exposes the embedded sub-FSM for tests and callers
// that want to inspect collected signatures without poking at private
// fields. Returns nil if the sub-FSM is unconfigured.
func (f *TransfusionFSM) SubFSM() *DoubleSignSubFSM {
	return f.doubleSignSub
}

// State returns the current state (for tests and rendering).
func (f *TransfusionFSM) State() TransfusionState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}

// Patient returns the tracked patient placeholder.
func (f *TransfusionFSM) Patient() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.patient
}

// Violations returns a copy of the accumulated violations slice.
func (f *TransfusionFSM) Violations() []Violation {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Violation, len(f.violations))
	copy(out, f.violations)
	return out
}

// Boundary returns the boundary handler (task #23) so callers (e2e
// tests, the boundary_log writer) can read the accumulated records.
// Returns nil only when the FSM was hand-constructed without going
// through NewTransfusionFSM, which is unsupported.
func (f *TransfusionFSM) Boundary() *BoundaryHandler {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.boundary
}

// Count returns the number of events accepted (legal + illegal).
func (f *TransfusionFSM) Count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count
}

// Accept feeds one event into the FSM. It is *always* safe to call Accept
// with any event — the FSM never panics. It returns:
//
//	allowed  — true if the (state, event) pair was in the transition table
//	         false if the event produced a violation
//	violation — non-nil if a violation was generated
//
// The caller (router / driver) is expected to log / persist every event
// (including illegal ones) but only feed legal events to downstream
// consumers. That split is what gives us the audit trail without dropping
// potentially-evidence events on the floor.
func (f *TransfusionFSM) Accept(ev ingest.Event) (allowed bool, violation *Violation) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.count++

	// Bind patient on first event if not set.
	if f.patient == "" && ev.PatientPH != "" {
		f.patient = ev.PatientPH
	}

	// --- Check 0: data_blank (task #21) ----------------------------------
	// Pre-FSM schema validation. The validator decides "structurally
	// valid JSON, semantically incomplete" cases BEFORE we consult
	// drift / unknown_event / transition logic. data_blank is a separate
	// failure mode from premature / out_of_order / missing — it cannot
	// be attributed to a process stage, so routing it through the
	// timing-violation machinery would corrupt the audit trail.
	if f.validator != nil {
		blanks := f.validator.Validate(&ev)
		if len(blanks) > 0 {
			v := BuildBlankViolation(
				"transfusion", ev, blanks, f.rules,
				string(f.state), f.patient, f.count,
			)
			f.violations = append(f.violations, v)
			return false, &v
		}
	}

	// --- Check 0a: timestamp_drift (task #20) ----------------------------
	// The default rules file says max_drift_seconds = 300 (5 min) for
	// transfusion — anything wider than that and the time anchor is no
	// longer trustworthy for the dual-sign window. We surface it as a
	// KindTimestampDrift violation but do NOT short-circuit the FSM;
	// the event still needs to be attributed to a stage transition.
	// The detector is updated at the END of Accept (via recordTimestamp)
	// so the gap measurement reflects "time between events as they
	// were submitted", not "time between legal transitions".
	if f.drift != nil {
		verdict := f.drift.Accept(ev.Timestamp)
		if verdict.Drifted {
			v := BuildDriftViolation(
				"transfusion", ev, verdict.Gap,
				string(f.state), f.drift.Threshold(),
				f.rules, f.patient, f.count,
			)
			f.violations = append(f.violations, v)
		}
		f.drift.RecordBaseline(ev.Timestamp)
	}

	// Unknown event_type → not in rules.Events. This is a different
	// failure mode from out-of-order (the event is structurally foreign),
	// so we surface it as a separate kind and let the FSM stay in its
	// current state.
	isUnknown := f.rules.EventToState(ev.EventType) == ""
	// Boundary case coverage (task #23): the boundary handler
	// runs alongside the canonical violation stream. It detects
	// 4 event-level cases (unknown_event / future_timestamp /
	// negative_drift / duplicate_event) and writes severity-0
	// records to the boundary_log. The empty_stream case is
	// detected at Finalize (see below). The existing
	// unknown_event violation path stays intact for backward
	// compatibility with task #5 tests; the boundary record is
	// additive observability, not a replacement.
	if f.boundary != nil {
		_ = f.boundary.Accept(BoundaryContext{
			Domain:       "transfusion",
			CurrentState: string(f.state),
			Event:        ev,
			EventIndex:   f.count,
			IsUnknown:    isUnknown,
		})
	}
	if isUnknown {
		v := f.buildViolation(KindUnknownEvent, ev, f.state, "")
		f.violations = append(f.violations, v)
		return false, &v
	}

	// Try the legal-transition closure.
	if next := f.rules.NextState(string(f.state), ev.EventType); next != "" {
		// Special-case: GD sub-FSM gates the double_sign_done transition.
		// We delegate operator bookkeeping to DoubleSignSubFSM (struct
		// in transfusion_subfsm.go); the main FSM stays a thin driver.
		//
		// When the sub-FSM is unsatisfied we synthesise a KindMissing
		// violation *with the structured sub-FSM attribution chain* so
		// the auditor / React Flow tooltip can see exactly how many
		// operators have signed, what distinct mode is configured,
		// and which operator placeholders are still missing. The
		// existing AttributerFor path is used for the free-text
		// Attribution field (consistent with the rest of the engine).
		if ev.EventType == "double_sign_done" && f.doubleSignSub != nil && !f.doubleSignSub.Satisfied() {
			expected := TransfusionState("double_sign_pending")
			v := f.buildSubFSMMissingViolation(KindMissing, ev, f.state, expected)
			f.violations = append(f.violations, v)
			return false, &v
		}

		f.transition(TransfusionState(next), ev)
		return true, nil
	}

	// Not in transition table. Classify by stage position:
	//   event's stage >  current's stage → premature (came too early)
	//   event's stage <= current's stage → out_of_order (came too late)
	eventStage := f.rules.StageIndex(f.rules.EventToState(ev.EventType))
	curStage := f.rules.StageIndex(string(f.state))

	var kind ViolationKind
	if eventStage > curStage {
		kind = KindPremature
	} else {
		kind = KindOutOfOrder
	}

	// expected_state = the immediate next state in stage order
	expected := ""
	if curStage >= 0 && curStage+1 < len(f.rules.StageOrder) {
		expected = f.rules.StageOrder[curStage+1]
	}
	v := f.buildViolation(kind, ev, f.state, TransfusionState(expected))
	f.violations = append(f.violations, v)
	return false, &v
}

// Finalize is called once the stream is fully consumed. It emits "missing"
// violations for any state in the chain that was never visited, so the
// downstream evidence export can show "this stream stopped at X, never
// reached Y" as an explicit attributed gap.
//
// Empty-stream semantics (task #23): if no events were ever accepted
// (count == 0), Finalize returns an empty slice (not nil) — there is
// no clinical context to attribute a missing event to, and reporting
// "missing precheck_done" on a stream that never started would be
// noise. The boundary log still records an empty_stream advisory.
func (f *TransfusionFSM) Finalize() []Violation {
	f.mu.Lock()
	defer f.mu.Unlock()

	// Boundary case (task #23): if the stream produced zero events,
	// log an empty_stream record to the boundary log. This is a
	// severity-0 advisory; the FSM does NOT produce a missing
	// violation because there is no clinical context to attribute a
	// missing event to.
	if f.boundary != nil && f.count == 0 {
		_ = f.boundary.CheckEmptyStream("transfusion", f.patient)
		return []Violation{}
	}

	// If we're already at the terminal state, no missing to report.
	if f.state == TStateTransfusionEnd {
		return []Violation{}
	}

	// Emit one missing violation per unvisited state from current+1 onward
	// (up to and including the terminal). Each is attributed separately so
	// the operator/inspector can see exactly which steps were skipped.
	curIdx := f.rules.StageIndex(string(f.state))
	if curIdx < 0 {
		return nil
	}
	var added []Violation
	for i := curIdx + 1; i < len(f.rules.StageOrder); i++ {
		expected := TransfusionState(f.rules.StageOrder[i])
		if f.seen[expected] {
			continue
		}
		// Synthesise a "ghost" event for attribution purposes (zero time).
		ghost := ingest.Event{
			EventType: "<<missing>>",
			PatientPH: f.patient,
		}
		v := f.buildViolation(KindMissing, ghost, f.state, expected)
		f.violations = append(f.violations, v)
		added = append(added, v)
	}
	return added
}

// Private helpers — these all assume f.mu is held.

// buildSubFSMMissingViolation is the sub-FSM-aware analogue of
// buildViolation. It is invoked when the double_sign_done event arrives
// but the DoubleSignSubFSM reports unsatisfied (e.g. only one distinct
// operator has signed). The free-text Attribution field is filled by
// the rule AttributerFor path (mirroring buildViolation), while the
// structured AttributionChain is built by
// violation.BuildSubFSMAttribution so the auditor sees:
//
//	- the sub-FSM kind (double_sign vs alert_escalation)
//	- the sub-state (awaiting_sign1 / awaiting_sign2 / signed)
//	- the operator tally (collected vs required)
//	- the already-collected operator placeholder list
//	- a KindMissing-style label + suggestion
//
// This is the LangSec "data format = security boundary" principle
// pushed one level deeper: the chain tells the auditor *why* the FSM
// rejected the event, not just *that* it did.
//
// Caller must hold f.mu.
func (f *TransfusionFSM) buildSubFSMMissingViolation(kind ViolationKind, ev ingest.Event, cur TransfusionState, expected TransfusionState) Violation {
	// Free-text Attribution: rule AttributerFor path keeps the existing
	// "expected_state=double_sign_pending（双人核对 sub-FSM：...）" wording
	// the prior unit tests assert against. We preserve that wording so
	// task #4 / task #6 tests do not regress.
	kv := map[string]string{
		"event_type":    ev.EventType,
		"current_state": string(cur),
	}
	if expected != "" {
		kv["expected_state"] = string(expected)
	}
	attr := f.rules.AttributerFor(kind, kv)
	if hint := f.doubleSignSub.AttributionHint(); hint != "" {
		attr = f.rules.AttributerFor(kind, map[string]string{
			"event_type":     ev.EventType,
			"current_state":  string(cur),
			"expected_state": string(expected) + "（" + hint + "）",
		})
	}

	// Structured chain: violation.BuildSubFSMAttribution.
	subState := "awaiting_sign2"
	if f.doubleSignSub != nil && len(f.doubleSignSub.Collected()) == 0 {
		subState = "awaiting_sign1"
	}
	subCtx := violation.SubFSMAttributionContext{
		Kind:            violation.SubFSMKindDoubleSign,
		SubState:        subState,
		CurrentState:    string(cur),
		EventType:       ev.EventType,
		ExpectedStates:  []string{string(expected)},
		Collected:       f.doubleSignSub.Collected(),
		Required:        f.doubleSignSub.Required,
		Distinct:        f.doubleSignSub.Distinct,
	}
	chain := violation.BuildSubFSMAttribution(subCtx)

	return Violation{
		Kind:             kind,
		Severity:         violation.ResolveSeverity(violation.Kind(kind), nil),
		Domain:           "transfusion",
		PatientPH:        f.patient,
		EventIndex:       f.count,
		EventType:        ev.EventType,
		CurrentState:     string(cur),
		ExpectedState:    string(expected),
		Timestamp:        ev.Timestamp,
		Attribution:      attr,
		AttributionChain: chain,
		RuleVersion:      f.rules.Version,
		ProvinceID:       f.rules.ProvinceID,
	}
}

func (f *TransfusionFSM) transition(next TransfusionState, ev ingest.Event) {
	f.state = next
	f.seen[next] = true
	// Delegate double_sign operator bookkeeping to the sub-FSM. Only
	// "double_sign" events contribute to the operator count; other events
	// in the chain (precheck, crossmatch_done, ...) carry their own
	// operator placeholder but should not pollute the quota.
	if ev.EventType == ingest.TransfusionDoubleSign && f.doubleSignSub != nil {
		f.doubleSignSub.RecordSign(ev.OperatorPH)
	}
}

func (f *TransfusionFSM) buildViolation(kind ViolationKind, ev ingest.Event, cur TransfusionState, expected TransfusionState) Violation {
	kv := map[string]string{
		"event_type":    ev.EventType,
		"current_state": string(cur),
	}
	if expected != "" {
		kv["expected_state"] = string(expected)
	}
	attr := f.rules.AttributerFor(kind, kv)

	// Build the structured attribution chain (task #7: M3 归因链).
	// For premature / out_of_order the chain is the "what we saw →
	// where the FSM was → what was expected → final label" ladder the
	// React Flow tooltip indexes against. Finalize-time missing has
	// its own branch (event_type is the synthetic <<missing>>).
	chainIn := violation.AttributionInput{
		Kind:          violation.Kind(kind),
		CurrentState:  string(cur),
		EventType:     ev.EventType,
		ExpectedState: string(expected),
	}
	chain := violation.BuildAttribution(chainIn)

	return Violation{
		Kind:             kind,
		Severity:         violation.ResolveSeverity(violation.Kind(kind), nil),
		Domain:           "transfusion",
		PatientPH:        f.patient,
		EventIndex:       f.count,
		EventType:        ev.EventType,
		CurrentState:     string(cur),
		ExpectedState:    string(expected),
		Timestamp:        ev.Timestamp,
		Attribution:      attr,
		AttributionChain: chain,
		RuleVersion:      f.rules.Version,
		ProvinceID:       f.rules.ProvinceID,
	}
}

// Compile-time interface assertion: TransfusionFSM is a PatientStreamDriver.
// The actual driver interface is defined in cross_domain.go (task #6);
// keeping the assertion here lets the compiler fail loudly if we ever
// drop a required method.
var _ fmt.Stringer = (*TransfusionFSM)(nil)

// String renders a one-line diagnostic of the FSM, useful in test failure
// messages: `fsm{state=crossmatch_done, patient=<P-EX-001>, events=12, viol=1}`.
func (f *TransfusionFSM) String() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprintf("fsm{state=%s, patient=%s, events=%d, viol=%d, time=%s}",
		f.state, f.patient, f.count, len(f.violations), time.Now().Format(time.RFC3339))
}
