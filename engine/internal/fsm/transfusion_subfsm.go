package fsm

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// DoubleSignSubFSM encapsulates the Guangdong-style "双人核对" sub-state
// machine. The transfusion main FSM delegates to this sub-FSM during
// the double_sign_pending phase; the sub-FSM tracks which operator IDs
// have signed so far and decides when the main FSM can advance.
//
// Sub-FSM states (private):
//
//	empty           : no operators have signed yet (initial)
//	partial         : at least one distinct operator has signed
//	satisfied       : ≥ Required distinct operators have signed
//
// The sub-FSM never advances the main FSM on its own — it returns a
// boolean verdict ("satisfied or not yet") that the main FSM
// interprets as "go to double_sign_done" or "stay, emit missing".
type DoubleSignSubFSM struct {
	mu sync.Mutex

	// Enabled turns the sub-FSM on. When false, the main FSM treats
	// double_sign_done as a regular transition (no operator check).
	Enabled bool

	// Required is the minimum number of distinct operators required
	// before the sub-FSM reports satisfied. Defaults to 2.
	Required int

	// Distinct, when true, requires the operators to be *different*
	// placeholder IDs (the GD rule). When false, repeated signatures
	// from the same operator count toward the total.
	Distinct bool

	// signedOps[operator_ph] → count of signatures received from that op.
	signedOps map[string]int
}

// NewDoubleSignSubFSM wires a sub-FSM from the rules' DoubleSignCfg.
func NewDoubleSignSubFSM(cfg DoubleSignCfg) *DoubleSignSubFSM {
	required := cfg.Required
	if required <= 0 {
		required = 2
	}
	return &DoubleSignSubFSM{
		Enabled:   cfg.Enabled,
		Required:  required,
		Distinct:  cfg.Distinct,
		signedOps: map[string]int{},
	}
}

// RecordSign registers one operator signature. Returns true iff the
// sub-FSM has now reached the required count and the main FSM may
// advance. Already-recorded operators count again only when Distinct is
// false (and would then be flagged as "same operator signed N times").
func (s *DoubleSignSubFSM) RecordSign(operatorPH string) (satisfied bool, collected int) {
	if s == nil {
		// A nil sub-FSM behaves like "always satisfied" so the main FSM
		// does not need to nil-check on every event.
		return true, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if operatorPH == "" {
		// Anonymous signatures don't count toward the operator tally
		// even when Distinct is false — they would be unfalsifiable.
		return s.SatisfiedLocked(), len(s.signedOps)
	}
	s.signedOps[operatorPH]++
	return s.SatisfiedLocked(), len(s.signedOps)
}

// Satisfied reports whether the sub-FSM has collected enough operators
// to allow the main FSM to advance. Safe to call from any goroutine.
func (s *DoubleSignSubFSM) Satisfied() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.SatisfiedLocked()
}

// SatisfiedLocked is the lock-free version. Callers must hold s.mu.
func (s *DoubleSignSubFSM) SatisfiedLocked() bool {
	if !s.Enabled {
		return true
	}
	if s.Distinct {
		return len(s.signedOps) >= s.Required
	}
	// When Distinct is false, repeated signatures are permitted; in that
	// case we count total signatures rather than distinct operators.
	total := 0
	for _, c := range s.signedOps {
		total += c
	}
	return total >= s.Required
}

// Reset clears the operator count for a new transfusion cycle. The
// sub-FSM keeps its Enabled/Required/Distinct settings — only the
// collected signatures are wiped.
func (s *DoubleSignSubFSM) Reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signedOps = map[string]int{}
}

// Collected returns the sorted list of operator placeholders recorded
// so far. The sort guarantees deterministic ordering in audit logs.
func (s *DoubleSignSubFSM) Collected() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.signedOps))
	for op := range s.signedOps {
		out = append(out, op)
	}
	sort.Strings(out)
	return out
}

// AttributionHint returns a short phrase describing what the sub-FSM
// is currently waiting for, suitable for embedding in a missing-violation
// attribution. The phrase includes the count collected so far and the
// required count, so the auditor sees the gap at a glance.
func (s *DoubleSignSubFSM) AttributionHint() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	collected := len(s.signedOps)
	if !s.Distinct {
		total := 0
		for _, c := range s.signedOps {
			total += c
		}
		collected = total
	}
	distinct := len(s.signedOps)
	ops := make([]string, 0, distinct)
	for op := range s.signedOps {
		ops = append(ops, op)
	}
	sort.Strings(ops)
	opList := strings.Join(ops, ",")
	if opList == "" {
		opList = "(none)"
	}
	return fmt.Sprintf("双人核对 sub-FSM：已收集 %d/%d 个 operator（distinct=%v, collected=%s）",
		collected, s.Required, s.Distinct, opList)
}
