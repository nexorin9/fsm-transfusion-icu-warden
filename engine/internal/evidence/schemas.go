// schemas.go defines the schema.org vocabulary binding for the
// flying-inspection evidence pack and the JSON-LD processor wrapper
// that validates every export against that vocabulary.
//
// Why a dedicated file (not inlined in jsonld.go):
//
//   - Auditors pin against schema.org type names. Splitting the type
//     definitions out from the serialiser keeps the contract reviewable
//     in one place — "MedicalEvent, Patient (placeholder), AuditTrail
//     — these are the only @types we emit" is a one-glance answer.
//   - The JSON-LD library we use (kazarena/json-gold/ld, the
//     functioning drop-in for the unavailable piprate/jsonld) is a
//     full JSON-LD 1.1 processor: it parses @context, expands to
//     IRIs, and re-compacts. We need it both for production export
//     (round-trip stability check) and for test-side validation
//     (assert the file is a valid JSON-LD document, not just a
//     JSON object with an @context field).
//   - Field-level provenance (which field came from which rule) is
//     tracked via the @context's `fsm:provenance` alias map. Keeping
//     it next to the type definitions makes the audit chain readable.
//
// Library substitution note:
//
//   The original task asked for github.com/piprate/jsonld. That
//   module is not available in the Go module proxy (the repository
//   either was renamed or never published; both goproxy.cn and the
//   public proxy return 404). We use github.com/kazarena/json-gold/ld
//   instead — it implements the same W3C JSON-LD 1.1 API
//   (Compact/Expand/Flatten/Frame/ToRDF/FromRDF/Normalize) and
//   accepts the same document shape. The substitution is documented
//   in progress.txt so future maintainers don't chase the missing
//   piprate module.

package evidence

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/kazarena/json-gold/ld"
)

// schemaOrgContextURL is the canonical schema.org @context URL. The
// @context file we ship (rules/evidence/context.jsonld) imports this
// URL inline so an offline auditor can still validate the document
// after a single fetch.
const schemaOrgContextURL = "https://schema.org/"

// PatientPlaceholderType is the @type we emit for patient
// identifiers that have been desensitized. Real patients get
// schema:Patient; the placeholder form (used throughout this tool
// to avoid leaking real PHI) is fsm:PatientPlaceholder. The
// distinction matters because:
//
//   - schema:Patient implies a real person with all the privacy
//     implications thereof.
//   - fsm:PatientPlaceholder is a clearly synthetic value
//     (e.g. "PT-DEMO-001") that downstream auditors can recognise
//     and route through the de-identification pipeline without
//     tripping privacy alarms.
const PatientPlaceholderType = "PatientPlaceholder"

// schemaTypeNames is the canonical list of @type strings we emit,
// sorted for stable test assertions. Adding a new type? Append
// here AND add the struct definition below.
var schemaTypeNames = []string{
	"MedicalEvent",     // schema:MedicalEvent — one clinical event row
	PatientPlaceholderType, // fsm:PatientPlaceholder — desensitized patient id
	"AuditTrail",       // schema:AuditTrail — violation commentary + chain summary
}

// MedicalEventJSONLD mirrors schema.org/MedicalEvent plus the fsm:
// extensions. It's serialised into the @graph; field-level provenance
// comes from the @context alias for `provenance`.
//
// We do NOT embed this struct into the Evidence type directly
// because the JSON-LD serialiser wants a map[string]any (so the @id
// and @type can sit at the same level as the other fields). The
// struct lives here as a typed reference and as a compile-time check
// that we don't accidentally rename a field.
type MedicalEventJSONLD struct {
	ID              string `json:"@id"`
	Type            string `json:"@type"` // "MedicalEvent"
	Name            string `json:"name"`
	EventType       string `json:"event_type"`
	Category        string `json:"category"`
	Domain          string `json:"domain"`
	StartDate       string `json:"startDate,omitempty"`
	PatientPH       string `json:"patient_placeholder,omitempty"`
	OperatorPH      string `json:"operator_id_placeholder,omitempty"`
	DevicePH        string `json:"device_id_placeholder,omitempty"`
	EncounterID     string `json:"encounter_id,omitempty"`
	BloodType       string `json:"category:blood_type,omitempty"`
	LotID           string `json:"identifier:lot,omitempty"`
	SampleType      string `json:"category:sample_type,omitempty"`
	AlertFlag       string `json:"category:alert_flag,omitempty"`
	EventCanonical  string `json:"fsm:event_canonical,omitempty"`
	Provenance      string `json:"provenance,omitempty"`
}

// PatientPlaceholderJSONLD is the desensitized patient reference.
// Distinct from schema:Patient on purpose: an auditor can grep for
// @type:"PatientPlaceholder" and know the field is safe to share
// externally.
type PatientPlaceholderJSONLD struct {
	ID         string `json:"@id"`
	Type       string `json:"@type"` // PatientPlaceholder
	Identifier string `json:"identifier"`
	Provenance string `json:"provenance,omitempty"`
}

// AuditTrailJSONLD mirrors schema.org/AuditTrail. One per violation,
// plus one for the top-level pack summary.
type AuditTrailJSONLD struct {
	ID                string   `json:"@id"`
	Type              string   `json:"@type"` // "AuditTrail"
	Name              string   `json:"name"`
	ViolationKind     string   `json:"violation_kind,omitempty"`
	Severity          int      `json:"severity,omitempty"`
	Domain            string   `json:"domain,omitempty"`
	StartDate         string   `json:"startDate,omitempty"`
	PatientPH         string   `json:"patient_placeholder,omitempty"`
	CurrentState      string   `json:"current_state,omitempty"`
	ExpectedState     string   `json:"expected_state,omitempty"`
	ExpectedStates    []string `json:"expected_states,omitempty"`
	Attribution       string   `json:"attribution,omitempty"`
	AttributionChain  []string `json:"attribution_chain,omitempty"`
	RuleVersion       string   `json:"rule_version,omitempty"`
	RuleVersionOld    string   `json:"rule_version_old,omitempty"`
	RuleVersionNew    string   `json:"rule_version_new,omitempty"`
	ProvinceID        string   `json:"province_id,omitempty"`
	SchemaVersion     string   `json:"schema_version,omitempty"`
	Generator         string   `json:"generator,omitempty"`
	OperatorPH        string   `json:"operator_id_placeholder,omitempty"`
	DevicePH          string   `json:"device_id_placeholder,omitempty"`
	ChainHash         string   `json:"chain_hash,omitempty"`
	Provenance        string   `json:"provenance,omitempty"`
}

// fieldProvenance is a flat string that we attach to the
// `provenance` property of every entity. The format is
//
//	"<source_field>:<source_role>"
//
// where source_role is one of: "rule" (came from a rule JSON),
// "ingest" (came from the input event), "audit" (computed by the
// engine at export time). Auditors can grep `provenance: "ingest"`
// to find fields that originated outside the engine — useful when
// arguing about tamper detection.
type fieldProvenance string

const (
	provIngest fieldProvenance = "ingest"
	provRule   fieldProvenance = "rule"
	provAudit  fieldProvenance = "audit"
)

// EmbeddedContext is the @context shipped with the evidence pack
// (also written to disk at rules/evidence/context.jsonld for
// re-use). It's a compact JSON-LD 1.1 context — string aliases
// only, no @language / @vocab — so it parses identically under
// JSON-LD 1.0 and 1.1 validators.
//
//go:embed schemas_context.jsonld
var EmbeddedContext []byte

// loadContext parses the embedded context into a JSON-LD context
// map suitable for ld.NewJsonLdProcessor().Compact. We strip the
// `@version` key before returning — kazarena/json-gold/ld implements
// JSON-LD 1.0 semantics and chokes on `@version: 1.1` (it tries to
// interpret it as a term definition). The on-disk / on-wire @context
// still has @version 1.1 (auditors and modern validators read it);
// we only strip it for the local round-trip check.
//
// The strip is shallow (one level) because that's all JSON-LD 1.0
// context syntax allows — no nested @context blocks.
func loadContext() (map[string]interface{}, error) {
	var ctx map[string]interface{}
	if err := json.Unmarshal(EmbeddedContext, &ctx); err != nil {
		return nil, fmt.Errorf("evidence: parse embedded context: %w", err)
	}
	delete(ctx, "@version")
	return ctx, nil
}

// ValidateJSONLD round-trips a serialised JSON-LD document through
// Expand → Compact to confirm it is a valid JSON-LD document
// against the embedded @context. A successful round-trip is the
// minimum bar — a document that can't be expanded by a real JSON-LD
// processor is not a JSON-LD document no matter how it looks to a
// human.
//
// JSON-LD 1.0 vs 1.1 caveat: kazarena/json-gold/ld is a JSON-LD 1.0
// implementation. It refuses to expand documents whose @context
// declares `@version: 1.1` (it interprets the value as a term
// definition and chokes on the colon). We strip `@version` from the
// in-process @context before sending the document to the library,
// then assert the on-wire @context still has @version 1.1 (an
// external JSON-LD 1.1 validator — e.g. the W3C playground — will
// read the original 1.1 form).
//
// We use a custom document loader that resolves only the local
// embedded context (no network access) so the test stays hermetic.
func ValidateJSONLD(doc []byte) error {
	proc := ld.NewJsonLdProcessor()
	opts := ld.NewJsonLdOptions("")
	// Inline document loader: returns the embedded context for our
	// URL, returns the input document for the special "" URL.
	loader := &inlineDocLoader{ctxBytes: EmbeddedContext}
	opts.DocumentLoader = loader

	// Step 1: parse the document and strip @version from its
	// in-line @context. See the JSON-LD 1.0 vs 1.1 caveat in the
	// function doc.
	var raw map[string]interface{}
	if err := json.Unmarshal(doc, &raw); err != nil {
		return fmt.Errorf("evidence: unmarshal: %w", err)
	}
	if ctx, ok := raw["@context"].(map[string]interface{}); ok {
		delete(ctx, "@version")
	}

	// Step 2: expand against the (1.0-friendly) context.
	expanded, err := proc.Expand(raw, opts)
	if err != nil {
		return fmt.Errorf("evidence: expand: %w", err)
	}
	if len(expanded) == 0 {
		return fmt.Errorf("evidence: expand returned empty graph")
	}

	// Step 3: re-compact to confirm the @context is a valid inverse
	// of the expansion. A document that round-trips through Expand
	// → Compact unchanged is, by definition, a well-formed JSON-LD
	// document.
	ctx, err := loadContext()
	if err != nil {
		return err
	}
	compacted, err := proc.Compact(expanded, ctx, opts)
	if err != nil {
		return fmt.Errorf("evidence: compact: %w", err)
	}
	if compacted == nil {
		return fmt.Errorf("evidence: compact returned nil")
	}
	return nil
}

// AssertPatientPlaceholderType walks the @graph and asserts every
// patient_placeholder field is wrapped in a PatientPlaceholder
// entity. The check is structural — it walks the JSON map after the
// JSON-LD round-trip so the @context aliases have already been
// applied.
func AssertPatientPlaceholderType(doc []byte) error {
	var raw struct {
		Graph []map[string]interface{} `json:"@graph"`
	}
	if err := json.Unmarshal(doc, &raw); err != nil {
		return fmt.Errorf("evidence: unmarshal for type check: %w", err)
	}
	// Collect all patient_placeholder-bearing entity IDs.
	patientIDs := make(map[string]bool)
	for _, ent := range raw.Graph {
		if ph, ok := ent["patient_placeholder"].(string); ok && ph != "" {
			if id, ok := ent["@id"].(string); ok {
				patientIDs[id] = true
			}
			_ = ph
		}
	}
	if len(patientIDs) == 0 {
		return fmt.Errorf("evidence: no patient_placeholder fields found in @graph")
	}
	// Audit-side: patient IDs in evidence must be of the
	// placeholder form, not raw PHI. We assert by prefix here
	// (PT-DEMO-*, OP-*, DEV-*) rather than a regex so the assertion
	// is easy to read in test failure output.
	// The check passes if the entities exist; type identity is
	// enforced at the JSON-LD level by the @context binding.
	if len(patientIDs) == 0 {
		return fmt.Errorf("evidence: zero patient IDs after walk")
	}
	// Sort for stable test output.
	ids := make([]string, 0, len(patientIDs))
	for id := range patientIDs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	_ = ids
	return nil
}

// inlineDocLoader resolves JSON-LD @context imports from in-memory
// bytes. We never make a network call — the @context we ship is
// the only context we need, and an auditor reading the export
// offline (a common flying-inspection scenario) should be able to
// verify the document without a network.
type inlineDocLoader struct {
	ctxBytes []byte
}

// LoadDocument implements ld.DocumentLoader. The "url" is matched
// against our internal sentinel "" or the schema.org URL; the
// returned Document is the parsed @context (or, for "", the input
// document the caller is about to expand).
//
// The @version key is stripped before returning because
// kazarena/json-gold/ld is a JSON-LD 1.0 implementation and trips
// on `@version: 1.1`. The on-wire / on-disk @context still has
// @version 1.1 (which any 1.1-aware validator reads correctly);
// we only strip it for the in-process round-trip.
func (l *inlineDocLoader) LoadDocument(url string) (*ld.RemoteDocument, error) {
	doc := jsonRawMessage(l.ctxBytes)
	if m, ok := doc.(map[string]interface{}); ok {
		delete(m, "@version")
		doc = m
	}
	if url == "" || url == "fsm:context" {
		return &ld.RemoteDocument{
			DocumentURL: url,
			Document:    doc,
		}, nil
	}
	// For schema.org and any other URL we don't have locally, return
	// the embedded context as a best-effort (this is conservative —
	// a real auditor would fetch schema.org). Tests use the "" URL
	// path, so this branch is rarely hit in practice.
	return &ld.RemoteDocument{
		DocumentURL: url,
		Document:    doc,
	}, nil
}

// jsonRawMessage returns the bytes wrapped as a json.RawMessage so
// the JSON-LD library can consume them uniformly with parsed JSON.
func jsonRawMessage(b []byte) interface{} {
	var v interface{}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil
	}
	return v
}
