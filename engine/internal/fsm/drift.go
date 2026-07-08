package fsm

import (
	"fmt"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// DriftDetector encapsulates the "time anchor untrusted" check shared by
// TransfusionFSM and ICUFSM (task #20). Per-patient, per-stream: the
// detector remembers the last accepted timestamp; each Accept call
// returns a verdict describing whether the gap from that baseline
// crossed the configured max_drift_seconds threshold.
//
// Why a separate file rather than inlined per FSM:
//
//  1. Transfusion and ICU both want the same gap-arithmetic + verdict-
//     shape contract; the only divergence is the rules file (different
//     default thresholds: 300 s for transfusion dual-sign gaps,
//     30 s for ICU monitoring sampling intervals).
//
//  2. Tests for the drift logic can target the detector in isolation
//     without spinning up a full FSM — see drift_test.go.
//
//  3. The detector does NOT own the violation construction; the caller
//     (TransfusionFSM / ICUFSM) supplies the per-FSM context (current
//     state, domain label, etc.) when it builds the Violation. That
//     keeps the abstraction focused on "did the gap exceed the limit"
//     rather than baking in any one FSM's state plumbing.
//
// Negative drift (timestamp earlier than baseline) is NOT considered
// drift here — that is the "clock rollback" failure mode handled by
// task #23 boundary cases. Drift is strictly "gap too large".
type DriftDetector struct {
	// thresholdSeconds is the upper bound for an allowed gap. Sourced
	// from rules.max_drift_seconds at construction time; zero disables
	// drift detection entirely (caller short-circuits the check).
	thresholdSeconds int

	// lastTimestamp is updated by Accept *after* the verdict is
	// computed (the gap is between THIS event and the previous one).
	// Zero value (hasLastTimestamp=false) means we are still on the
	// first event for this patient; the verdict is "no baseline".
	lastTimestamp     time.Time
	hasLastTimestamp  bool
}

// NewDriftDetector builds a detector with the given threshold. A
// non-positive threshold disables detection (the detector reports
// "never drift" so the caller can skip the wiring entirely).
func NewDriftDetector(thresholdSeconds int) *DriftDetector {
	return &DriftDetector{
		thresholdSeconds: thresholdSeconds,
	}
}

// Threshold returns the configured threshold in seconds. Useful for
// tests and for violation attribution ("gap > 30s threshold").
func (d *DriftDetector) Threshold() int {
	return d.thresholdSeconds
}

// Reset returns the detector to its initial state (no baseline). Call
// whenever the surrounding FSM is reset to a new patient.
func (d *DriftDetector) Reset() {
	d.lastTimestamp = time.Time{}
	d.hasLastTimestamp = false
}

// DriftVerdict is the Accept return shape. Allowed/reason are mutually
// exclusive: a single Accept either reports no-drift or one drift; it
// does NOT summarise a series of failures.
type DriftVerdict struct {
	// Drifted is true when the gap exceeds the configured threshold.
	Drifted bool
	// Gap is the measured interval between THIS event and the previous
	// event for the same patient. Negative gap is NOT classified as
	// drift (clock rollback is a separate concern handled by task #23).
	// Zero when Drifted is false.
	Gap time.Duration
	// BaselineKnown is false on the first event (no comparison yet).
	// On that call, Drifted is always false and Gap is zero.
	BaselineKnown bool
}

// Accept evaluates whether `ts` (relative to the detector's remembered
// last timestamp) exceeds the configured threshold. The verdict is
// pure: it does NOT mutate the detector; the caller must call
// RecordBaseline after Accept to advance the detector for the next call.
//
// Splitting "evaluate then record" lets the caller decide whether a
// data_blank event (which should not advance baseline) vs a real event
// that should advance baseline. ICU uses this split (it advances on
// EVERY event including bad ones, per task #20 review); transfusion
// can choose differently.
//
// Zero-value handling: the literal `time.Time{}` is treated as "no
// timestamp supplied" rather than as year-0001 midnight. Production
// callers always set timestamps; some test fixtures mix timestamped
// and non-timestamped events. Computing a "drift" against the literal
// zero time would yield a 2000-year gap (year 1 → year 2026) and
// trivially fire drift on every test, which is not the intended
// semantic. Both sides of the comparison must be real clock readings
// for the gap to be considered; otherwise the verdict is "no baseline".
func (d *DriftDetector) Accept(ts time.Time) DriftVerdict {
	if d == nil || d.thresholdSeconds <= 0 || !d.hasLastTimestamp {
		return DriftVerdict{Drifted: false, BaselineKnown: d != nil && d.hasLastTimestamp}
	}
	// Skip drift when either side is the zero time: not a clock
	// failure, just missing data (which the data_blank check in the
	// caller handles separately).
	if ts.IsZero() || d.lastTimestamp.IsZero() {
		return DriftVerdict{Drifted: false, BaselineKnown: true}
	}
	gap := ts.Sub(d.lastTimestamp)
	if gap < 0 {
		// Clock rollback (or reordered ingestion). Not drift per
		// task #20's scope; task #23 owns this signal.
		return DriftVerdict{Drifted: false, BaselineKnown: true}
	}
	if gap > time.Duration(d.thresholdSeconds)*time.Second {
		return DriftVerdict{Drifted: true, Gap: gap, BaselineKnown: true}
	}
	return DriftVerdict{Drifted: false, BaselineKnown: true}
}

// RecordBaseline remembers `ts` as the new drift baseline. The caller
// invokes this on every accepted event so the next Accept call
// measures the gap from this event.
//
// We deliberately do NOT auto-record inside Accept; see Accept's doc
// for the rationale (data_blank events can optionally skip recording).
//
// A zero timestamp is recorded as "no baseline" rather than
// year-0001 midnight; the next Accept call will treat the stored
// zero as if no baseline had been recorded yet. This makes test
// fixtures that mix timestamped and non-timestamped events behave
// intuitively (drift between a stamped event and an unstamped one
// is "no signal", not "everything diverges 2000 years").
func (d *DriftDetector) RecordBaseline(ts time.Time) {
	if d == nil {
		return
	}
	if ts.IsZero() {
		d.lastTimestamp = time.Time{}
		d.hasLastTimestamp = false
		return
	}
	d.lastTimestamp = ts
	d.hasLastTimestamp = true
}

// HasBaseline reports whether at least one event has been recorded.
// Used by callers (e.g. ICUFSM.Finalize) that need to know "did we see
// any timestamp for this patient" without poking at internal state.
func (d *DriftDetector) HasBaseline() bool {
	if d == nil {
		return false
	}
	return d.hasLastTimestamp
}

// LastBaseline returns the remembered last timestamp. Returns the
// zero time if no event has been recorded (caller should call
// HasBaseline first if that case is meaningful).
func (d *DriftDetector) LastBaseline() time.Time {
	if d == nil {
		return time.Time{}
	}
	return d.lastTimestamp
}

// BuildDriftViolation is the shared violation builder used by both FSMs.
// It bakes the gap descriptor (e.g. "gap=720s > 300s") into the
// attribution so the auditor / React Flow hover tooltip can quote it
// without re-deriving, mirroring the ICU buildDriftViolation shape that
// has been producing the audit text since task #5.
//
// The caller passes:
//
//   - domain label ("transfusion" / "icu")
//   - the rules.AttributerFor helper to fill the attribution template
//   - the FSM severity resolver (rules.SeverityFor)
//   - the rule version + province id (for evidence provenance)
//   - the patient placeholder + current state + event_index for the audit row
//
// Centralising this here (rather than copy-pasting the gapDesc / chain
// construction in two FSM files) keeps transfusion.go and icu.go thin
// drivers and ensures the audit text is byte-identical across domains.
func BuildDriftViolation(
	domain string,
	ev ingest.Event,
	gap time.Duration,
	currentState string,
	thresholdSeconds int,
	rules *Rules,
	patientPH string,
	eventIndex int,
) Violation {
	if rules == nil {
		// Without rules we have no attributer; emit a syntactically
		// valid but minimal violation rather than panic. This path
		// is only hit by mis-wired callers.
		return Violation{
			Kind:             KindTimestampDrift,
			Severity:         1,
			Domain:           domain,
			PatientPH:        patientPH,
			EventIndex:       eventIndex,
			EventType:        ev.EventType,
			CurrentState:     currentState,
			Timestamp:        ev.Timestamp,
			Attribution:      fmt.Sprintf("时间戳漂移 gap=%ds > %ds", int(gap.Seconds()), thresholdSeconds),
			AttributionChain: nil,
			RuleVersion:      "",
			ProvinceID:       "",
		}
	}

	gapDesc := fmt.Sprintf("gap=%ds > %ds", int(gap.Seconds()), thresholdSeconds)
	kv := map[string]string{
		"event_type":    ev.EventType,
		"current_state": currentState,
		"field":         gapDesc,
	}
	attr := rules.AttributerFor(KindTimestampDrift, kv)
	chain := violation.BuildAttribution(violation.AttributionInput{
		Kind:         violation.KindTimestampDrift,
		CurrentState: currentState,
		EventType:    ev.EventType,
		Field:        gapDesc,
	})

	return Violation{
		Kind:             KindTimestampDrift,
		Severity:         rules.SeverityFor(KindTimestampDrift),
		Domain:           domain,
		PatientPH:        patientPH,
		EventIndex:       eventIndex,
		EventType:        ev.EventType,
		CurrentState:     currentState,
		Timestamp:        ev.Timestamp,
		Attribution:      attr,
		AttributionChain: chain,
		RuleVersion:      rules.Version,
		ProvinceID:       rules.ProvinceID,
	}
}
