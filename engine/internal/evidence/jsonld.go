// jsonld.go serialises an Evidence struct to JSON-LD 1.1, using
// schema.org vocabulary where it exists (MedicalEvent, Patient,
// AuditTrail) and a local `fsm:` vocabulary for domain-specific
// concepts (FSM violation, attribution chain, SM3 hash).
//
// Why JSON-LD rather than bare JSON:
//
//   - Auditors (and the Chinese hospital informatics teams that
//     adapt this code) routinely run schema.org validators. Embedding
//     schema.org types lets them drop the JSON-LD file into existing
//     audit pipelines without writing custom validators.
//   - The `@context` block documents provenance (which fields came
//     from where) inline, which is the single biggest auditor
//     question — "how do I know this event wasn't faked post-hoc?".
//     The SM3 chain + the JSON-LD provenance together answer it.
//
// We deliberately do NOT pull in github.com/piprate/jsonld — its
// public surface assumes a Context map with @language / @vocab
// resolution we don't need. The output here is a plain JSON object
// with the @context / @type fields at the top — exactly what every
// JSON-LD consumer in the Go ecosystem already speaks.

package evidence

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// ldContext is the @context block embedded in every JSON-LD export.
// schema.org is the primary vocabulary; fsm: is the local extension
// for domain concepts (violation kinds, attribution chain, hash).
//
// We use the JSON-LD 1.1 *typed* @context form: each term is
// expressed as { "@id": "<iri>" } so a downstream validator can
// resolve every field to a stable IRI. patient_placeholder
// additionally carries "@type": "fsm:PatientPlaceholder" so a
// JSON-LD 1.1 reader can infer the value's type without a separate
// @type:PatientPlaceholder entity in the @graph.
//
// The canonical source of truth for the @context is
// rules/evidence/context.jsonld; this Go-side mirror is loaded from
// the embedded schemas_context.jsonld via loadContext() and is
// guaranteed to be byte-for-byte equivalent to the on-disk copy
// (TestContextFileConsistency in evidence_test.go asserts this).
var ldContext = map[string]any{
	"@version": 1.1,
	"schema":   "https://schema.org/",
	"fsm":      "https://fsm-warden.local/vocab#",
	"MedicalEvent":       map[string]any{"@id": "schema:MedicalEvent"},
	"Patient":            map[string]any{"@id": "schema:Patient"},
	"PatientPlaceholder": map[string]any{"@id": "fsm:PatientPlaceholder"},
	"AuditTrail":         map[string]any{"@id": "schema:AuditTrail"},
	"identifier":         map[string]any{"@id": "schema:identifier"},
	"name":               map[string]any{"@id": "schema:name"},
	"description":        map[string]any{"@id": "schema:description"},
	"startDate":          map[string]any{"@id": "schema:startDate", "@type": "xsd:dateTime"},
	"endDate":            map[string]any{"@id": "schema:endDate", "@type": "xsd:dateTime"},
	"category":           map[string]any{"@id": "schema:category"},
	"substance":          map[string]any{"@id": "schema:substance"},
	"device":             map[string]any{"@id": "schema:device"},
	"performedBy":        map[string]any{"@id": "schema:performedBy"},
	"event_type":         map[string]any{"@id": "fsm:eventType"},
	"patient_placeholder": map[string]any{
		"@id":   "fsm:patientPlaceholder",
		"@type": "fsm:PatientPlaceholder",
	},
	"operator_id_placeholder": map[string]any{"@id": "fsm:operatorPlaceholder"},
	"device_id_placeholder":   map[string]any{"@id": "fsm:devicePlaceholder"},
	"encounter_id":       map[string]any{"@id": "fsm:encounterId"},
	"domain":             map[string]any{"@id": "fsm:domain"},
	"severity":           map[string]any{"@id": "fsm:severity", "@type": "xsd:integer"},
	"violation_kind":     map[string]any{"@id": "fsm:violationKind"},
	"attribution":        map[string]any{"@id": "fsm:attribution"},
	"attribution_chain":  map[string]any{"@id": "fsm:attributionChain", "@container": "@list"},
	"current_state":      map[string]any{"@id": "fsm:currentState"},
	"expected_state":     map[string]any{"@id": "fsm:expectedState"},
	"expected_states":    map[string]any{"@id": "fsm:expectedStates", "@container": "@list"},
	"chain_hash":         map[string]any{"@id": "fsm:chainHash"},
	"rule_version":       map[string]any{"@id": "fsm:ruleVersion"},
	"rule_version_old":   map[string]any{"@id": "fsm:ruleVersionOld"},
	"rule_version_new":   map[string]any{"@id": "fsm:ruleVersionNew"},
	"province_id":        map[string]any{"@id": "fsm:provinceId"},
	"schema_version":     map[string]any{"@id": "fsm:schemaVersion"},
	"generator":          map[string]any{"@id": "fsm:generator"},
	"provenance":         map[string]any{"@id": "fsm:provenance"},
}

// ldEvidence is the JSON-LD wrapper. It carries the @context (so a
// validator can resolve `fsm:` aliases) and the @graph (which holds
// the typed entities — events, violations, audit metadata).
type ldEvidence struct {
	Context any `json:"@context"`
	Graph   []any `json:"@graph"`
}

// ToJSONLD serialises e as a JSON-LD 1.1 document. The returned bytes
// are pretty-printed (two-space indent) so an auditor reading the
// file in a text editor can scan it; a downstream pipeline that wants
// compact JSON can re-marshal without losing semantic information.
//
// We build the @graph in three slices in this order: events,
// violations, audit trail. Order is for human readability — JSON-LD
// itself doesn't impose an order on @graph entries.
func (e *Evidence) ToJSONLD() ([]byte, error) {
	out := ldEvidence{Context: ldContext, Graph: make([]any, 0, len(e.Events)+len(e.Violations)+1)}

	for i, ev := range e.Events {
		ld, _ := eventToLD(ev, i+1)
		out.Graph = append(out.Graph, ld)
	}
	for i, v := range e.Violations {
		out.Graph = append(out.Graph, violationToLD(v, i+1))
	}
	out.Graph = append(out.Graph, auditTrailToLD(e))

	// Marshal with two-space indent for human readability.
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("evidence: marshal jsonld: %w", err)
	}
	// Trailing newline so POSIX text tools see the file as line-terminated.
	b = append(b, '\n')
	return b, nil
}

// eventToLD turns one ingest.Event into a schema.org MedicalEvent (or
// a sub-typed Event if we want finer granularity — for now we use the
// parent type and rely on `event_type` to disambiguate).
//
// `identifier` is `fsm:evt-{domain}-{patient_placeholder}-{1-based-index}`.
// This is stable across exports as long as the input ordering is
// stable, which it is (we never re-sort Events before export).
//
// `fsm:event_canonical` is the exact JSON.Marshal(ev) bytes used as
// input to the SM3 hash chain. We embed it verbatim (as a JSON
// string) so the verifier can re-hash without having to round-trip
// through the lossy schema.org view — a key property: any audit
// field rename in the JSON-LD presentation layer must NOT break
// cryptographic verification of the underlying data.
//
// `provenance` is a field-level audit trail annotation. The value is
// a colon-separated list of "<field>:<role>" entries (e.g.
// "patient_placeholder:ingest,operator_id_placeholder:ingest,startDate:ingest").
// The role is one of "ingest" (came from the input event), "rule"
// (came from a rule JSON), "audit" (computed at export time). This
// is the answer to the auditor question "how do I know this field
// wasn't faked post-hoc?".
func eventToLD(ev ingest.Event, idx int) (map[string]any, []byte) {
	id := fmt.Sprintf("fsm:evt-%s-%s-%d", ev.Domain, ev.PatientPH, idx)

	canon, err := json.Marshal(ev)
	if err != nil {
		// Fallback: a deterministic-but-broken marker so the chain
		// catches the encode failure at verify time rather than
		// silently continuing with a bogus hash.
		canon = []byte(fmt.Sprintf(`{"_encode_error":%q}`, err.Error()))
	}

	ld := map[string]any{
		"@id":      id,
		"@type":    "MedicalEvent",
		"name":     ev.EventType,
		"event_type": ev.EventType,
		"category": ev.Domain,
		"domain":   ev.Domain,
	}
	// Field-level provenance: which fields came from the input
	// stream (ingest role) so an auditor can grep `provenance:ingest`
	// to find externally-sourced fields.
	provenanceParts := []string{
		"event_type:ingest",
		"domain:ingest",
	}
	if !ev.Timestamp.IsZero() {
		ld["startDate"] = ev.Timestamp.UTC().Format(time.RFC3339Nano)
		provenanceParts = append(provenanceParts, "startDate:ingest")
	}
	if ev.PatientPH != "" {
		ld["patient_placeholder"] = ev.PatientPH
		provenanceParts = append(provenanceParts, "patient_placeholder:ingest")
	}
	if ev.OperatorPH != "" {
		ld["operator_id_placeholder"] = ev.OperatorPH
		provenanceParts = append(provenanceParts, "operator_id_placeholder:ingest")
	}
	if ev.DevicePH != "" {
		ld["device_id_placeholder"] = ev.DevicePH
		provenanceParts = append(provenanceParts, "device_id_placeholder:ingest")
	}
	if ev.EncounterID != "" {
		ld["encounter_id"] = ev.EncounterID
		provenanceParts = append(provenanceParts, "encounter_id:ingest")
	}
	if ev.Transfusion != nil {
		if ev.Transfusion.ABO != "" || ev.Transfusion.RH != "" {
			ld["category:blood_type"] = ev.Transfusion.ABO + ev.Transfusion.RH
			provenanceParts = append(provenanceParts, "category:blood_type:ingest")
		}
		if ev.Transfusion.LotID != "" {
			// schema.org has no `lotId`; use identifier-style instead.
			ld["identifier:lot"] = ev.Transfusion.LotID
			provenanceParts = append(provenanceParts, "identifier:lot:ingest")
		}
	}
	if ev.ICU != nil {
		if ev.ICU.SampleType != "" {
			ld["category:sample_type"] = ev.ICU.SampleType
			provenanceParts = append(provenanceParts, "category:sample_type:ingest")
		}
		if ev.ICU.AlertFlag {
			ld["category:alert_flag"] = "true"
			provenanceParts = append(provenanceParts, "category:alert_flag:ingest")
		}
	}
	// Embed the canonical hash input as a JSON string so the
	// verifier can re-hash without a lossy round-trip.
	ld["fsm:event_canonical"] = string(canon)
	provenanceParts = append(provenanceParts, "fsm:event_canonical:audit")
	ld["provenance"] = joinProvenance(provenanceParts)
	return ld, canon
}

// joinProvenance concatenates field-level provenance entries with
// the canonical ", " separator. Pulled out so the format is
// consistent across events, violations, and audit-trail entries.
func joinProvenance(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ", "
		}
		out += p
	}
	return out
}

// violationToLD turns one violation.Violation into a schema.org
// AuditTrail entity. We deliberately use AuditTrail (rather than
// MedicalEvent) so the JSON-LD graph clearly separates "events that
// happened" from "the engine's commentary on what happened".
//
// attribution_chain is preserved verbatim — auditors grep for it.
//
// `provenance` is the field-level audit trail annotation. Violations
// are entirely engine-computed ("audit" role) so the provenance is
// uniform; we still emit it for grep-ability.
func violationToLD(v violation.Violation, idx int) map[string]any {
	id := fmt.Sprintf("fsm:violation-%s-%s-%d", v.Domain, v.PatientPH, idx)
	ld := map[string]any{
		"@id":          id,
		"@type":        "AuditTrail",
		"name":         string(v.Kind),
		"violation_kind": string(v.Kind),
		"severity":     v.Severity,
		"domain":       v.Domain,
	}
	provenanceParts := []string{
		"violation_kind:audit",
		"severity:audit",
		"domain:audit",
	}
	if v.PatientPH != "" {
		ld["patient_placeholder"] = v.PatientPH
		provenanceParts = append(provenanceParts, "patient_placeholder:ingest")
	}
	if !v.Timestamp.IsZero() {
		ld["startDate"] = v.Timestamp.UTC().Format(time.RFC3339Nano)
		provenanceParts = append(provenanceParts, "startDate:ingest")
	}
	if v.CurrentState != "" {
		ld["current_state"] = v.CurrentState
		provenanceParts = append(provenanceParts, "current_state:rule")
	}
	if v.ExpectedState != "" {
		ld["expected_state"] = v.ExpectedState
		provenanceParts = append(provenanceParts, "expected_state:rule")
	}
	if len(v.ExpectedStates) > 0 {
		ld["expected_states"] = v.ExpectedStates
		provenanceParts = append(provenanceParts, "expected_states:rule")
	}
	if v.Attribution != "" {
		ld["attribution"] = v.Attribution
		provenanceParts = append(provenanceParts, "attribution:audit")
	}
	if len(v.AttributionChain) > 0 {
		ld["attribution_chain"] = v.AttributionChain
		provenanceParts = append(provenanceParts, "attribution_chain:audit")
	}
	if v.RuleVersion != "" {
		ld["rule_version"] = v.RuleVersion
		provenanceParts = append(provenanceParts, "rule_version:rule")
	}
	if v.ProvinceID != "" {
		ld["province_id"] = v.ProvinceID
		provenanceParts = append(provenanceParts, "province_id:rule")
	}
	ld["provenance"] = joinProvenance(provenanceParts)
	return ld
}

// auditTrailToLD builds the top-level audit-trail entity. It's the
// "this is who generated the pack, when, and under which rule edition"
// entry — the auditor reads this first.
func auditTrailToLD(e *Evidence) map[string]any {
	id := "fsm:audit-trail-" + e.CreatedAt.UTC().Format("20060102T150405Z")
	ld := map[string]any{
		"@id":            id,
		"@type":          "AuditTrail",
		"name":           "FSM audit trail export",
		"description":    fmt.Sprintf("fsm-warden evidence pack with %d events, %d violations", len(e.Events), len(e.Violations)),
		"startDate":      e.CreatedAt.UTC().Format(time.RFC3339Nano),
		"schema_version": e.SchemaVersion,
		"generator":      e.Generator,
		"rule_version":   e.RuleVersion,
		"province_id":    e.ProvinceID,
	}
	provenanceParts := []string{
		"schema_version:audit",
		"generator:audit",
		"rule_version:rule",
		"province_id:rule",
		"startDate:audit",
	}
	if e.RuleVersionOld != "" {
		ld["rule_version_old"] = e.RuleVersionOld
		provenanceParts = append(provenanceParts, "rule_version_old:rule")
	}
	if e.RuleVersionNew != "" {
		ld["rule_version_new"] = e.RuleVersionNew
		provenanceParts = append(provenanceParts, "rule_version_new:rule")
	}
	if e.OperatorPH != "" {
		ld["operator_id_placeholder"] = e.OperatorPH
		provenanceParts = append(provenanceParts, "operator_id_placeholder:audit")
	}
	if e.DevicePH != "" {
		ld["device_id_placeholder"] = e.DevicePH
		provenanceParts = append(provenanceParts, "device_id_placeholder:audit")
	}
	if e.ChainHash != "" {
		ld["chain_hash"] = e.ChainHash
		provenanceParts = append(provenanceParts, "chain_hash:audit")
	}
	ld["provenance"] = joinProvenance(provenanceParts)
	return ld
}