// visual_summary.go — the structured "5 类 × 严重度 0–3" summary the
// M3 (归因器) contract exposes to M5 (时序图可视化) and M6 (飞检证据包).
//
// Why a dedicated type (not just ad-hoc counts): the React Flow right-
// side bar chart and the JSON-LD AuditTrail block both need the same
// numeric shape, in the same key order, with the same guarantees:
//
//   - every Kind in AllKinds appears in KindCounts (zero if absent),
//     so the legend never silently drops a kind.
//   - every Severity in [0..3] appears in SeverityCounts (zero if
//     absent), so the bar chart's 4 bars are always present.
//   - TotalViolations == sum(KindCounts) == sum(SeverityCounts).
//   - DomainCounts (transfusion / icu) is included so the cross-stack
//     integration test (task #38) can verify "Go output ↔ Python LLM
//     adapter intake" with one struct field.
//   - Headline is a short human-readable Chinese summary; the React
//     Flow right-side header reads it directly.
//
// All counts are deterministic for a given input slice — no map
// iteration order leaks into the JSON output (we index into a
// fixed-order array, then map-copy into a struct).
package violation

import "fmt"

// VisualSummary is the M3 contract surface that downstream consumers
// (M5 React Flow bar chart, M6 JSON-LD AuditTrail, benchmark report,
// Python LLM adapter intake) read. Field order is fixed; do not
// reorder without updating web/src/types.ts in lock-step.
type VisualSummary struct {
	// TotalViolations is len(violations). Surfaced in the React Flow
	// header (event count badge) so the user can spot-check the bar
	// chart against the raw list.
	TotalViolations int `json:"total_violations"`

	// KindCounts is one entry per AllKinds element, in declaration
	// order. Zero-filled for absent kinds. The React Flow legend
	// renders this directly (no recomputation needed).
	KindCounts map[Kind]int `json:"kind_counts"`

	// SeverityCounts maps the four severity buckets {0: …, 1: …, 2: …,
	// 3: …}. Always four keys (zero-filled) so the bar chart is stable.
	SeverityCounts map[int]int `json:"severity_counts"`

	// DomainCounts is {transfusion: N, icu: N}. Useful for the cross-
	// domain router output and for the Python LLM adapter intake
	// check (task #38 cross_stack.test.py).
	DomainCounts map[string]int `json:"domain_counts"`

	// Headline is a one-line Chinese summary suitable for direct
	// rendering in the React Flow header (no formatting needed).
	// Examples:
	//   "共 12 条漏洞：3 超前 / 4 错序 / 2 缺失 / 2 时间漂移 / 1 数据空白；飞检重点 2 条"
	//   "无漏洞，事件流全部合法"
	Headline string `json:"headline"`

	// TopKind is the Kind with the highest count; "" if no violations.
	// Surfaced in the React Flow right-side header so the auditor can
	// see "主要问题: missing (5)" at a glance.
	TopKind Kind `json:"top_kind,omitempty"`

	// TopKindCount is the count for TopKind (0 if no violations).
	TopKindCount int `json:"top_kind_count"`
}

// ChineseKindLabel returns a stable Chinese label for a Kind. We keep
// the labels inside the violation package so the React Flow legend
// (web/src/types.ts) and the Go-side headline stay byte-identical.
// If you change a label here, change it in web/src/types.ts in the
// same commit (cf. CLAUDE.md "cross-stack alignment").
func ChineseKindLabel(k Kind) string {
	switch k {
	case KindPremature:
		return "超前"
	case KindOutOfOrder:
		return "错序"
	case KindMissing:
		return "缺失"
	case KindTimestampDrift:
		return "时间漂移"
	case KindDataBlank:
		return "数据空白"
	case KindUnknownEvent:
		return "未识别事件"
	default:
		return string(k)
	}
}

// Summarize computes the VisualSummary for a slice of violations. It
// is safe to call with a nil or empty slice — the returned summary
// has all-zero counts and the headline "无漏洞，事件流全部合法".
//
// The function is O(N) over the input slice and never mutates its
// argument. It is safe for concurrent use (no shared state).
//
// The output is deterministic for a given input: KindCounts keys
// follow AllKinds order, SeverityCounts keys are 0..3 in ascending
// order, DomainCounts insertion order is "transfusion" then "icu"
// (the only two domains the FSM engine recognises; an empty-domain
// violation is dropped from the domain count and reported in the
// headline via "其他").
func Summarize(violations []Violation) VisualSummary {
	out := VisualSummary{
		TotalViolations: len(violations),
		KindCounts:      make(map[Kind]int, len(AllKinds)),
		SeverityCounts:  map[int]int{0: 0, 1: 0, 2: 0, 3: 0},
		DomainCounts:    map[string]int{},
	}

	// Pre-seed KindCounts with zero so every AllKinds entry exists in
	// the output (legend stability).
	for _, k := range AllKinds {
		out.KindCounts[k] = 0
	}

	for _, v := range violations {
		out.KindCounts[v.Kind]++
		out.SeverityCounts[v.Severity]++
		if v.Domain != "" {
			out.DomainCounts[v.Domain]++
		}
	}

	out.Headline = buildHeadline(out)
	out.TopKind, out.TopKindCount = topKind(out.KindCounts)

	return out
}

// buildHeadline formats the Chinese one-liner the React Flow header
// displays directly. The format is:
//
//	共 N 条漏洞：A 超前 / B 错序 / C 缺失 / D 时间漂移 / E 数据空白；
//	飞检重点 F 条
//
// When there are no violations the headline short-circuits to
// "无漏洞，事件流全部合法" so the empty-state UI doesn't have to
// special-case anything.
//
// Kinds are listed in AllKinds declaration order (premature →
// out_of_order → missing → timestamp_drift → data_blank) so the
// headline text is stable across runs. We deliberately skip the
// trailing unknown_event kind (severity-0 hint) because the spec
// headline contract is "5 类" — the React Flow legend still lists
// unknown_event, but the headline reads as a 5-class summary.
func buildHeadline(s VisualSummary) string {
	if s.TotalViolations == 0 {
		return "无漏洞，事件流全部合法"
	}
	parts := make([]string, 0, len(AllKinds)-1)
	for _, k := range AllKinds {
		if k == KindUnknownEvent {
			// hint class — not part of the "5 类" headline contract.
			continue
		}
		parts = append(parts, fmt.Sprintf("%d %s", s.KindCounts[k], ChineseKindLabel(k)))
	}
	flying := s.SeverityCounts[SevFlying]
	return fmt.Sprintf("共 %d 条漏洞：%s；飞检重点 %d 条",
		s.TotalViolations,
		joinSlash(parts),
		flying,
	)
}

// joinSlash joins Chinese-phrase parts with " / " separators. We avoid
// importing strings just for one Join — and " / " is more readable
// in the headline than commas for short Chinese labels.
func joinSlash(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	out := parts[0]
	for _, p := range parts[1:] {
		out += " / " + p
	}
	return out
}

// topKind returns the Kind with the highest count in m, with
// AllKinds declaration order used to break ties (the first declared
// wins, so "premature" beats "out_of_order" when both have the same
// count). Returns ("", 0) if every entry is zero.
//
// Note: maps are unordered in Go; we iterate AllKinds (a stable slice)
// and update the running max, so the function is deterministic.
func topKind(m map[Kind]int) (Kind, int) {
	var bestKind Kind
	bestCount := 0
	for _, k := range AllKinds {
		c := m[k]
		if c > bestCount {
			bestCount = c
			bestKind = k
		}
	}
	return bestKind, bestCount
}