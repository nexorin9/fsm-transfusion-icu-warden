package fsm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// Rules is the in-memory representation of a JSON rule file. The transition
// table is a *closure*: (current_state, event_type) → next_state. Anything
// not in the table is a violation; the FSM never silently swallows events.
type Rules struct {
	Domain          string                       `json:"domain"`
	ProvinceID      string                       `json:"province_id"`
	Version         string                       `json:"version"`
	States          []string                     `json:"states"`
	Events          map[string]string            `json:"events"`
	Transition      map[string]map[string]string `json:"transitions"`
	StageOrder      []string                     `json:"stage_order"`
	// Severity is the canonical per-kind override map. Hospital sites
	// can dial individual kinds up or down without forking the rule
	// JSON. SeverityOverrides (below) is the same shape under a more
	// descriptive JSON key that the task #20 spec prefers; Severity
	// stays supported for forward compatibility with rule files
	// authored before task #20.
	Severity        map[string]int               `json:"severity"`
	// SeverityOverrides is the spec-mandated JSON key (added in
	// task #20). When both maps are populated, SeverityOverrides
	// wins; the engine merges the two at SeverityFor time.
	SeverityOverrides map[string]int             `json:"severity_overrides"`
	Attributer      map[string]string            `json:"attribution_templates"`
	MaxDriftS       int                          `json:"max_drift_seconds"`
	DoubleSign      DoubleSignCfg                `json:"double_sign"`
	AlertEscalation AlertEscalationCfg           `json:"alert_escalation"`
	// RequiredFields is the data_blank validator contract (task #21).
	// Each entry is a JSON string array naming the fields a well-formed
	// event MUST carry. When the rule file omits this key, the FSM
	// builds a default validator from the schema defaults (see
	// ingest.DefaultValidatorFor).
	RequiredFields  []string                     `json:"required_fields"`
}

// DoubleSignCfg captures the optional "双人核对" sub-FSM policy. When
// enabled, a `double_sign` event moves the FSM into a pending state until
// the configured number of distinct operator_id_placeholder values arrive.
type DoubleSignCfg struct {
	Enabled  bool   `json:"enabled"`
	Required int    `json:"required_operators"`
	Distinct bool   `json:"distinct_required"`
	Note     string `json:"note"`
}

// AlertEscalationCfg captures the optional ICU "alert → ack → escalate →
// resolve" sub-FSM policy. When enabled, events carrying ICUPayload.
// AlertFlag=true open a sub-cycle that the main ICU FSM must close before
// the next non-alert advance. The timeouts are best-effort defaults;
// task #19 will lift them into a proper timestamp-driven check.
type AlertEscalationCfg struct {
	Enabled            bool   `json:"enabled"`
	AckTimeoutS        int    `json:"ack_timeout_seconds"`
	EscalationTimeoutS int    `json:"escalation_timeout_seconds"`
	Note               string `json:"note"`
}

// LoadRules reads a JSON file from disk and decodes it into a Rules struct.
// Unknown fields are accepted (best-effort forward compatibility) so that
// adding optional blocks (e.g. double_sign) does not break older rule files.
func LoadRules(path string) (*Rules, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read rules %s: %w", path, err)
	}
	var r Rules
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("parse rules %s: %w", path, err)
	}
	if r.Domain == "" {
		return nil, fmt.Errorf("rules %s: missing domain", path)
	}
	if len(r.States) == 0 {
		return nil, fmt.Errorf("rules %s: missing states", path)
	}
	if len(r.StageOrder) == 0 {
		r.StageOrder = r.States
	}
	return &r, nil
}

// MustLoadRules panics on error — useful in tests / hard-coded wiring.
func MustLoadRules(path string) *Rules {
	r, err := LoadRules(path)
	if err != nil {
		panic(err)
	}
	return r
}

// SeverityFor returns the configured severity for a kind, falling back to a
// sensible default so an under-specified rule file still produces useful
// output. 0 = hint, 1 = notice, 2 = important, 3 = flying-inspection key.
//
// Lookup order (task #20 spec):
//
//  1. r.SeverityOverrides[kind]  (new severity_overrides key, takes priority)
//  2. r.Severity[kind]            (legacy severity key, kept for back-compat)
//  3. violation.DefaultSeverity(kind) (canonical default table)
//
// Bounds clamp keeps the result on the 0..3 scale even if a rule file
// author hand-typed a value outside the documented range.
//
// Implementation note (task #7): the canonical default table now lives
// in engine/internal/violation. This method stays as the rule-aware
// wrapper that consults the override maps first, then delegates to
// violation.DefaultSeverity for the fallback. Tests asserting exact
// severity values (e.g. "missing must be 3") continue to pass because
// the violation default table matches the historical hard-coded values.
func (r *Rules) SeverityFor(kind ViolationKind) int {
	clamp := func(v int) int {
		if v < int(violation.SevHint) {
			return int(violation.SevHint)
		}
		if v > int(violation.SevFlying) {
			return int(violation.SevFlying)
		}
		return v
	}
	ks := string(kind)
	if r != nil {
		if v, ok := r.SeverityOverrides[ks]; ok {
			return clamp(v)
		}
		if v, ok := r.Severity[ks]; ok {
			return clamp(v)
		}
	}
	return int(violation.DefaultSeverity(violation.Kind(kind)))
}

// StageIndex returns the position of a state in StageOrder. Unknown states
// return -1 so callers can use the result to detect "ahead" / "behind"
// transitions without panicking.
func (r *Rules) StageIndex(state string) int {
	for i, s := range r.StageOrder {
		if s == state {
			return i
		}
	}
	return -1
}

// AttributerFor returns the template + fills it in. The set of recognised
// placeholders is intentionally small (event_type / current_state /
// expected_state / field) so callers do not have to think about escaping.
func (r *Rules) AttributerFor(kind ViolationKind, kv map[string]string) string {
	tpl, ok := r.Attributer[string(kind)]
	if !ok {
		tpl = string(kind)
	}
	out := tpl
	for k, v := range kv {
		out = strings.ReplaceAll(out, "{"+k+"}", v)
	}
	return out
}

// EventToState looks up the canonical state that a given event_type drives
// the FSM into. Returns "" if the event_type is not in the rules — that is
// the "unknown event" path.
func (r *Rules) EventToState(eventType string) string {
	if r.Events == nil {
		return ""
	}
	return r.Events[eventType]
}

// NextState returns the destination state for (cur, event) according to the
// transition table. Returns "" if the (cur, event) pair is not in the table
// — that is the FSM's signal that the caller must emit a violation.
func (r *Rules) NextState(cur, eventType string) string {
	row, ok := r.Transition[cur]
	if !ok {
		return ""
	}
	next, ok := row[eventType]
	if !ok {
		return ""
	}
	return next
}

// BuildValidator assembles an ingest.EventValidator from the rule file's
// RequiredFields list. When the rule file omits the key, BuildValidator
// falls back to ingest.DefaultValidatorFor(domain) so every FSM has a
// usable validator even when the rule file is hand-authored without the
// data_blank contract.
//
// The mapping from rule-file string → ingest.FieldSpec is mechanical but
// kept here (rather than in the ingest package) so the rules-file schema
// is owned by the fsm package: changing the rule-file key never touches
// the ingest schema.
func (r *Rules) BuildValidator() *ingest.EventValidator {
	if r == nil {
		return nil
	}
	if len(r.RequiredFields) == 0 {
		return ingest.DefaultValidatorFor(r.Domain)
	}
	specs := make([]ingest.FieldSpec, 0, len(r.RequiredFields))
	for _, name := range r.RequiredFields {
		specs = append(specs, ingest.FieldSpec{
			Name: name,
			Kind: inferFieldKind(name),
		})
	}
	return ingest.NewValidator(specs, r.Domain)
}

// inferFieldKind is the small lookup table that maps rule-file field
// names to ingest.FieldKind values. Adding a new field to either domain
// means adding a case here.
func inferFieldKind(name string) ingest.FieldKind {
	switch name {
	case "patient_placeholder", "event_type",
		"operator_id_placeholder", "device_id_placeholder",
		"encounter_id":
		return ingest.KindString
	case "timestamp", "sampling_time":
		return ingest.KindTime
	default:
		return ingest.KindString
	}
}
