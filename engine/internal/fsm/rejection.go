package fsm

import (
	"fmt"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// IllegalTransition is the structured representation of "this event
// should not have been accepted in this state". The FSM *never* silently
// swallows an event: every IllegalTransition is converted into a
// Violation with explicit attribution so the audit trail can show "why"
// this event was rejected, not just "that" it was rejected.
//
// Why a dedicated type rather than reusing Violation directly: callers
// (router, evidence export, render, benchmark) often want to inspect
// the rejection as a first-class value before deciding whether to
// surface it as a violation, log it as a warning, or aggregate it.
// Holding the rejection in a typed struct keeps the conversion logic
// in one place (ToViolation below) and avoids subtle drift between
// "what the FSM would have emitted" and "what the FSM emitted".
type IllegalTransition struct {
	// Domain disambiguates which FSM produced this rejection — the two
	// FSMs share Violation shapes but their rule versions and stage
	// chains are independent.
	Domain string

	// CurrentState is the FSM's state at the moment the offending event
	// arrived. Together with ExpectedStates this is the "you should have
	// been in X" half of the attribution.
	CurrentState string

	// EventType is the event that triggered the rejection. Together with
	// CurrentState and ExpectedStates this is the "you sent Y" half of
	// the attribution.
	EventType string

	// ExpectedStates is the *list* of states from which this event would
	// have been legal. A single string is insufficient when a state has
	// multiple legal follow-ups (e.g. monitoring_loop accepts
	// monitoring_loop / sample_collected / alert_evaluated / discharge).
	// The UI / React Flow can render the full list directly.
	ExpectedStates []string

	// Severity mirrors Violation.Severity so the caller does not have to
	// re-derive the level. Values: 0 = hint, 1 = notice, 2 = important,
	// 3 = flying-inspection key.
	Severity int

	// Attribution is the human-readable explanation, already templated
	// with the concrete event_type / current_state / expected_state, so
	// downstream consumers can render it without going through Rules.
	Attribution string

	// PatientPH / EventIndex / Timestamp / RuleVersion / ProvinceID are
	// echoed through to Violation. Storing them on IllegalTransition too
	// means a caller can log a rejection without first converting it to
	// a Violation.
	PatientPH   string
	EventIndex  int
	Timestamp   time.Time
	RuleVersion string
	ProvinceID  string
}

// Error implements the standard error interface so IllegalTransition can
// be returned as an error from helpers that prefer the typed shape over
// the heavier *Violation struct.
func (it IllegalTransition) Error() string {
	return fmt.Sprintf("illegal transition: domain=%s state=%s event=%s expected=%v",
		it.Domain, it.CurrentState, it.EventType, it.ExpectedStates)
}

// ExpectedForCurrentState returns the explicit list of next-states that
// would have accepted `eventType` from `currentState`, given the rules'
// transition table. This is more useful than "the next state in stage
// order" because ICU states like monitoring_loop have *multiple* legal
// follow-ups. Returns an empty slice if no transition exists.
//
// The returned slice is sorted (rule-defined order) for deterministic
// rendering in the React Flow tooltip.
func ExpectedForCurrentState(rules *Rules, currentState, eventType string) []string {
	if rules == nil || rules.Transition == nil {
		return nil
	}
	row, ok := rules.Transition[currentState]
	if !ok {
		return nil
	}
	next, ok := row[eventType]
	if !ok {
		return nil
	}
	// In practice each (cur, event) pair has at most one next-state, but
	// we return a slice so the API is forward-compatible with rules that
	// model multiple resolution paths.
	out := []string{next}
	return out
}

// BuildIllegalTransition constructs an IllegalTransition from the bare
// FSM inputs. Callers normally don't need this — the engine's Accept
// paths build one in-place — but tests and benchmarks use it to assert
// attribution shape without spinning up a full FSM.
func BuildIllegalTransition(
	domain, currentState, eventType string,
	expectedStates []string,
	severity int,
	ev ingest.Event,
	eventIndex int,
	ruleVersion, provinceID, attribution string,
) IllegalTransition {
	return IllegalTransition{
		Domain:         domain,
		CurrentState:   currentState,
		EventType:      eventType,
		ExpectedStates: expectedStates,
		Severity:       severity,
		Attribution:    attribution,
		PatientPH:      ev.PatientPH,
		EventIndex:     eventIndex,
		Timestamp:      ev.Timestamp,
		RuleVersion:    ruleVersion,
		ProvinceID:     provinceID,
	}
}

// ToViolation converts the IllegalTransition into the engine's canonical
// Violation record. The kind is always set to out_of_order for an unknown
// (current_state, event_type) — i.e. not in the legal transition table —
// and to premature if the caller knows the event's target stage is ahead
// of the current one. Use BuildIllegalTransition + ToViolation as the
// canonical conversion path; tests that depend on specific kinds should
// pass them in directly.
func (it IllegalTransition) ToViolation(kind ViolationKind) Violation {
	expected := ""
	if len(it.ExpectedStates) > 0 {
		expected = it.ExpectedStates[0]
	}
	return Violation{
		Kind:           kind,
		Severity:       it.Severity,
		Domain:         it.Domain,
		PatientPH:      it.PatientPH,
		EventIndex:     it.EventIndex,
		EventType:      it.EventType,
		CurrentState:   it.CurrentState,
		ExpectedState:  expected,
		ExpectedStates: it.ExpectedStates,
		Timestamp:      it.Timestamp,
		Attribution:    it.Attribution,
		RuleVersion:    it.RuleVersion,
		ProvinceID:     it.ProvinceID,
	}
}
