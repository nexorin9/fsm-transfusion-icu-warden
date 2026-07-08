package violation

import (
	"fmt"
	"sort"
	"strings"
)

// SubFSMAttributionContext is the structured snapshot a sub-FSM (such as
// the transfusion "双人核对" / double-sign sub-FSM, or the ICU alert
// escalation sub-FSM) hands to a missing-violation builder. It captures
// *only* the facts needed to produce a fully-attributed chain — no
// pointers back into the sub-FSM, so this struct can be safely passed
// across package boundaries.
//
// The shape is deliberately engine-agnostic: a Kind field plus
// sub-state-specific attributes. New sub-FSMs can reuse the same chain
// builder by passing a different Kind — no new builder function
// required. This keeps the violation contract the React Flow timeline
// and the JSON-LD validator already know how to render.
type SubFSMAttributionContext struct {
	// Kind identifies which sub-FSM emitted this attribution. Today
	// the only value is SubFSMKindDoubleSign; future sub-FSMs (alert
	// escalation, etc.) can extend this set without changing the
	// chain builder.
	Kind SubFSMKind

	// SubState is the sub-FSM's current private state. Examples for
	// the double-sign sub-FSM: "awaiting_sign1", "awaiting_sign2",
	// "signed".
	SubState string

	// CurrentState is the *main* FSM state at the moment the
	// sub-FSM fired the missing-violation (e.g. "double_sign_pending"
	// in the transfusion chain). Mirrors the existing
	// AttributionInput.CurrentState so downstream renderers can
	// fall back to it when a sub-FSM context is absent.
	CurrentState string

	// EventType is the literal event_type that triggered the
	// sub-FSM check (typically "double_sign_done" or "alert_resolve").
	EventType string

	// ExpectedStates lists the states the sub-FSM is *waiting* for.
	// For the double-sign sub-FSM this is typically the same
	// CurrentState (still waiting inside the pending phase) but
	// with the additional operator slot context.
	ExpectedStates []string

	// Collected lists operator / device placeholders the sub-FSM
	// has already gathered, sorted lexicographically for deterministic
	// output. Empty for the very first event.
	Collected []string

	// Required is the minimum count the sub-FSM requires to advance.
	// For the double-sign sub-FSM this is the configured
	// required_operators (typically 2). The builder reports both
	// the count collected and the count required.
	Required int

	// Distinct, when true, indicates the sub-FSM requires *distinct*
	// placeholders (e.g. the GD rule's "different operators"). When
	// false, repeated signatures are accepted.
	Distinct bool
}

// SubFSMKind enumerates the sub-FSMs the chain builder knows how to
// render. The string values are stable so they can appear verbatim in
// the JSON-LD evidence pack without further translation.
type SubFSMKind string

const (
	// SubFSMKindDoubleSign is the Guangdong-style transfusion
	// "双人核对" sub-FSM (transfusion_subfsm.go).
	SubFSMKindDoubleSign SubFSMKind = "double_sign"

	// SubFSMKindAlertEscalation is the ICU alert-ack-escalate-resolve
	// sub-FSM (icu_subfsm.go). Reserved for future use by task #19
	// — declared here so the contract is stable.
	SubFSMKindAlertEscalation SubFSMKind = "alert_escalation"
)

// BuildSubFSMAttribution produces the structured attribution chain for
// a sub-FSM-driven missing violation. The shape mirrors the 4-5 step
// pattern of BuildAttribution (KindMissing branch) but is anchored on
// the sub-FSM's private state and operator tally, not on the main
// FSM's transition table.
//
// Returned chain is non-nil (always at least 1 element). Element order:
//
//	[0] what the engine saw (event_type)
//	[1] where the main FSM was (current_state)
//	[2] where the sub-FSM was waiting (sub_state)
//	[3] how many operators have signed vs how many are required
//	[4] (when Distinct) the already-collected operator list
//	[5] label: "归因: 双人核对未完成" or similar
//	[6] suggestion: "建议: 复核护理记录 / 通知护士长"
//
// Renderers can collapse elements 3 and 4 into a single
// "已签 X/Y（distinct=true, collected=[...]）" line if they prefer a
// denser view; the chain stays semantically equivalent either way.
func BuildSubFSMAttribution(ctx SubFSMAttributionContext) []string {
	chain := make([]string, 0, 7)

	// 1. What we saw.
	ev := nonEmpty(ctx.EventType, "<<未识别>>")
	chain = append(chain, fmt.Sprintf("事件 %s 触发 sub-FSM 检查", ev))

	// 2. Where the main FSM was.
	mainState := nonEmpty(ctx.CurrentState, "<<未绑定>>")
	chain = append(chain, fmt.Sprintf("主 FSM 当时位于 %s", mainState))

	// 3. Where the sub-FSM was waiting.
	subState := nonEmpty(ctx.SubState, "<<未初始化>>")
	switch ctx.Kind {
	case SubFSMKindDoubleSign:
		chain = append(chain, fmt.Sprintf("双人核对 sub-FSM 处于 %s", subState))
	case SubFSMKindAlertEscalation:
		chain = append(chain, fmt.Sprintf("告警升级 sub-FSM 处于 %s", subState))
	default:
		chain = append(chain, fmt.Sprintf("sub-FSM[%s] 处于 %s", ctx.Kind, subState))
	}

	// 4. Operator / device tally (collected vs required).
	collectedCount := len(ctx.Collected)
	if !ctx.Distinct {
		// When Distinct is false, repeated signatures count toward the
		// total. We only have the distinct set here, so we surface
		// "at least N" wording instead of fabricating a larger count.
		chain = append(chain, fmt.Sprintf("已收集 %d 个（distinct=%v, required=%d）",
			collectedCount, ctx.Distinct, ctx.Required))
	} else {
		chain = append(chain, fmt.Sprintf("已收集 %d/%d 个不同的 operator（distinct=%v）",
			collectedCount, ctx.Required, ctx.Distinct))
	}

	// 5. (Optional) collected list — only when there is at least one
	// entry. This gives the auditor / nurse leader a concrete list to
	// cross-reference with the paper signature sheet, instead of an
	// abstract "waiting for N more operators" message.
	if collectedCount > 0 {
		// Defensive copy + sort so the chain is stable even if the
		// caller passes an unsorted slice.
		ops := make([]string, len(ctx.Collected))
		copy(ops, ctx.Collected)
		sort.Strings(ops)
		chain = append(chain, fmt.Sprintf("已收集 operator 占位：%s",
			strings.Join(ops, ",")))
	}

	// 6. Label.
	switch ctx.Kind {
	case SubFSMKindDoubleSign:
		chain = append(chain, "归因: 双人核对未完成（缺第二操作者签核）")
	case SubFSMKindAlertEscalation:
		chain = append(chain, "归因: 告警升级流程未闭环")
	default:
		chain = append(chain, fmt.Sprintf("归因: sub-FSM[%s] 未满足前进条件", ctx.Kind))
	}

	// 7. Suggestion.
	switch ctx.Kind {
	case SubFSMKindDoubleSign:
		chain = append(chain, "建议: 通知当班护士长补签或复核护理记录，确认第二操作者是否实际到场")
	case SubFSMKindAlertEscalation:
		chain = append(chain, "建议: 通知 ICU 主班确认告警是否已被人工确认 / 是否需要升级")
	default:
		chain = append(chain, "建议: 复核 sub-FSM 触发条件并补齐缺失步骤")
	}

	return chain
}

// BuildSubFSMAttributionShort is a one-line Chinese summary of the
// sub-FSM attribution, suitable for the existing Attribution field on
// the Violation struct (which the React Flow tooltip and Mermaid
// timeline render directly). It collapses the structured chain into a
// single sentence that names the sub-FSM, the operator tally, and the
// suggestion in one line.
//
// Empty inputs degrade gracefully — a missing patient placeholder or
// event type falls back to the same <<未...>> sentinels used by
// BuildAttribution, so existing renderer code keeps working.
func BuildSubFSMAttributionShort(ctx SubFSMAttributionContext) string {
	subName := "sub-FSM"
	switch ctx.Kind {
	case SubFSMKindDoubleSign:
		subName = "双人核对 sub-FSM"
	case SubFSMKindAlertEscalation:
		subName = "告警升级 sub-FSM"
	}

	collectedCount := len(ctx.Collected)
	var tally string
	if ctx.Distinct {
		tally = fmt.Sprintf("%d/%d 个不同 operator", collectedCount, ctx.Required)
	} else {
		tally = fmt.Sprintf("至少 %d/%d 个 operator（distinct=false）", collectedCount, ctx.Required)
	}

	mainState := nonEmpty(ctx.CurrentState, "<<未绑定>>")
	ev := nonEmpty(ctx.EventType, "<<未识别>>")
	return fmt.Sprintf("%s 在主 FSM %s 收到事件 %s 时未完成（已签 %s）",
		subName, mainState, ev, tally)
}