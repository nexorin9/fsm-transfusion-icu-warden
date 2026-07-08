// hover_data.go — Task #29 (M5 React Flow 悬浮 + 点击面板).
//
// 为 TimelineDocument 里的每条 TimelineEvent 生成 hover_text 字段,
//供 React Flow SPA 的 mouseEnter tooltip 与右侧 ViolationPanel 共
//用同一份预渲染的中文说明。设计原则:
//
//  1. 漏洞事件:取归因链的第一句(最关键的"哪里错了")。
//  2. 合法事件:用 FSM 当前状态 / 事件类型生成一句"事件 X 已记录,
//     流程位于 Y 状态"——避免合法节点悬浮时只显示冷冰冰的时间戳,
//     让审计员一眼看到"流程进度"。
//  3. 跨域事件:domain 字段同时写入,便于双语审计场景中分清输血
//     与 ICU 流程。
//
// HoverText 字段是可选的(`omitempty`):不依赖 React Flow 的旧版
// timeline.json 仍然可被新 SPA 消费——空字符串走前端 fallback
// 渲染纯时间戳。
package render

import (
	"fmt"
	"strings"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// joinAttributionChain takes a violation.AttributionChain (a slice of
// ordered Chinese sentences) and returns a single multi-sentence
// string suitable for a tooltip. The chain entries are already
// sentence-terminated by the violation package, so we just join with
// a thin space; collapsing to "first sentence only" is what callers
// want for compact tooltips, hence FirstSentence.
func joinAttributionChain(chain []string) string {
	if len(chain) == 0 {
		return ""
	}
	// Trim trailing punctuation/whitespace so the joiner doesn't
	// emit "。, " visual clutter.
	trimmed := make([]string, 0, len(chain))
	for _, s := range chain {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		trimmed = append(trimmed, strings.TrimRight(s, "。.，, "))
	}
	return strings.Join(trimmed, "。 ")
}

// firstSentence returns the first sentence of the joined chain, used
// as the compact tooltip body. We define "sentence" by the chain's
// natural boundary (chain entries are already terminated), so this
// is just `chain[0]` with whitespace cleanup. Returns empty string
// if the chain is empty (caller decides how to render).
func firstSentence(chain []string) string {
	if len(chain) == 0 {
		return ""
	}
	return strings.TrimSpace(chain[0])
}

// hoverTextForViolation composes the tooltip text for a single
// violating event. Layout: "[severity·kind] <first-sentence of chain>"
// so the user gets both the colour code and the diagnosis in one
// glance. When the chain is empty (defence-in-depth: should not
// happen given BuildAttribution always emits ≥4 steps), we degrade
// gracefully to "归因缺失 · 请复核 chain".
func hoverTextForViolation(v violation.Violation) string {
	if v.AttributionChain == nil || len(v.AttributionChain) == 0 {
		return fmt.Sprintf("[s%d %s] 归因缺失 · 请复核 chain", v.Severity, v.Kind)
	}
	first := firstSentence(v.AttributionChain)
	if first == "" {
		return fmt.Sprintf("[s%d %s] %s", v.Severity, v.Kind, v.Attribution)
	}
	return fmt.Sprintf("[s%d %s] %s", v.Severity, v.Kind, first)
}

// hoverTextForLegalEvent composes the tooltip text for a non-
// violating event. Layout: "<event_type> · 流程位于 <current_state>".
// For ICU events we add the domain for clarity (transfusion / icu
// share the same patient sometimes).
func hoverTextForLegalEvent(ev ingest.Event, currentState string) string {
	state := currentState
	if state == "" {
		state = "(未抵达)"
	}
	return fmt.Sprintf("%s · 流程位于 %s · %s", ev.EventType, state, ev.Domain)
}

// FillHoverText walks the TimelineDocument's events slice in place
// and populates each TimelineEvent.HoverText field.
//
// Algorithm:
//   - For events with HasViolation=true, lookup the matching
//     violation by (patient_placeholder, domain, event_index) and
//     use hoverTextForViolation.
//   - For legal events, we can't reconstruct the FSM state at that
//     line from the document alone (the FSM's internal state isn't
//     recorded in TimelineDocument). We synthesize a "已记录 ·
//     行 N" message instead — enough for the audit reader to know
//     this line was processed by the engine.
//
// Returns the number of events whose HoverText was populated. The
// function never short-circuits on error; if a violation lookup
// misses (shouldn't happen given BuildTimeline's pre-population)
// we fall back to a generic "violation" string.
//
// Pure function: no I/O, no RNG, deterministic. Safe to call from
// BuildTimeline and from unit tests.
func (doc *TimelineDocument) FillHoverText() int {
	if doc == nil {
		return 0
	}
	// Index violations by (patient, domain, event_index) for O(N)
	// merge — same key as BuildTimeline uses, so we stay
	// consistent. We keep a *TimelineViolation (the render-side
	// projection) because hoverTextForViolation's contract is
	// field-shape compatible with violation.Violation, but the
	// caller passes the projection to avoid importing the
	// violation package at this layer.
	type vk struct {
		PatientPH  string
		Domain     string
		EventIndex int
	}
	byVK := map[vk]*TimelineViolation{}
	for i := range doc.Violations {
		v := &doc.Violations[i]
		byVK[vk{v.PatientPH, v.Domain, v.EventIndex}] = v
	}
	filled := 0
	for i := range doc.Events {
		ev := &doc.Events[i]
		if ev.HasViolation {
			if v, ok := byVK[vk{ev.PatientPH, ev.Domain, ev.LineNo}]; ok {
				ev.HoverText = hoverTextForViolationFromProjection(v)
			} else {
				// Should not happen — defensive fallback.
				ev.HoverText = fmt.Sprintf("[s%d %s] %s", ev.Severity, ev.ViolationKind, "violation 记录已生成")
			}
		} else {
			ev.HoverText = hoverTextForLegalEvent(
				ingest.Event{
					Domain:    ev.Domain,
					PatientPH: ev.PatientPH,
					EventType: ev.EventType,
				},
				"", // current state unknown from document alone
			)
		}
		filled++
	}
	return filled
}

// hoverTextForViolationFromProjection composes the tooltip text
// from a render-side TimelineViolation projection. Mirrors
// hoverTextForViolation but reads from the narrower type.
func hoverTextForViolationFromProjection(v *TimelineViolation) string {
	if v == nil {
		return ""
	}
	chain := v.Chain
	if len(chain) == 0 {
		return fmt.Sprintf("[s%d %s] %s", v.Severity, v.Kind, v.Attribution)
	}
	first := firstSentence(chain)
	if first == "" {
		return fmt.Sprintf("[s%d %s] %s", v.Severity, v.Kind, v.Attribution)
	}
	return fmt.Sprintf("[s%d %s] %s", v.Severity, v.Kind, first)
}

// HoverTextSummary returns a one-line summary of the hover text
// distribution in the document: how many events carry a non-empty
// hover_text, how many are blank. Useful for the demo script to
// assert that FillHoverText actually ran.
type HoverTextSummary struct {
	WithText   int
	WithoutAny int
	Total      int
}

// SummarizeHoverText counts how many events have a non-empty
// hover_text. Used by hover_data_test.go to assert FillHoverText
// coverage. O(N).
func (doc *TimelineDocument) SummarizeHoverText() HoverTextSummary {
	if doc == nil {
		return HoverTextSummary{}
	}
	s := HoverTextSummary{Total: len(doc.Events)}
	for _, ev := range doc.Events {
		if ev.HoverText != "" {
			s.WithText++
		} else {
			s.WithoutAny++
		}
	}
	return s
}