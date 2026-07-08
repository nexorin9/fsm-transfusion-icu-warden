// vis_summary.go — M5 (时序图) side of task #24's "归因链视觉对齐 +
// 严重度分布统计" requirement.
//
// Background: M3's Summarize() function returns a VisualSummary
// struct (kind counts, severity counts, headline, top_kind). M5's
// React Flow SPA wants that struct embedded in dist/timeline.json
// so the right-side bar chart can consume it directly without re-
// running the aggregation. M6's JSON-LD evidence pack also wants it
// for the AuditTrail section.
//
// This file re-exports the violation-side helpers to the render
// package's callers (cmd/fsm-warden render.go, the JSON-LD evidence
// pack, the e2e fixture scripts) so they don't have to import the
// violation package directly. The actual struct definition lives in
// engine/internal/violation/visual_summary.go (the single source of
// truth); we just provide a thin adapter layer for ergonomic
// cross-package use.
package render

import (
	"github.com/fsm-warden/engine/internal/violation"
)

// VisualSummaryFromViolations is the render-package-side alias of
// violation.Summarize. It exists so the cmd/fsm-warden render.go
// entry point can call render.VisualSummaryFromViolations(vs)
// without having to import the violation package directly (the
// render package already imports it for VisualSummary, but having
// a dedicated render-side helper makes future refactors — e.g.
// pulling a violation-agnostic summary into render/ — easier).
//
// Behaviourally identical to violation.Summarize — see the
// violation package for the contract.
func VisualSummaryFromViolations(vs []violation.Violation) violation.VisualSummary {
	return violation.Summarize(vs)
}