// Package violation is the canonical home of FSM-attributed stream
// irregularities. It owns:
//
//  1. The Violation struct — what the FSM emits, what the evidence pack
//     writes, what the React Flow timeline renders.
//  2. The Kind enumeration — five (well, six with unknown_event) classes
//     of stream irregularity the engine can detect.
//  3. The severity scale (0..3) and its default table.
//  4. The BuildAttribution helper that turns a (state, event, expected)
//     triple into a human-readable attribution chain.
//
// Why a dedicated package rather than embedding these in internal/fsm:
// the violation shape is the *contract* between the engine, the evidence
// pack (JSON-LD), the React Flow timeline, the benchmark harness, and the
// Python LLM adapter. Putting it in its own package makes that contract
// importable from anywhere without pulling in the FSM driver surface
// (transitions, state maps, sub-FSMs) that callers like the renderer
// don't need to know about.
//
// This package is intentionally read-only at runtime: it exposes
// constructors but does not hold mutable global state. The FSM owns the
// violations slice; this package only knows how to shape new entries.
package violation

import "time"

// Severity is the flying-inspection-aware severity scale. Values are
// stable integers so they can be embedded in evidence JSON-LD and
// compared by the React Flow severity filter without string parsing.
//
//	0 — hint       (e.g. unknown event_type, BoundaryVerdict warn)
//	1 — notice     (timestamp_drift, data_blank — operational noise)
//	2 — important  (premature, out_of_order — process gap, audit-worthy)
//	3 — flying     (missing — flying-inspection-key gap)
//
// We keep Severity as a plain int (not a typed int) so the Violation
// struct's JSON serialisation and existing tests (`if v.Severity == 3`)
// keep working without per-callsite casts. The named constants
// (SevHint / SevNotice / SevImportant / SevFlying) are still exported
// for callers that prefer symbolic constants.
type Severity = int

const (
	SevHint      Severity = 0
	SevNotice    Severity = 1
	SevImportant Severity = 2
	SevFlying    Severity = 3
)

// Kind is the five-class (plus unknown_event) taxonomy of stream
// irregularities the engine recognises. Values are stable strings so
// they appear verbatim in JSON-LD evidence, Mermaid timelines, and the
// React Flow legend.
//
//	premature        — event arrived "ahead of schedule" (its target
//	                   stage is past the FSM's current stage).
//	out_of_order     — event arrived "after its time" (current stage
//	                   has already passed the event's target stage).
//	missing          — Finalize-time only: a state in the canonical
//	                   chain was never visited. The most flying-inspection-
//	                   relevant kind.
//	timestamp_drift  — gap between adjacent events exceeded the rule's
//	                   max_drift_seconds. Time anchor no longer trusted.
//	data_blank       — a required field is empty. Distinct from
//	                   JSON parse failure: this is "structurally valid
//	                   JSON, semantically incomplete".
//	unknown_event    — event_type not in rules.Events. The FSM
//	                   stays in its current state (cannot attribute).
type Kind string

const (
	KindPremature       Kind = "premature"
	KindOutOfOrder      Kind = "out_of_order"
	KindMissing         Kind = "missing"
	KindTimestampDrift  Kind = "timestamp_drift"
	KindDataBlank       Kind = "data_blank"
	KindUnknownEvent    Kind = "unknown_event"
)

// AllKinds lists every Kind the engine can emit. The slice order matches
// the enum order above so callers can iterate in declaration order. The
// UI uses this list to render the legend without re-declaring the
// taxonomy.
var AllKinds = []Kind{
	KindPremature,
	KindOutOfOrder,
	KindMissing,
	KindTimestampDrift,
	KindDataBlank,
	KindUnknownEvent,
}

// Violation is the canonical attributed irregularity emitted by the
// engine. It is intentionally a single struct (rather than an interface
// tree) so JSON-LD export, benchmark aggregation, and the React Flow
// timeline can consume the same shape without per-subtype dispatch.
//
// Attribution is both machine- and human-readable: the free-text form
// is what a nurse leader reads in the React Flow hover tooltip; the
// AttributionChain is what the clinical translator (llm/persona.py) and
// the JSON-LD schema.org validator index against.
type Violation struct {
	// Kind is the five-class taxonomy tag.
	Kind Kind `json:"kind"`

	// Severity is the 0..3 scale (see Severity constants).
	Severity Severity `json:"severity"`

	// Domain is "transfusion" or "icu" (mirrors ingest.Domain*).
	Domain string `json:"domain"`

	// PatientPH is the placeholder token the FSM was tracking at the
	// moment the violation was raised. May be empty for router-level
	// rejections (no routing key) — in that case EncounterID is set.
	PatientPH string `json:"patient_placeholder"`

	// EventIndex is the 1-based position of the event in the FSM's
	// accept stream. Routed-level rejections use -1.
	EventIndex int `json:"event_index"`

	// EventType is the literal event_type string. May be the synthetic
	// "<<missing>>" placeholder for Finalize-time missing violations.
	EventType string `json:"event_type"`

	// CurrentState is the FSM state at the moment the violation fired.
	CurrentState string `json:"current_state"`

	// ExpectedState is the *primary* state that would have accepted the
	// event (single). For multi-next-state rules, see ExpectedStates.
	ExpectedState string `json:"expected_state,omitempty"`

	// ExpectedStates is the full legal-next set (for multi-follow-up
	// states like monitoring_loop). Empty for data_blank / drift.
	ExpectedStates []string `json:"expected_states,omitempty"`

	// Timestamp is the event's wall clock. For Finalize-time missing
	// violations it is zero (synthesised).
	Timestamp time.Time `json:"timestamp"`

	// Attribution is the free-text explanation, already templated with
	// concrete event_type / current_state / expected_state / field
	// placeholders. Safe to render directly.
	Attribution string `json:"attribution"`

	// AttributionChain is the structured, ordered list of reasoning
	// steps that produced Attribution. Element 0 is "what we saw",
	// element 1 is "what we expected", element 2 is "why this matters",
	// and so on. The chain is what the clinical translator (M8) and
	// the React Flow tooltip render; Attribution is the joined prose.
	AttributionChain []string `json:"attribution_chain"`

	// RuleVersion is the rules file's `version` field. Surfaced in the
	// evidence pack so flying-inspection can match violations to the
	// rule edition they were detected under.
	RuleVersion string `json:"rule_version"`

	// ProvinceID is the rules file's `province_id` (e.g. "DEFAULT",
	// "GD"). Same flying-inspection provenance rationale.
	ProvinceID string `json:"province_id"`
}
