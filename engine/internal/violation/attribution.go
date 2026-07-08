package violation

import "strings"

// AttributionInput is the set of facts the BuildAttribution function
// needs to produce a complete, auditor-readable chain. The struct is
// deliberately permissive: only the fields you set are used, and empty
// fields are skipped from the chain. This lets the same function serve
// the 5 main kinds (premature / out_of_order / missing / drift / blank)
// plus the routing-level rejections.
type AttributionInput struct {
	// Kind is required; it determines the chain template and which
	// fact slots are consulted.
	Kind Kind

	// CurrentState is the FSM state at violation time. May be empty
	// for routing-level rejections or data_blank events with no
	// patient yet bound.
	CurrentState string

	// EventType is the literal event_type string. For Finalize-time
	// missing violations this is the synthetic "<<missing>>" token.
	EventType string

	// ExpectedState is the *primary* next state that would have
	// accepted the event. Optional — out_of_order and premature
	// always set it; data_blank / timestamp_drift do not.
	ExpectedState string

	// ExpectedStates is the *full* legal-next set. Multi-follow-up
	// states (e.g. monitoring_loop → {monitoring_loop, sample_collected,
	// alert_evaluated, discharge}) populate both. Rendered as a single
	// chain element when non-empty.
	ExpectedStates []string

	// Field is the field name for data_blank, or the gap descriptor
	// ("gap=850s > 300s") for timestamp_drift. Empty for other kinds.
	Field string
}

// BuildAttribution produces a structured, ordered chain of reasoning
// steps that together explain *why* a violation was raised. The chain
// is what downstream consumers index against: the React Flow tooltip
// renders element 0 as a "what we saw" badge; the M8 clinical
// translator (llm/persona.py) joins the chain into a single Chinese
// paragraph; the JSON-LD schema.org validator uses it for provenance
// metadata.
//
// The chain elements are intentionally short noun-phrases (no full
// sentences) so callers can render them in tooltip bubbles, side
// panels, and PDF tables without layout overflow.
//
// Returned chain is non-nil (always at least 1 element) so callers can
// safely range over it without a nil check.
func BuildAttribution(in AttributionInput) []string {
	chain := make([]string, 0, 4)

	switch in.Kind {
	case KindPremature, KindOutOfOrder:
		// 1. What we saw.
		chain = append(chain, "事件 "+nonEmpty(in.EventType, "<<未识别>>")+" 到达")
		// 2. Where the FSM was.
		chain = append(chain, "FSM 当时位于 "+nonEmpty(in.CurrentState, "<<未绑定>>"))
		// 3. What was expected instead.
		if exp := joinExpected(in.ExpectedStates, in.ExpectedState); exp != "" {
			chain = append(chain, "流程上应在 "+exp+" 之后才接收此事件")
		} else {
			chain = append(chain, "流程上本不应在此阶段接收此事件")
		}
		// 4. What kind label to use.
		if in.Kind == KindPremature {
			chain = append(chain, "归因: 事件超前到达流程节点")
		} else {
			chain = append(chain, "归因: 事件已过该流程节点才到达")
		}

	case KindMissing:
		// Finalize-time violation: a state in the canonical chain was
		// never visited. The "event" is the synthetic <<missing>>
		// placeholder; the *cause* is "stream stopped at X, never
		// reached Y".
		chain = append(chain, "事件流在 "+nonEmpty(in.CurrentState, "<<未绑定>>")+" 终止")
		if exp := joinExpected(in.ExpectedStates, in.ExpectedState); exp != "" {
			chain = append(chain, "流程上应继续推进到 "+exp+" 但未发生")
		}
		chain = append(chain, "归因: 流程节点缺失")
		chain = append(chain, "建议: 复核病历/系统导出，确认该阶段是否实际发生")

	case KindTimestampDrift:
		// 1. What we saw.
		chain = append(chain, "事件 "+nonEmpty(in.EventType, "<<未识别>>")+" 到达")
		// 2. Where the FSM was.
		if in.CurrentState != "" {
			chain = append(chain, "FSM 当时位于 "+in.CurrentState)
		}
		// 3. The drift measurement.
		chain = append(chain, "相邻事件时间锚 "+nonEmpty(in.Field, "gap=?")+" 超过规则阈值")
		chain = append(chain, "归因: 时间锚不可信，需核对设备时钟")
		chain = append(chain, "建议: 排查监护/输血设备时钟同步；事件本身仍按既迁移动")

	case KindDataBlank:
		// 1. What we saw.
		chain = append(chain, "事件 "+nonEmpty(in.EventType, "<<未识别>>")+" 到达")
		// 2. What was missing.
		if in.Field != "" {
			chain = append(chain, "关键字段 "+in.Field+" 缺失")
		} else {
			chain = append(chain, "关键字段缺失")
		}
		// 3. Why this matters.
		chain = append(chain, "归因: 数据空白 (data_blank)，无法归属到流程节点")
		chain = append(chain, "建议: 核对上游接口/手输流程，确保必填字段填充")

	case KindUnknownEvent:
		// 1. What we saw.
		chain = append(chain, "事件 "+nonEmpty(in.EventType, "<<空>>")+" 不在规则白名单")
		// 2. What the FSM did.
		if in.CurrentState != "" {
			chain = append(chain, "FSM 保持在 "+in.CurrentState+" 不前进")
		}
		chain = append(chain, "归因: 事件类型未识别 (unknown_event) — 可能是厂商字段重命名")
		chain = append(chain, "建议: 检查 schema_adapter 映射或规则 events 清单")

	default:
		// Unknown kind: still produce a single-element chain so callers
		// can range without panicking.
		chain = append(chain, "未识别 violation kind: "+string(in.Kind))
	}

	return chain
}

// JoinAttribution concatenates an AttributionChain into a single
// human-readable paragraph. Each element is joined with the supplied
// separator (default: 中文逗号 + 空格) so the output is suitable for
// the Mermaid timeline labels, the React Flow hover text, and the PDF
// evidence report.
//
// Empty chains produce an empty string (not a default placeholder) so
// callers can distinguish "no chain built" from "chain built but empty".
func JoinAttribution(chain []string, sep string) string {
	if len(chain) == 0 {
		return ""
	}
	if sep == "" {
		sep = "，"
	}
	return strings.Join(chain, sep)
}

// joinExpected renders the expected-state list. Prefers the full
// ExpectedStates slice (when present) over the single ExpectedState
// string. Returns "" if both are empty.
func joinExpected(states []string, primary string) string {
	if len(states) > 0 {
		return strings.Join(states, "/")
	}
	return primary
}

// nonEmpty returns s if non-empty, otherwise fallback. Used to keep
// the chain elements readable when the caller omits a field.
func nonEmpty(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
