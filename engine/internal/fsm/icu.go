package fsm

import (
	"fmt"
	"sync"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// ICUState aliases the canonical ICU state name. Same naming rationale as
// TransfusionState: keeps the FSM signature self-documenting.
type ICUState string

const (
	IStateAdmit           ICUState = "admit"
	IStateBaselineSet     ICUState = "baseline_set"
	IStateMonitoringLoop  ICUState = "monitoring_loop"
	IStateSampleCollected ICUState = "sample_collected"
	IStateAlertEvaluated  ICUState = "alert_evaluated"
	IStateDischarge       ICUState = "discharge"
)

// ICUFSM is the deterministic finite-state machine for the ICU monitoring
// event stream. One instance tracks one patient. Per-patient routing is
// handled by the cross-domain router (task #6).
//
// On top of the three transition-shape violations (premature / out_of_order
// / missing) shared with TransfusionFSM, the ICU FSM adds two stream-shape
// checks that are clinically important for ICU:
//
//   - data_blank        — a required field (per ingest.Validate) is empty.
//                         This is the "关键字段缺失" failure mode: the event
//                         cannot even be attributed to a stage because we
//                         don't know who/when it happened.
//   - timestamp_drift   — the gap between two adjacent events for the same
//                         patient exceeds MaxDriftS. This catches the
//                         "监护仪时钟漂移 / 时间锚不可信" case which would
//                         otherwise let the FSM rubber-stamp an event
//                         sequence that happened in a different order than
//                         the wall clock claims.
//
// Both checks live here (not in the parser) because they need the FSM's
// per-patient context — last timestamp, current state — to be meaningful.
//
// Threshold default: 30 s (rules/icu.default.json; tightened from the
// original 300 s in task #20 to match real ICU monitor sampling cadence).
type ICUFSM struct {
	mu          sync.Mutex
	rules       *Rules
	state       ICUState
	patient     string
	seen        map[ICUState]bool
	count       int
	violations  []Violation
	// boundary (task #23) detects 5 boundary case classes
	// (unknown_event / empty_stream / future_timestamp /
	// duplicate_event / negative_drift). It runs alongside the
	// canonical violation stream: every hit is appended to
	// boundary.Records (severity 0, never added to violations).
	boundary *BoundaryHandler
	// drift encapsulates the timestamp_drift side-channel check shared
	// with TransfusionFSM (task #20). The detector remembers the last
	// accepted timestamp; on each Accept it compares the incoming
	// timestamp and produces a DriftVerdict the FSM consults before
	// any other classification.
	drift *DriftDetector
	// alertSub encapsulates the optional "alert → ack → escalate →
	// resolve" sub-state machine (task #6 scaffold; task #19 expands).
	// When Rules.AlertEscalation.Enabled is true, ICUFSM.Accept activates
	// the sub-FSM on AlertFlag=true events.
	alertSub *AlertEscalationSubFSM
	// validator is the data_blank pre-FSM check (task #21). Built once
	// per FSM from rules.RequiredFields. When the rule file omits the
	// key, ingest.DefaultValidatorFor("icu") provides the canonical
	// 4-field list (patient_placeholder / event_type / timestamp /
	// device_id_placeholder). This makes the ICU validator consistent
	// with the transfusion validator — both consult the same rule-file
	// contract and fall back to the schema defaults.
	validator *ingest.EventValidator
}

// NewICUFSM creates a fresh ICU FSM bound to the given rules file.
func NewICUFSM(rules *Rules, patient string) *ICUFSM {
	return &ICUFSM{
		rules:      rules,
		state:      IStateAdmit,
		patient:    patient,
		seen:       map[ICUState]bool{IStateAdmit: true},
		violations: nil,
		boundary:   NewBoundaryHandler(nil),
		drift:      NewDriftDetector(rules.MaxDriftS),
		alertSub:   NewAlertEscalationSubFSM(rules.AlertEscalation),
		validator:  rules.BuildValidator(),
	}
}

// Reset returns the FSM to admit for a new patient.
func (f *ICUFSM) Reset(patient string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = IStateAdmit
	f.patient = patient
	f.seen = map[ICUState]bool{IStateAdmit: true}
	f.count = 0
	f.violations = nil
	if f.boundary != nil {
		f.boundary.Reset()
	}
	if f.drift != nil {
		f.drift.Reset()
	}
	if f.alertSub != nil {
		f.alertSub.Reset()
	}
}

// AlertSubFSM exposes the embedded sub-FSM for tests and callers that
// want to inspect alert progression without poking at private fields.
// Returns nil when the sub-FSM is unconfigured (AlertEscalation
// disabled or rules block absent).
func (f *ICUFSM) SubAlertFSM() *AlertEscalationSubFSM {
	return f.alertSub
}

// State returns the current state.
func (f *ICUFSM) State() ICUState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}

// Patient returns the tracked patient placeholder.
func (f *ICUFSM) Patient() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.patient
}

// Violations returns a copy of the accumulated violations slice.
func (f *ICUFSM) Violations() []Violation {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Violation, len(f.violations))
	copy(out, f.violations)
	return out
}

// Boundary returns the boundary handler (task #23) so callers (e2e
// tests, the boundary_log writer) can read the accumulated records.
func (f *ICUFSM) Boundary() *BoundaryHandler {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.boundary
}

// Count returns the number of events accepted (legal + illegal).
func (f *ICUFSM) Count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count
}

// Accept feeds one event into the ICU FSM. Order of checks:
//
//  1. data_blank — if any required field is empty, emit a data_blank
//     violation. The FSM stays in its current state (we cannot attribute
//     the event to any stage without a known event_type).
//  2. timestamp_drift — if the gap from the last accepted event for this
//     patient exceeds MaxDriftS, emit a timestamp_drift violation. The FSM
//     still advances if the event was structurally legal — a drifted clock
//     doesn't change *what* happened, only *when*.
//  3. unknown_event — event_type not in rules.Events.
//  4. legal transition — advance state.
//  5. illegal transition — classify as premature / out_of_order by stage
//     index, same logic as TransfusionFSM.
func (f *ICUFSM) Accept(ev ingest.Event) (allowed bool, violation *Violation) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.count++

	// Always advance drift baseline at the END of Accept, regardless of
	// legal/illegal/data_blank outcome. This keeps the drift gap measure
	// reflecting "time between events as they arrived", not "time between
	// legal transitions" — the latter would silently under-count drifts
	// on streams with frequent illegal events.
	defer f.recordTimestamp(ev)

	// Bind patient on first event if not set.
	if f.patient == "" && ev.PatientPH != "" {
		f.patient = ev.PatientPH
	}

	// --- Check 0: alert sub-FSM activation / progression -----------------
	// The optional ICU alert sub-FSM (rules.alert_escalation.enabled)
	// gates "alert → ack → escalate → resolve" cycles. We activate it
	// the moment an event with AlertFlag=true arrives, regardless of
	// main-FSM state — the alert is patient-level context, not stage-
	// level context. Subsequent events with the special event_types
	// (alert_ack / alert_escalate / alert_resolve) advance the sub-FSM
	// instead of the main FSM. Task #19 expands the timeout /
	// multi-alert logic on top of this scaffold.
	if f.alertSub != nil && f.alertSub.Enabled {
		// 0a. If this is a sub-FSM cycle event (ack/escalate/resolve),
		// consume it entirely at the sub-FSM level and skip the main
		// FSM's transition logic. The cycle events are *not* part of
		// the main FSM's stage chain (admit → discharge) and routing
		// them through the main transition table would produce
		// spurious out_of_order violations.
		if f.isSubFSMCycleEvent(ev) {
			f.feedAlertSubFSM(ev)
			if to := f.alertSub.CheckTimeout(ev.Timestamp, f.patient); to != nil {
				to.RuleVersion = f.rules.Version
				to.ProvinceID = f.rules.ProvinceID
				f.violations = append(f.violations, *to)
			}
			return true, nil
		}

		// 0b. CheckTimeout first so that a timed-out sub-FSM emits a
		// timeout violation BEFORE the stuck-violation force-resolve
		// wipes the AwaitingAck/Acked state. Order matters: the
		// timeout check inspects the current sub-FSM state, and the
		// stuck check below transitions it to Resolved.
		if to := f.alertSub.CheckTimeout(ev.Timestamp, f.patient); to != nil {
			to.RuleVersion = f.rules.Version
			to.ProvinceID = f.rules.ProvinceID
			f.violations = append(f.violations, *to)
		}

		// 0c. If this is a non-alert event and the sub-FSM is still
		// open, emit a stuck-missing violation and force-resolve. The
		// audit trail should not be left with a dangling alert cycle.
		if !f.isAlertEvent(ev) {
			if stuck := f.alertSub.CheckStuckOnNonAlert(f.patient, string(f.state), ev.EventType); stuck != nil {
				stuck.RuleVersion = f.rules.Version
				stuck.ProvinceID = f.rules.ProvinceID
				f.violations = append(f.violations, *stuck)
			}
		}
		// 0d. Feed the event to the sub-FSM (activate / mark-idle).
		f.feedAlertSubFSM(ev)
	}

	// --- Check 1: data_blank (must run BEFORE anything else) -------------
	// Pre-FSM schema validation (task #21). The rules-aware
	// EventValidator decides "structurally valid JSON, semantically
	// incomplete" cases BEFORE drift / unknown_event / transition
	// logic. We deliberately use the new validator here rather than
	// the legacy ev.Validate() because the validator's BlankViolation
	// carries reason codes (missing / type_mismatch / enum_mismatch)
	// the React Flow tooltip and the JSON-LD evidence pack want.
	//
	// If we waited to check this in the parser, we'd lose the
	// per-patient context (and the audit trail would say "bad line"
	// rather than "事件缺关键字段 patient_placeholder"). Doing it in the
	// FSM turns a parse-time anomaly into a runtime violation that
	// can be reported back to the ward.
	if f.validator != nil {
		blanks := f.validator.Validate(&ev)
		if len(blanks) > 0 {
			v := BuildBlankViolation(
				"icu", ev, blanks, f.rules,
				string(f.state), f.patient, f.count,
			)
			f.violations = append(f.violations, v)
			return false, &v
		}
	}

	// --- Check 2: timestamp_drift (task #20) -----------------------------
	// ICU sampling intervals are tight (default 30 s; rules.max_drift_seconds).
	// A gap larger than that usually means the monitor clock drifted (or a
	// batch was held up); either way the time anchor is no longer
	// trustworthy for this stream, so we surface it as a separate
	// violation kind with default severity 1.
	//
	// We deliberately do NOT short-circuit return here. A drift doesn't
	// change what the event was, only when — the event still needs to be
	// attributed to a stage transition. The gap is fed through the
	// shared DriftDetector so TransfusionFSM and ICUFSM produce
	// byte-identical attribution text across domains.
	if f.drift != nil {
		verdict := f.drift.Accept(ev.Timestamp)
		if verdict.Drifted {
			v := BuildDriftViolation(
				"icu", ev, verdict.Gap,
				string(f.state), f.drift.Threshold(),
				f.rules, f.patient, f.count,
			)
			f.violations = append(f.violations, v)
		}
	}

	// --- Check 3: unknown event_type -------------------------------------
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
			Domain:       "icu",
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

	// --- Check 4: legal transition ----------------------------------------
	if next := f.rules.NextState(string(f.state), ev.EventType); next != "" {
		f.transition(ICUState(next), ev)
		return true, nil
	}

	// --- Check 5: illegal transition --------------------------------------
	// Classify by stage position, same scheme as TransfusionFSM:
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

	expected := ""
	if curStage >= 0 && curStage+1 < len(f.rules.StageOrder) {
		expected = f.rules.StageOrder[curStage+1]
	}
	v := f.buildViolation(kind, ev, f.state, ICUState(expected))
	f.violations = append(f.violations, v)
	return false, &v
}

// Finalize is called once the stream is fully consumed. It emits "missing"
// violations for any state in the chain that was never visited, so the
// downstream evidence export can show "this stream stopped at X, never
// reached Y" as an explicit attributed gap.
//
// Empty-stream semantics: if no events were ever accepted (count == 0),
// Finalize returns an empty slice (not nil) — there is no clinical
// context to attribute a missing event to, and reporting "missing
// baseline_set" on a stream that never started would be noise. The
// boundary log still records an empty_stream advisory.
func (f *ICUFSM) Finalize() []Violation {
	f.mu.Lock()
	defer f.mu.Unlock()

	// Boundary case (task #23): if the stream produced zero events,
	// log an empty_stream record to the boundary log. This is a
	// severity-0 advisory; the FSM does NOT produce a missing
	// violation because there is no clinical context to attribute a
	// missing event to.
	if f.boundary != nil && f.count == 0 {
		_ = f.boundary.CheckEmptyStream("icu", f.patient)
	}

	if f.count == 0 {
		return []Violation{}
	}

	if f.state == IStateDischarge {
		return nil
	}

	// If the alert sub-FSM is still open at Finalize, force-close it
	// with a missing violation so the audit trail is consistent. (Task
	// #19: in-progress alerts that never resolved must not be silently
	// dropped when the stream ends.)
	if f.alertSub != nil && f.alertSub.Enabled {
		// Anchor the timeout check on the last accepted timestamp
		// rather than wall-clock now() — using now() would mean
		// importing time.Now() and a CI clock-skew could mis-fire. The
		// drift detector (task #20) is now the source of truth for
		// "what was the last time we saw this patient".
		now := time.Time{}
		if f.drift != nil && f.drift.HasBaseline() {
			now = f.drift.LastBaseline()
		}
		if stuck := f.alertSub.CheckStuckOnNonAlert(f.patient, string(f.state), "<<finalize>>"); stuck != nil {
			stuck.RuleVersion = f.rules.Version
			stuck.ProvinceID = f.rules.ProvinceID
			f.violations = append(f.violations, *stuck)
		}
		if to := f.alertSub.CheckTimeout(now, f.patient); to != nil {
			to.RuleVersion = f.rules.Version
			to.ProvinceID = f.rules.ProvinceID
			f.violations = append(f.violations, *to)
		}
	}

	curIdx := f.rules.StageIndex(string(f.state))
	if curIdx < 0 {
		return nil
	}
	var added []Violation
	for i := curIdx + 1; i < len(f.rules.StageOrder); i++ {
		expected := ICUState(f.rules.StageOrder[i])
		if f.seen[expected] {
			continue
		}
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

// Event-type constants for the alert sub-FSM ladder. We deliberately
// route these through the sub-FSM rather than the main FSM's transition
// table — they are patient-level cycle events, not stage-level events.
const (
	ICUEventAlertSubAck      = "alert_ack"
	ICUEventAlertSubEscalate = "alert_escalate"
	ICUEventAlertSubResolve  = "alert_resolve"
)

// Private helpers — these all assume f.mu is held.

func (f *ICUFSM) transition(next ICUState, ev ingest.Event) {
	f.state = next
	f.seen[next] = true
	// lastEventTs is updated by the deferred recordTimestamp(ev) in Accept
	// for both legal and illegal events — see Accept for the rationale.
}

// feedAlertSubFSM is invoked from Accept on every event when the alert
// sub-FSM is enabled. It activates the sub-FSM on AlertFlag=true events
// and advances it on alert_ack / alert_escalate / alert_resolve events.
// A non-alert event arriving while the sub-FSM is in Resolved returns
// it to None so the next alert can open a fresh cycle.
func (f *ICUFSM) feedAlertSubFSM(ev ingest.Event) {
	if f.alertSub == nil {
		return
	}

	// 1. New alert on AlertFlag=true payload.
	if ev.ICU != nil && ev.ICU.AlertFlag {
		f.alertSub.Activate(ev.OperatorPH, ev.Timestamp)
		return
	}

	// 2. Sub-FSM cycle events.
	switch ev.EventType {
	case ICUEventAlertSubAck:
		f.alertSub.RecordAck(ev.OperatorPH, ev.Timestamp)
		return
	case ICUEventAlertSubEscalate:
		f.alertSub.RecordEscalate(ev.OperatorPH, ev.Timestamp)
		return
	case ICUEventAlertSubResolve:
		f.alertSub.RecordResolve(ev.OperatorPH, ev.Timestamp)
		return
	}

	// 3. Any other event — clear Resolved so the next alert starts fresh.
	f.alertSub.MarkIdle()
}

// isAlertEvent reports whether the given event should be considered
// "alert-class" for the purposes of the sub-FSM. A true return means
// the event is either an AlertFlag=true payload (i.e. a new alert) or
// a sub-FSM cycle event (ack / escalate / resolve). All other events
// (regular monitoring_loop, sample_collected, etc.) are non-alert.
func (f *ICUFSM) isAlertEvent(ev ingest.Event) bool {
	if ev.ICU != nil && ev.ICU.AlertFlag {
		return true
	}
	switch ev.EventType {
	case ICUEventAlertSubAck, ICUEventAlertSubEscalate, ICUEventAlertSubResolve:
		return true
	}
	return false
}

// isSubFSMCycleEvent reports whether the given event is a sub-FSM
// "cycle event" — i.e. one of alert_ack / alert_escalate / alert_resolve.
// These events are routed entirely at the sub-FSM level and must NOT pass
// through the main FSM's transition table, otherwise we'd emit spurious
// out_of_order violations for events that are not part of the
// admit → baseline_set → ... → discharge spine.
func (f *ICUFSM) isSubFSMCycleEvent(ev ingest.Event) bool {
	switch ev.EventType {
	case ICUEventAlertSubAck, ICUEventAlertSubEscalate, ICUEventAlertSubResolve:
		return true
	}
	return false
}

// recordTimestamp is invoked via defer in Accept, so it fires on every
// accepted event (legal or illegal). This keeps the drift gap measure
// reflecting "time between events as they were submitted", not "time
// between legal transitions" — the latter would silently under-count
// drifts on streams with frequent illegal events. Task #20: delegates
// to DriftDetector.RecordBaseline so the per-FSM struct no longer
// owns the lastEventTs/hasLastTs fields.
func (f *ICUFSM) recordTimestamp(ev ingest.Event) {
	if f.drift != nil {
		f.drift.RecordBaseline(ev.Timestamp)
	}
}

func (f *ICUFSM) buildViolation(kind ViolationKind, ev ingest.Event, cur ICUState, expected ICUState) Violation {
	kv := map[string]string{
		"event_type":    ev.EventType,
		"current_state": string(cur),
	}
	if expected != "" {
		kv["expected_state"] = string(expected)
	}
	attr := f.rules.AttributerFor(kind, kv)

	// Structured attribution chain (task #7). The chain is the same
	// shape transfusion.go builds; both build paths now go through
	// violation.BuildAttribution so the React Flow tooltip and the
	// JSON-LD provenance metadata see identical elements.
	chain := violation.BuildAttribution(violation.AttributionInput{
		Kind:          violation.Kind(kind),
		CurrentState:  string(cur),
		EventType:     ev.EventType,
		ExpectedState: string(expected),
	})

	return Violation{
		Kind:             kind,
		Severity:         f.rules.SeverityFor(kind),
		Domain:           "icu",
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

// buildBlankViolation constructs a data_blank violation. We use the
// KindDataBlank kind with the first missing field name baked into the
// attribution so the UI can render "缺 patient_placeholder" without
// re-deriving. Task #7 adds the structured chain so the React Flow
// tooltip can show the 4-step "saw → blank → label → advice" ladder.
func (f *ICUFSM) buildBlankViolation(ev ingest.Event, missing []string) Violation {
	field := ""
	if len(missing) > 0 {
		field = missing[0]
	}
	kv := map[string]string{
		"event_type": ev.EventType,
		"field":      field,
	}
	if f.patient != "" {
		kv["current_state"] = string(f.state)
	}
	attr := f.rules.AttributerFor(KindDataBlank, kv)
	chain := violation.BuildAttribution(violation.AttributionInput{
		Kind:         violation.KindDataBlank,
		CurrentState: string(f.state),
		EventType:    ev.EventType,
		Field:        field,
	})
	return Violation{
		Kind:             KindDataBlank,
		Severity:         f.rules.SeverityFor(KindDataBlank),
		Domain:           "icu",
		PatientPH:        f.patient,
		EventIndex:       f.count,
		EventType:        ev.EventType,
		CurrentState:     string(f.state),
		Timestamp:        ev.Timestamp,
		Attribution:      attr,
		AttributionChain: chain,
		RuleVersion:       f.rules.Version,
		ProvinceID:        f.rules.ProvinceID,
	}
}

// buildDriftViolation was the in-ICUFSM timestamp_drift constructor used
// from task #5 onward; it has been replaced by the shared
// BuildDriftViolation helper (task #20) so the audit text stays
// byte-identical between transfusion and icu domains. The function is
// removed; callers (Accept above) reach the shared helper directly.

// String renders a one-line diagnostic of the ICU FSM, useful in test
// failure messages.
func (f *ICUFSM) String() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprintf("icu_fsm{state=%s, patient=%s, events=%d, viol=%d, time=%s}",
		f.state, f.patient, f.count, len(f.violations), time.Now().Format(time.RFC3339))
}

// Compile-time interface assertion.
var _ fmt.Stringer = (*ICUFSM)(nil)