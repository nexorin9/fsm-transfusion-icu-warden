package fsm

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsm-warden/engine/internal/violation"
)

// AlertSubFSMState is the public state name of the ICU alert sub-FSM.
// Mirrors the AlertEscalation vocabulary (alert → ack → escalate →
// resolve) so the UI can render the sub-FSM progression explicitly.
type AlertSubFSMState string

const (
	AlertStateNone        AlertSubFSMState = "none"
	AlertStateAwaitingAck AlertSubFSMState = "awaiting_ack"
	AlertStateAcked       AlertSubFSMState = "acked"
	AlertStateEscalated   AlertSubFSMState = "escalated"
	AlertStateResolved    AlertSubFSMState = "resolved"
)

// AlertEscalationSubFSM tracks the "alert → ack → escalate → resolve"
// sub-sequence for ICU alerts. Activation: any event with
// ICUPayload.AlertFlag = true on its payload opens the sub-FSM; the
// main ICU FSM then expects subsequent events to follow the
// ack → escalate → resolve ladder or to be flagged as missing-violations.
//
// Why a dedicated sub-FSM rather than overloading the main ICU state
// machine: the alert cycle is temporal (timeouts matter) and orthogonal
// to the admit → baseline_set → ... → discharge spine. Folding it into
// the main FSM would multiply the transition table and obscure the
// clinical intent.
//
// Sub-FSM states (public):
//
//	none          : no alert active (initial)
//	awaiting_ack  : alert raised, no ack yet
//	acked         : ack received, awaiting escalate or resolve
//	escalated     : escalated, awaiting resolve
//	resolved      : alert handled (transient; main FSM returns to
//	                monitoring_loop after a single non-alert event)
//
// Task #19 adds:
//
//   - Time-window enforcement: ack_timeout (alert → ack) and
//     escalation_timeout (ack → escalate). When a timeout fires the
//     sub-FSM emits a missing-class violation via the main FSM.
//   - Cycle counter (openCycles / escalatedCount) so multi-alert
//     stacking can be benchmarked.
//   - ForceResolve / ForceSatisfied so the main FSM can close a stuck
//     cycle on the next non-alert event without losing the violation
//     trail.
type AlertEscalationSubFSM struct {
	mu sync.Mutex

	// Enabled turns the sub-FSM on. When false, the main ICU FSM treats
	// AlertFlag=true as a no-op (the alert is still recorded on the
	// payload, just not enforced through a sub-sequence).
	Enabled bool

	// AckTimeoutS is the maximum gap (in seconds) between an alert and
	// its ack before the sub-FSM emits a "missing ack" violation. Zero
	// disables the timeout check.
	AckTimeoutS int

	// EscalationTimeoutS is the maximum gap between ack and escalate
	// before the sub-FSM emits a "missing escalate" violation.
	EscalationTimeoutS int

	// state is the current sub-FSM state. See the const block above.
	state AlertSubFSMState

	// ackOps records the operator placeholder who acknowledged the alert;
	// used for attribution if the alert cycle is not closed.
	ackOps []string

	// alertCount is the number of alerts opened since the sub-FSM was
	// last reset. Useful for benchmark / audit logs.
	alertCount int

	// escalatedCount is the number of alerts that reached the escalated
	// state without being resolved within EscalationTimeoutS — i.e.
	// the number of timeout-firing alerts.
	escalatedCount int

	// missingAckCount is the number of alerts that timed out waiting
	// for ack (AckTimeoutS exceeded).
	missingAckCount int

	// missingEscalateCount is the number of alerts that timed out
	// waiting for escalate (EscalationTimeoutS exceeded while in acked).
	missingEscalateCount int

	// stuckMissingCount is the number of "non-alert event arrived while
	// sub-FSM open" violations.
	stuckMissingCount int

	// lastAlertAt / lastAckAt / lastEscalateAt are the timestamps of the
	// most recent alert / ack / escalate, used by the timeout checks.
	lastAlertAt     time.Time // zero means "no alert yet"
	lastAckAt       time.Time
	lastEscalateAt  time.Time
	hasLastAlert    bool
	hasLastAck      bool
	hasLastEscalate bool
}

// NewAlertEscalationSubFSM wires a sub-FSM from the rules' AlertEscalation cfg.
func NewAlertEscalationSubFSM(cfg AlertEscalationCfg) *AlertEscalationSubFSM {
	return &AlertEscalationSubFSM{
		Enabled:            cfg.Enabled,
		AckTimeoutS:        cfg.AckTimeoutS,
		EscalationTimeoutS: cfg.EscalationTimeoutS,
		state:              AlertStateNone,
	}
}

// State returns the current sub-FSM state. Safe to call from any goroutine.
func (s *AlertEscalationSubFSM) State() AlertSubFSMState {
	if s == nil {
		return AlertStateNone
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// Activate opens a new alert cycle. Called by the main ICU FSM when an
// event with AlertFlag=true arrives.
//
// Behavior:
//   - From None / Resolved: opens a fresh awaiting_ack cycle and bumps
//     the alert counter. The previous cycle is considered closed.
//   - From AwaitingAck / Acked: the new alert is "stacked" — we move
//     directly to Escalated because the operator already saw the first
//     alert and a *new* alert arrived before they could close the
//     first. The escalated count increments.
//
// Returns the resulting sub-FSM state.
func (s *AlertEscalationSubFSM) Activate(operatorPH string, ts time.Time) AlertSubFSMState {
	if s == nil {
		return AlertStateNone
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == AlertStateNone || s.state == AlertStateResolved {
		// Fresh alert.
		s.state = AlertStateAwaitingAck
		s.alertCount++
		s.lastAlertAt = ts
		s.hasLastAlert = true
		s.hasLastAck = false
		s.hasLastEscalate = false
		s.ackOps = nil
	} else {
		// Stacked alert: we're already mid-cycle, re-raise as escalated
		// so the next required event becomes escalate/resolve rather
		// than ack. The new alert still counts as a fresh alert
		// (alert_count++) because a separate clinical event fired; the
		// escalation is just our policy for "we were already behind".
		s.state = AlertStateEscalated
		s.alertCount++
		s.escalatedCount++
		s.lastAlertAt = ts
		s.hasLastAlert = true
		s.hasLastAck = false
		s.hasLastEscalate = false
		s.ackOps = nil
	}
	return s.state
}

// RecordAck registers an ack event. Returns the resulting sub-FSM state.
func (s *AlertEscalationSubFSM) RecordAck(operatorPH string, ts time.Time) AlertSubFSMState {
	if s == nil {
		return AlertStateNone
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != AlertStateAwaitingAck {
		// Ack outside the awaiting_ack window — treat as a no-op; the
		// main FSM still records the event but the sub-FSM does not
		// advance. (We do NOT bump missing counters here; that path is
		// handled by CheckTimeout below.)
		return s.state
	}
	s.ackOps = append(s.ackOps, operatorPH)
	s.lastAckAt = ts
	s.hasLastAck = true
	s.state = AlertStateAcked
	return s.state
}

// RecordEscalate registers an escalation event.
func (s *AlertEscalationSubFSM) RecordEscalate(operatorPH string, ts time.Time) AlertSubFSMState {
	if s == nil {
		return AlertStateNone
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != AlertStateAcked {
		return s.state
	}
	s.state = AlertStateEscalated
	s.lastEscalateAt = ts
	s.hasLastEscalate = true
	return s.state
}

// RecordResolve registers a resolve event. The next non-alert main-FSM
// event will transition the sub-FSM back to Resolved → None.
func (s *AlertEscalationSubFSM) RecordResolve(operatorPH string, ts time.Time) AlertSubFSMState {
	if s == nil {
		return AlertStateNone
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != AlertStateAcked && s.state != AlertStateEscalated {
		return s.state
	}
	s.state = AlertStateResolved
	return s.state
}

// MarkIdle is called by the main FSM when a non-alert event arrives
// after Resolve. It clears the resolved flag so the next alert can open
// a fresh cycle.
func (s *AlertEscalationSubFSM) MarkIdle() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == AlertStateResolved {
		s.state = AlertStateNone
	}
}

// IsActive reports whether the sub-FSM is currently mid-cycle (i.e.
// still expecting ack / escalate / resolve).
func (s *AlertEscalationSubFSM) IsActive() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.state {
	case AlertStateAwaitingAck, AlertStateAcked, AlertStateEscalated:
		return true
	}
	return false
}

// AlertCount returns the number of alerts opened since the sub-FSM was
// constructed (or last Reset). Useful for benchmark summaries.
func (s *AlertEscalationSubFSM) AlertCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.alertCount
}

// EscalatedCount returns the number of alerts that reached the escalated
// state (either via a RecordEscalate call or via stacked-alert
// promotion). Useful for benchmarks and audit summaries.
func (s *AlertEscalationSubFSM) EscalatedCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.escalatedCount
}

// MissingAckCount returns the number of alerts that timed out waiting
// for ack (AckTimeoutS exceeded). Populated by CheckTimeout.
func (s *AlertEscalationSubFSM) MissingAckCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.missingAckCount
}

// MissingEscalateCount returns the number of alerts that timed out
// waiting for escalate (EscalationTimeoutS exceeded while in acked).
func (s *AlertEscalationSubFSM) MissingEscalateCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.missingEscalateCount
}

// StuckMissingCount returns the number of "non-alert event arrived while
// sub-FSM was still open" violations. Bumped by ForceResolve below.
func (s *AlertEscalationSubFSM) StuckMissingCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stuckMissingCount
}

// AckOperators returns the sorted list of operator placeholders who
// acknowledged the most recent alert.
func (s *AlertEscalationSubFSM) AckOperators() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.ackOps))
	copy(out, s.ackOps)
	sort.Strings(out)
	return out
}

// Reset clears the alert state. The Enabled/timeout configuration is
// preserved; only the cycle counter and current state are wiped.
func (s *AlertEscalationSubFSM) Reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = AlertStateNone
	s.ackOps = nil
	s.alertCount = 0
	s.escalatedCount = 0
	s.missingAckCount = 0
	s.missingEscalateCount = 0
	s.stuckMissingCount = 0
	s.hasLastAlert = false
	s.hasLastAck = false
	s.hasLastEscalate = false
	s.lastAlertAt = time.Time{}
	s.lastAckAt = time.Time{}
	s.lastEscalateAt = time.Time{}
}

// AttributionHint returns a short phrase describing what the sub-FSM is
// currently waiting for, suitable for embedding in a missing-violation
// attribution.
func (s *AlertEscalationSubFSM) AttributionHint() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ops := make([]string, len(s.ackOps))
	copy(ops, s.ackOps)
	sort.Strings(ops)
	switch s.state {
	case AlertStateAwaitingAck:
		return fmt.Sprintf("告警升级 sub-FSM：已开 %d 次 alert，等 ack", s.alertCount)
	case AlertStateAcked:
		return fmt.Sprintf("告警升级 sub-FSM：已 ack by %s（%v），等 escalate / resolve",
			strings.Join(ops, ","), ops)
	case AlertStateEscalated:
		return fmt.Sprintf("告警升级 sub-FSM：已 escalate，等 resolve")
	}
	return ""
}

// CheckTimeout inspects the current sub-FSM state and the timestamp of
// the most recent event. If the sub-FSM is AwaitingAck and the gap
// from the alert exceeds AckTimeoutS, OR if it is Acked and the gap
// from the ack exceeds EscalationTimeoutS, the function returns a
// Violation describing the timeout and bumps the appropriate counter.
//
// Returns nil if no timeout has fired.
//
// The main ICU FSM is expected to call this on every event (or at
// every Finalize) and append the returned Violation to its own
// violations slice. This keeps the sub-FSM package independent of the
// main FSM's Violation type alias (we re-use the fsm.Violation here).
func (s *AlertEscalationSubFSM) CheckTimeout(now time.Time, patient string) *Violation {
	if s == nil || !s.Enabled {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.state {
	case AlertStateAwaitingAck:
		if s.AckTimeoutS > 0 && s.hasLastAlert && !now.IsZero() {
			gap := now.Sub(s.lastAlertAt)
			if gap > time.Duration(s.AckTimeoutS)*time.Second {
				s.missingAckCount++
				ops := append([]string(nil), s.ackOps...)
				sort.Strings(ops)
				field := fmt.Sprintf("alert→ack gap=%ds > %ds",
					int(gap.Seconds()), s.AckTimeoutS)
				chain := violation.BuildSubFSMAttribution(violation.SubFSMAttributionContext{
					Kind:          violation.SubFSMKindAlertEscalation,
					SubState:      string(AlertStateAwaitingAck),
					CurrentState:  string(IStateMonitoringLoop),
					EventType:     "<<ack timeout>>",
					Collected:     ops,
					Required:      1,
					Distinct:      true,
					ExpectedStates: []string{"alert_ack", "alert_resolve"},
				})
				chain = append(chain, fmt.Sprintf("超时: %s", field))
				return &Violation{
					Kind:             KindMissing,
					Severity:         3, // timeout on a clinical alert = flying-inspection key
					Domain:           "icu",
					PatientPH:        patient,
					EventType:        "<<ack timeout>>",
					CurrentState:     string(AlertStateAwaitingAck),
					ExpectedState:    "alert_ack",
					Attribution:      fmt.Sprintf("告警升级 sub-FSM：ack 超时未到（%s）", field),
					AttributionChain: chain,
					RuleVersion:      "",
					ProvinceID:       "",
				}
			}
		}
	case AlertStateAcked:
		if s.EscalationTimeoutS > 0 && s.hasLastAck && !now.IsZero() {
			gap := now.Sub(s.lastAckAt)
			if gap > time.Duration(s.EscalationTimeoutS)*time.Second {
				s.missingEscalateCount++
				ops := append([]string(nil), s.ackOps...)
				sort.Strings(ops)
				field := fmt.Sprintf("ack→escalate gap=%ds > %ds",
					int(gap.Seconds()), s.EscalationTimeoutS)
				chain := violation.BuildSubFSMAttribution(violation.SubFSMAttributionContext{
					Kind:          violation.SubFSMKindAlertEscalation,
					SubState:      string(AlertStateAcked),
					CurrentState:  string(IStateMonitoringLoop),
					EventType:     "<<escalate timeout>>",
					Collected:     ops,
					Required:      1,
					Distinct:      true,
					ExpectedStates: []string{"alert_escalate", "alert_resolve"},
				})
				chain = append(chain, fmt.Sprintf("超时: %s", field))
				return &Violation{
					Kind:             KindMissing,
					Severity:         3, // timeout on a clinical alert = flying-inspection key
					Domain:           "icu",
					PatientPH:        patient,
					EventType:        "<<escalate timeout>>",
					CurrentState:     string(AlertStateAcked),
					ExpectedState:    "alert_escalate",
					Attribution:      fmt.Sprintf("告警升级 sub-FSM：escalate 超时未到（%s）", field),
					AttributionChain: chain,
					RuleVersion:      "",
					ProvinceID:       "",
				}
			}
		}
	case AlertStateEscalated:
		// After escalate, the next event should be resolve. If the gap
		// from the most recent alert-stage timestamp (ack or escalate,
		// whichever is later) exceeds EscalationTimeoutS, emit a timeout
		// violation. This catches the "escalated but never resolved"
		// clinical failure mode that would otherwise be invisible until
		// Finalize — too late to intervene in real time.
		if s.EscalationTimeoutS > 0 && !now.IsZero() {
			var lastStage time.Time
			if s.hasLastEscalate {
				lastStage = s.lastEscalateAt
			} else if s.hasLastAck {
				lastStage = s.lastAckAt
			}
			if !lastStage.IsZero() {
				gap := now.Sub(lastStage)
				if gap > time.Duration(s.EscalationTimeoutS)*time.Second {
					s.missingEscalateCount++
					ops := append([]string(nil), s.ackOps...)
					sort.Strings(ops)
					field := fmt.Sprintf("ack→escalate gap=%ds > %ds",
						int(gap.Seconds()), s.EscalationTimeoutS)
					chain := violation.BuildSubFSMAttribution(violation.SubFSMAttributionContext{
						Kind:          violation.SubFSMKindAlertEscalation,
						SubState:      string(AlertStateEscalated),
						CurrentState:  string(IStateMonitoringLoop),
						EventType:     "<<resolve timeout>>",
						Collected:     ops,
						Required:      1,
						Distinct:      true,
						ExpectedStates: []string{"alert_resolve"},
					})
					chain = append(chain, fmt.Sprintf("超时: %s", field))
					return &Violation{
						Kind:             KindMissing,
						Severity:         3, // escalated without resolve = flying-inspection key
						Domain:           "icu",
						PatientPH:        patient,
						EventType:        "<<resolve timeout>>",
						CurrentState:     string(AlertStateEscalated),
						ExpectedState:    "alert_resolve",
						Attribution:      fmt.Sprintf("告警升级 sub-FSM：escalate 后未 resolve（%s）", field),
						AttributionChain: chain,
						RuleVersion:      "",
						ProvinceID:       "",
					}
				}
			}
		}
	}
	return nil
}

// CheckStuckOnNonAlert inspects the current sub-FSM state. If the
// sub-FSM is still AwaitingAck / Acked / Escalated when a non-alert
// main-FSM event arrives, the function returns a "stuck" missing
// violation and force-resolves the cycle. This is the "non-alert
// event came in while alert is still open" case — the main ICU FSM
// cannot advance into the next stage while a sub-cycle is still
// pending, so the cycle is closed with a violation rather than left
// open forever.
//
// Returns nil if the sub-FSM is None / Resolved (no stuck state).
//
// The subState argument lets the caller describe what the next legal
// non-alert event would have been (typically "monitoring_loop" or the
// main FSM's current state). The violation carries that hint so the
// auditor sees "alert sub-FSM stuck at <subState>, expected next
// non-alert event X but got Y".
func (s *AlertEscalationSubFSM) CheckStuckOnNonAlert(patient, currentMainState, observedEventType string) *Violation {
	if s == nil || !s.Enabled {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var subState string
	switch s.state {
	case AlertStateAwaitingAck:
		subState = string(AlertStateAwaitingAck)
	case AlertStateAcked:
		subState = string(AlertStateAcked)
	case AlertStateEscalated:
		subState = string(AlertStateEscalated)
	default:
		return nil
	}
	s.stuckMissingCount++
	ops := append([]string(nil), s.ackOps...)
	sort.Strings(ops)
	// Force-close the cycle so the main FSM can resume.
	s.state = AlertStateResolved
	chain := violation.BuildSubFSMAttribution(violation.SubFSMAttributionContext{
		Kind:          violation.SubFSMKindAlertEscalation,
		SubState:      subState,
		CurrentState:  currentMainState,
		EventType:     observedEventType,
		Collected:     ops,
		Required:      1,
		Distinct:      true,
		ExpectedStates: []string{"alert_ack", "alert_escalate", "alert_resolve"},
	})
	chain = append(chain, fmt.Sprintf("强制收尾: 收到非告警事件 %s 时 sub-FSM 仍处于 %s",
		observedEventType, subState))
	return &Violation{
		Kind:             KindMissing,
		Severity:         3,
		Domain:           "icu",
		PatientPH:        patient,
		EventType:        observedEventType,
		CurrentState:     subState,
		ExpectedState:    "alert_resolve",
		Attribution:      fmt.Sprintf("告警升级 sub-FSM：在收到非告警事件 %s 时仍处于 %s，强制收尾", observedEventType, subState),
		AttributionChain: chain,
		RuleVersion:      "",
		ProvinceID:       "",
	}
}
