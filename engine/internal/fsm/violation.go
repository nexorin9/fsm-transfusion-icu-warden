// Package fsm holds the deterministic state machines for the transfusion and
// ICU clinical event streams. The package is split into per-domain files
// (transfusion.go, icu.go) plus a shared rules loader and a small Violation
// record used to attribute stream irregularities to "process gaps" rather
// than "human error".
//
// The Violation / ViolationKind types were moved to the dedicated
// engine/internal/violation package in task #7 (M3 漏洞归因器).
// They remain re-exported here as type aliases so the per-domain FSM
// code can keep its short `Violation` / `ViolationKind` spelling
// without an import-prefix every line. New code (evidence export,
// render, React Flow, Python adapter) should import the violation
// package directly.
package fsm

import "github.com/fsm-warden/engine/internal/violation"

// ViolationKind is the five-class (plus unknown_event) taxonomy of
// stream irregularities. Aliased to the canonical definition in
// engine/internal/violation so attribute setters, severity tables,
// and attribution templates all share the same string set.
type ViolationKind = violation.Kind

// Re-export the Kind enum values so existing call sites
// (fsm.KindPremature / fsm.KindOutOfOrder / ...) keep compiling.
const (
	KindPremature      = violation.KindPremature
	KindOutOfOrder     = violation.KindOutOfOrder
	KindMissing        = violation.KindMissing
	KindTimestampDrift = violation.KindTimestampDrift
	KindDataBlank      = violation.KindDataBlank
	KindUnknownEvent   = violation.KindUnknownEvent
)

// Violation is the single struct the engine emits, the evidence pack
// writes, the React Flow timeline renders, and the Python LLM adapter
// translates. Aliased to the canonical definition in
// engine/internal/violation; the canonical type owns the
// AttributionChain field, the Severity scale, and the Kind taxonomy.
type Violation = violation.Violation
