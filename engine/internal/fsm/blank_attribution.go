// Package fsm — data_blank attribution chain (task #21).
//
// blank_attribution.go is the *structured* attribution half of the data_blank
// violation class. The free-text "Attribution" string is templated by the
// rule file's attribution_templates map (rule.AttributerFor); this file
// owns the structured AttributionChain that the React Flow tooltip,
// clinical translator (M8), and JSON-LD evidence pack all index against.
//
// The chain is intentionally aligned with the timing-violation chains
// (premature / out_of_order / missing) in shape — same 4-element ladder:
// what we saw → where the FSM was → what was missing → final label. This
// keeps the React Flow renderer simple (one tooltip component, branches
// on Kind) and the JSON-LD validator happy (uniform provenance shape).
//
// We deliberately DO NOT include "current state" for data_blank — by the
// time the validator flags a missing field, the FSM has not advanced, so
// the "where the FSM was" element is the *previous* state. Keeping it
// would over-attribute a data-quality issue to a process stage, which
// is exactly the kind of misclassification task #21 spec explicitly
// forbids ("与流程时序漏洞严格分类区分，互不误归").
package fsm

import (
	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// BuildBlankAttribution converts a BlankViolation + the originating event
// into the AttributionChain the FSM will attach to the canonical
// Violation record. The returned chain is always non-nil with at least 2
// elements so downstream consumers can range safely.
//
// element 0 — what we saw (event_type)
// element 1 — what was missing (field name)
// element 2 — why it matters (data_blank label)
// element 3 — recommended remediation (auditor action)
//
// When multiple BlankViolations are reported for the same event (the
// validator may flag more than one field), BuildBlankAttribution merges
// them into a single chain by joining the field names with " / " so the
// React Flow tooltip stays a single bubble rather than a stack.
func BuildBlankAttribution(ev ingest.Event, blanks []ingest.BlankViolation) []string {
	chain := make([]string, 0, 4)
	eventType := ev.EventType
	if eventType == "" {
		eventType = "<<空>>"
	}
	chain = append(chain, "事件 "+eventType+" 到达")

	if len(blanks) == 0 {
		// Defensive — BuildBlankAttribution should only be called when
		// there is at least one BlankViolation, but a zero-length input
		// produces a generic chain rather than panicking.
		chain = append(chain, "关键字段缺失")
		chain = append(chain, "归因: 数据空白 (data_blank)，无法归属到流程节点")
		chain = append(chain, "建议: 核对上游接口/手输流程，确保必填字段填充")
		return chain
	}

	// Collect field names in declaration order (validator already
	// returns them in declaration order) so the chain reads naturally.
	fields := make([]string, 0, len(blanks))
	for _, b := range blanks {
		if b.Field != "" {
			fields = append(fields, b.Field)
		}
	}
	if len(fields) == 1 {
		chain = append(chain, "关键字段 "+fields[0]+" 缺失")
	} else {
		chain = append(chain, "关键字段 "+joinFields(fields)+" 同时缺失")
	}
	chain = append(chain, "归因: 数据空白 (data_blank)，无法归属到流程节点")
	chain = append(chain, "建议: 核对上游接口/手输流程，确保必填字段填充")
	return chain
}

// joinFields concatenates field names with the canonical separator.
// Inlined here (rather than importing strings.Join) so the helper is
// trivially mockable in tests.
func joinFields(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += " / "
		}
		out += p
	}
	return out
}

// BuildBlankViolation is the FSM-facing constructor that turns a
// validator-emitted BlankViolation into a canonical Violation record.
// The returned Violation.Kind is always KindDataBlank (the engine never
// confuses data_blank with premature / out_of_order / missing) and
// Severity is resolved through violation.ResolveSeverity so the rule
// file's overrides still apply.
//
// Caller must NOT have already advanced the FSM for this event — the
// data_blank class is supposed to halt the FSM until the upstream
// contract is repaired (or the operator acknowledges the omission).
func BuildBlankViolation(
	domain string,
	ev ingest.Event,
	blanks []ingest.BlankViolation,
	rules *Rules,
	currentState string,
	patientPH string,
	eventIndex int,
) Violation {
	chain := BuildBlankAttribution(ev, blanks)

	// Free-text Attribution — first missing field's name is the most
	// informative single placeholder to surface; the structured chain
	// carries the full list.
	primaryField := ""
	if len(blanks) > 0 {
		primaryField = blanks[0].Field
	}

	attribution := ""
	if rules != nil {
		kv := map[string]string{
			"event_type":    ev.EventType,
			"current_state": currentState,
			"field":         primaryField,
		}
		attribution = rules.AttributerFor(KindDataBlank, kv)
	} else {
		attribution = "事件缺关键字段 " + primaryField + "，无法纳入流程归因"
	}

	version := ""
	province := ""
	if rules != nil {
		version = rules.Version
		province = rules.ProvinceID
	}

	return Violation{
		Kind:             KindDataBlank,
		Severity:         violation.ResolveSeverity(violation.KindDataBlank, severityOverridesFromRules(rules)),
		Domain:           domain,
		PatientPH:        patientPH,
		EventIndex:       eventIndex,
		EventType:        ev.EventType,
		CurrentState:     currentState,
		ExpectedState:    "",
		ExpectedStates:   nil,
		Timestamp:        ev.Timestamp,
		Attribution:      attribution,
		AttributionChain: chain,
		RuleVersion:      version,
		ProvinceID:       province,
	}
}

// severityOverridesFromRules is a tiny adapter so BuildBlankViolation can
// resolve severity through the shared violation.ResolveSeverity path
// without re-implementing the lookup. The cast is safe because both
// ViolationKind and the rules' severity map keys are strings.
func severityOverridesFromRules(rules *Rules) violation.OverrideMap {
	if rules == nil {
		return nil
	}
	merged := violation.OverrideMap{}
	// SeverityOverrides wins over Severity (matches Rules.SeverityFor).
	for k, v := range rules.SeverityOverrides {
		merged[violation.Kind(k)] = v
	}
	for k, v := range rules.Severity {
		if _, seen := merged[violation.Kind(k)]; !seen {
			merged[violation.Kind(k)] = v
		}
	}
	return merged
}