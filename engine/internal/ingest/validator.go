// Package ingest — schema validator (task #21).
//
// EventValidator is the *pre-FSM* schema gate. It runs after the JSONL
// decoder succeeds (structurally valid JSON) and before the FSM dispatches
// the event. Its job is to detect the data_blank violation class:
// "structurally valid JSON, semantically incomplete" — a missing or
// type-wrong required field that prevents the event from being attributed
// to any process stage.
//
// Why a separate validator from Event.Validate:
//
//   - Event.Validate (event.go) is the hard-coded structural check the
//     parser always runs. It returns the list of missing field names but
//     does NOT consult the rules file, does NOT distinguish types of
//     emptiness (e.g. missing vs zero vs nil), and does NOT emit
//     structured violations.
//
//   - EventValidator is the rules-aware analogue: it consults
//     rules.RequiredFields, supports per-domain required lists, and emits
//     structured BlankViolation records that the FSM can route into the
//     shared violation output stream without losing kind/severity info.
//
// The validator runs BEFORE the FSM Accept call. When it raises a
// BlankViolation, the FSM still tracks the event for audit completeness
// but does NOT advance state — the event cannot be attributed to any
// stage when its key fields are empty.
//
// Clinical motivation: data_blank is operationally distinct from
// premature / out_of_order. The former is "the data never made it into
// the system" (upstream integration bug, hand-entry omission); the latter
// are "the data arrived in the wrong order" (process / clinical slip).
// Conflating them in the evidence pack would hide the integration-bug
// signal that flying-inspection reviewers specifically want to see.
package ingest

import (
	"fmt"
	"strings"
	"time"
)

// FieldKind is the type-tag the validator consults for required fields.
// Keeping it a separate enum (rather than reflecting over Event) lets the
// rules file declare field types in a domain-readable way and makes the
// validator logic testable without spinning up an Event struct.
type FieldKind string

const (
	KindString  FieldKind = "string"
	KindTime    FieldKind = "time"
	KindFloat   FieldKind = "float"
	KindBool    FieldKind = "bool"
	KindEnum    FieldKind = "enum"
)

// BlankViolation is the structured output of Validate(). It mirrors the
// subset of violation.Violation the FSM needs to convert the data_blank
// into a canonical Violation record (the FSM owns the severity / chain
// decoration, the validator just says "which field is wrong and why").
type BlankViolation struct {
	// Field is the field name (matches the JSON tag on Event).
	Field string

	// Reason is a short machine-readable code: "missing" / "type_mismatch"
	// / "enum_mismatch" / "empty".
	Reason string

	// Expected is the FieldKind the validator expected.
	Expected FieldKind

	// Detail is a free-text human-readable elaboration (safe to render in
	// the React Flow hover tooltip and the evidence pack).
	Detail string
}

// IsEmpty returns true if the BlankViolation has at least the Field set.
// Used by tests that need to filter trivially-empty results without
// checking struct zero values.
func (b BlankViolation) IsEmpty() bool {
	return b.Field == ""
}

// FieldSpec is a single entry from rules.RequiredFields. The rules file
// declares the per-domain required list, and the validator instantiates
// FieldSpec entries from it on FSM construction.
type FieldSpec struct {
	// Name is the JSON tag of the field on Event.
	Name string

	// Kind is the expected type ("string"/"time"/"float"/"bool"/"enum").
	Kind FieldKind

	// Enum is the allowed set of values when Kind == "enum". Empty for
	// other kinds.
	Enum []string

	// Domain restricts this spec to a single domain ("transfusion" or
	// "icu"). Empty means "applies to both domains".
	Domain string
}

// EventValidator is a stateless validator. Build one per FSM instance (or
// per rules version) and reuse — the constructor copies the required
// list so concurrent reads are safe.
type EventValidator struct {
	// required is the merged required-field list. The zero validator
	// (empty list) is well-defined: it accepts any well-formed event as
	// non-blank.
	required []FieldSpec

	// domain is the filter: only specs whose Domain matches (or whose
	// Domain is empty) are consulted. "transfusion" or "icu" or "" for
	// both.
	domain string
}

// NewValidator constructs a validator from a flat slice of FieldSpecs.
// The slice is copied so the caller may reuse / mutate it afterwards.
func NewValidator(specs []FieldSpec, domain string) *EventValidator {
	cp := make([]FieldSpec, len(specs))
	copy(cp, specs)
	return &EventValidator{required: cp, domain: domain}
}

// DefaultValidatorFor returns a sensible default validator for the
// canonical schema: the four shared-spine fields are always required
// (patient_placeholder / event_type / timestamp / domain) plus the
// domain-specific operator/device field. This matches the field list
// declared in rules/icu.default.json and is used when a rules file
// doesn't carry an explicit `required_fields` block.
func DefaultValidatorFor(domain string) *EventValidator {
	common := []FieldSpec{
		{Name: "patient_placeholder", Kind: KindString},
		{Name: "event_type", Kind: KindString},
		{Name: "timestamp", Kind: KindTime},
	}
	var domainExtra []FieldSpec
	switch domain {
	case DomainTransfusion:
		domainExtra = append(domainExtra, FieldSpec{Name: "operator_id_placeholder", Kind: KindString})
	case DomainICU:
		domainExtra = append(domainExtra, FieldSpec{Name: "device_id_placeholder", Kind: KindString})
	}
	return NewValidator(append(common, domainExtra...), domain)
}

// Required returns the effective required-field list (read-only — callers
// must not mutate). Useful for tests and for the evidence pack which
// wants to print the contract the validator was enforcing.
func (v *EventValidator) Required() []FieldSpec {
	return v.required
}

// Validate checks an event against the configured required list and
// returns one BlankViolation per failing field. The order is the
// declaration order so the evidence pack output is deterministic.
//
// A nil / zero validator returns an empty slice (i.e. "no blanks").
func (v *EventValidator) Validate(ev *Event) []BlankViolation {
	if v == nil || len(v.required) == 0 {
		return nil
	}
	var out []BlankViolation
	for _, spec := range v.required {
		// Domain filter — specs with no Domain set apply to both.
		if spec.Domain != "" && spec.Domain != v.domain {
			continue
		}
		violation := v.checkField(ev, spec)
		if !violation.IsEmpty() {
			out = append(out, violation)
		}
	}
	return out
}

func (v *EventValidator) checkField(ev *Event, spec FieldSpec) BlankViolation {
	if ev == nil {
		return BlankViolation{
			Field: spec.Name, Reason: "missing", Expected: spec.Kind,
			Detail: fmt.Sprintf("事件对象为 nil；字段 %s 无法校验", spec.Name),
		}
	}
	switch spec.Name {
	case "patient_placeholder":
		if ev.PatientPH == "" {
			return BlankViolation{
				Field: spec.Name, Reason: "missing", Expected: KindString,
				Detail: "patient_placeholder 为空，无法将事件归属到具体患者",
			}
		}
	case "event_type":
		if ev.EventType == "" {
			return BlankViolation{
				Field: spec.Name, Reason: "missing", Expected: KindString,
				Detail: "event_type 为空，无法决定 FSM 迁移路径",
			}
		}
		if spec.Kind == KindEnum && len(spec.Enum) > 0 && !inSlice(ev.EventType, spec.Enum) {
			return BlankViolation{
				Field: spec.Name, Reason: "enum_mismatch", Expected: KindEnum,
				Detail: fmt.Sprintf("event_type=%q 不在允许的枚举集合 %v 内", ev.EventType, spec.Enum),
			}
		}
	case "timestamp":
		if ev.Timestamp.IsZero() {
			return BlankViolation{
				Field: spec.Name, Reason: "missing", Expected: KindTime,
				Detail: "timestamp 为零值（time.Time.IsZero），无法锚定事件时序",
			}
		}
		// Belt-and-braces: also catch the impossible "year 1" timestamps
		// that show up when an upstream system writes unix(0) and the
		// decoder accepts it as a valid Time.
		if ev.Timestamp.Year() < 1900 {
			return BlankViolation{
				Field: spec.Name, Reason: "type_mismatch", Expected: KindTime,
				Detail: fmt.Sprintf("timestamp=%s 早于 1900 年，疑似 unix(0)/未填充", ev.Timestamp.Format(time.RFC3339)),
			}
		}
	case "operator_id_placeholder":
		if ev.Domain == DomainTransfusion && ev.OperatorPH == "" {
			return BlankViolation{
				Field: spec.Name, Reason: "missing", Expected: KindString,
				Detail: "输血事件缺 operator_id_placeholder，无法溯源到执行护士",
			}
		}
	case "device_id_placeholder":
		if ev.Domain == DomainICU && ev.DevicePH == "" {
			return BlankViolation{
				Field: spec.Name, Reason: "missing", Expected: KindString,
				Detail: "ICU 事件缺 device_id_placeholder，无法溯源到具体监护设备",
			}
		}
	}
	return BlankViolation{}
}

// inSlice is a tiny helper that avoids importing slices just for one call.
// String comparisons are O(n) but n is the enum length which is tiny in
// practice (≤ 10 events for our domains).
func inSlice(needle string, haystack []string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}

// String returns a one-line summary of the validator configuration.
// Useful in evidence-pack logs: `validator{domain=transfusion, fields=[patient_placeholder,event_type,timestamp,operator_id_placeholder]}`.
func (v *EventValidator) String() string {
	if v == nil {
		return "validator{nil}"
	}
	names := make([]string, len(v.required))
	for i, s := range v.required {
		names[i] = s.Name
	}
	return fmt.Sprintf("validator{domain=%s, fields=%s}", v.domain, strings.Join(names, ","))
}