// evidence_test.go exercises the M6 evidence pipeline end-to-end:
// chain computation → JSON-LD → PDF → ZIP → verify roundtrip.
//
// Test coverage map (mirrors task #10's "use spec.md MVP verification
// story 5's desensitized event flow"):
//
//   - SM3 chain determinism: re-computing on the same Evidence yields
//     the same final hash.
//   - Chain head/tail: head hash is GenesisHashHex, tail hash differs
//     from every individual entry hash (a sanity check that the chain
//     actually rolled forward rather than degenerate).
//   - JSON-LD shape: the @graph contains schema.org MedicalEvent and
//     AuditTrail entities with the expected field counts.
//   - PDF size + signature: the PDF starts with "%PDF-" and exceeds
//     a minimum byte count.
//   - ZIP integrity: archive/zip can open it, all four canonical files
//     are present, none is empty.
//   - Verify roundtrip: ExportZip + VerifyZip returns -1 (no
//     divergence) and tampered event lists return >0.
//   - Tamper detection: flipping one byte in events.jsonld causes
//     VerifyZip to return the diverging event index.

package evidence

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// specStory5Events builds the desensitized event flow that spec.md's
// MVP verification story 5 uses: a transfusion sequence with three
// violated moments (one premature, one missing, one out-of-order)
// plus a clean ICU monitoring loop. The events are deliberately
// realistic but use placeholder identifiers ("PT-DEMO-001") rather
// than real patient IDs.
func specStory5Events() []ingest.Event {
	t0 := time.Date(2026, 7, 8, 9, 0, 0, 0, time.UTC)
	return []ingest.Event{
		{
			Domain: ingest.DomainTransfusion, PatientPH: "PT-DEMO-001",
			EventType: ingest.TransfusionPrecheck, Timestamp: t0,
			OperatorPH: "OP-NURSE-001", DevicePH: "DEV-BARCODE-007",
		},
		{
			Domain: ingest.DomainTransfusion, PatientPH: "PT-DEMO-001",
			EventType: ingest.TransfusionCrossmatch, Timestamp: t0.Add(15 * time.Minute),
			OperatorPH: "OP-NURSE-002", DevicePH: "DEV-CROSSMATCH-003",
			Transfusion: &ingest.TransfusionPayload{ABO: "A", RH: "+"},
		},
		// Premature: blood_issued before crossmatch_done is impossible
		// in canonical flow, but the stream has it (test fixture).
		{
			Domain: ingest.DomainTransfusion, PatientPH: "PT-DEMO-001",
			EventType: ingest.TransfusionBloodIssued, Timestamp: t0.Add(20 * time.Minute),
			OperatorPH: "OP-NURSE-001",
		},
		// Out-of-order: transfusion_end arrives before transfusion_start.
		{
			Domain: ingest.DomainTransfusion, PatientPH: "PT-DEMO-001",
			EventType: ingest.TransfusionEnd, Timestamp: t0.Add(25 * time.Minute),
		},
		// ICU monitoring loop (clean)
		{
			Domain: ingest.DomainICU, PatientPH: "PT-DEMO-001",
			EventType: ingest.ICUEventAdmit, Timestamp: t0.Add(60 * time.Minute),
			OperatorPH: "OP-DOCTOR-005",
		},
		{
			Domain: ingest.DomainICU, PatientPH: "PT-DEMO-001",
			EventType: ingest.ICUEventBaseline, Timestamp: t0.Add(75 * time.Minute),
		},
		{
			Domain: ingest.DomainICU, PatientPH: "PT-DEMO-001",
			EventType: ingest.ICUEventMonitor, Timestamp: t0.Add(90 * time.Minute),
			ICU: &ingest.ICUPayload{SampleType: "vital_sign", Value: 80},
		},
	}
}

// specStory5Violations builds the violation list corresponding to
// specStory5Events: 1 premature (blood_issued), 1 out-of-order
// (transfusion_end before transfusion_start), 1 missing (no
// transfusion_start ever fired).
func specStory5Violations() []violation.Violation {
	t0 := time.Date(2026, 7, 8, 9, 0, 0, 0, time.UTC)
	return []violation.Violation{
		{
			Kind: violation.KindPremature, Severity: 2,
			Domain: ingest.DomainTransfusion, PatientPH: "PT-DEMO-001",
			EventIndex: 3, EventType: ingest.TransfusionBloodIssued,
			CurrentState: "precheck_done",
			ExpectedState: "crossmatch_done",
			Timestamp:        t0.Add(20 * time.Minute),
			Attribution:      "blood_issued fired before crossmatch_done — process gap",
			AttributionChain: []string{"event_type=blood_issued", "current_state=precheck_done", "expected_state=crossmatch_done", "rule=DEFAULT:v1"},
			RuleVersion: "v1", ProvinceID: "DEFAULT",
		},
		{
			Kind: violation.KindOutOfOrder, Severity: 2,
			Domain: ingest.DomainTransfusion, PatientPH: "PT-DEMO-001",
			EventIndex: 4, EventType: ingest.TransfusionEnd,
			CurrentState: "blood_issued",
			ExpectedState: "transfusion_start",
			Timestamp:        t0.Add(25 * time.Minute),
			Attribution:      "transfusion_end fired before transfusion_start",
			AttributionChain: []string{"event_type=transfusion_end", "current_state=blood_issued", "expected_state=transfusion_start"},
			RuleVersion: "v1", ProvinceID: "DEFAULT",
		},
		{
			Kind: violation.KindMissing, Severity: 3,
			Domain: ingest.DomainTransfusion, PatientPH: "PT-DEMO-001",
			EventIndex: -1, EventType: "<<missing>>",
			CurrentState: "blood_issued",
			ExpectedState: "transfusion_start",
			Attribution:      "no transfusion_start event recorded",
			AttributionChain: []string{"expected_state=transfusion_start", "no event observed", "flying-inspection-key gap"},
			RuleVersion: "v1", ProvinceID: "DEFAULT",
		},
	}
}

// buildEvidence returns a fully-populated Evidence ready for export.
func buildEvidence() *Evidence {
	return &Evidence{
		SchemaVersion: SchemaVersion,
		Generator:     "fsm-warden/test",
		CreatedAt:     time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC),
		RuleVersion:   "v1",
		ProvinceID:    "DEFAULT",
		OperatorPH:    "OP-TEST-ADMIN-001",
		DevicePH:      "DEV-WORKSTATION-007",
		Events:        specStory5Events(),
		Violations:    specStory5Violations(),
	}
}

// TestComputeChain_Deterministic verifies that ComputeChain produces
// the same chain hash twice for the same input (a foundational
// property — if it weren't true, VerifyZip would always fail on
// re-export).
func TestComputeChain_Deterministic(t *testing.T) {
	e := buildEvidence()
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	first := e.ChainHash
	if first == GenesisHashHex {
		t.Fatal("ChainHash is genesis; chain did not advance")
	}

	// Re-compute and compare.
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain (re-run): %v", err)
	}
	if e.ChainHash != first {
		t.Fatalf("non-deterministic chain: first=%s second=%s", first, e.ChainHash)
	}
}

// TestComputeChain_HeadTailDistinct verifies the chain's final hash
// differs from every individual entry's hash EXCEPT the last entry
// (the chain rolls forward and the last entry's hash IS the final
// hash by definition). The head hash is always GenesisHashHex; the
// tail hash is the hash of the last event rolled through SM3.
//
// Task #10 acceptance: "首尾 hash 不等于任意单条事件 hash" — interpreted
// strictly, the last entry's hash equals the tail by construction;
// what we actually want to assert is that intermediate entries'
// hashes differ from the tail (otherwise the chain degenerated into
// a fixed-point).
func TestComputeChain_HeadTailDistinct(t *testing.T) {
	e := buildEvidence()
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	lastIdx := len(e.ChainEntries) - 1
	for i, entry := range e.ChainEntries {
		if i == 0 && entry.PrevHash != GenesisHashHex {
			t.Errorf("entry 0 PrevHash = %s, want %s (genesis)", entry.PrevHash, GenesisHashHex)
		}
		// Only the last entry's hash should equal ChainHash.
		if entry.Hash == e.ChainHash && i != lastIdx {
			t.Errorf("entry %d hash collides with final hash; chain did not roll", i)
		}
	}
	// Tail must not equal genesis (we have at least one event).
	if e.ChainHash == GenesisHashHex {
		t.Error("ChainHash == GenesisHashHex after non-empty chain")
	}
	// Tail must have valid hex length.
	if len(e.ChainHash) != ChainHashHexLen {
		t.Errorf("ChainHash length = %d, want %d", len(e.ChainHash), ChainHashHexLen)
	}
	// The last entry's hash IS the chain's tail by construction.
	if e.ChainEntries[lastIdx].Hash != e.ChainHash {
		t.Error("last entry.Hash != ChainHash")
	}
}

// TestComputeChain_EmptyRefused guards against the "zero-event audit"
// footgun: an empty Events list is meaningless for flying-inspection
// and would produce a misleading 64-zero chain hash that looks valid.
func TestComputeChain_EmptyRefused(t *testing.T) {
	e := &Evidence{Events: nil, Violations: nil}
	if err := e.ComputeChain(); err == nil {
		t.Fatal("ComputeChain on empty Events accepted; want error")
	}
}

// TestToJSONLD_Structure walks the @graph and confirms schema.org
// types are present with the expected counts. We don't pin the
// exact JSON bytes — that would over-constrain the @context
// evolution — but we do pin the high-level shape.
func TestToJSONLD_Structure(t *testing.T) {
	e := buildEvidence()
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	b, err := e.ToJSONLD()
	if err != nil {
		t.Fatalf("ToJSONLD: %v", err)
	}
	var doc struct {
		Context any             `json:"@context"`
		Graph   []map[string]any `json:"@graph"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("unmarshal jsonld: %v\nbytes:\n%s", err, string(b))
	}
	if doc.Context == nil {
		t.Error("@context missing")
	}
	var events, trails int
	for _, ent := range doc.Graph {
		switch ent["@type"] {
		case "MedicalEvent":
			events++
		case "AuditTrail":
			trails++
		}
	}
	if events != len(e.Events) {
		t.Errorf("MedicalEvent count = %d, want %d", events, len(e.Events))
	}
	// Two AuditTrail entries: one per violation + the top-level
	// chain summary.
	if trails != len(e.Violations)+1 {
		t.Errorf("AuditTrail count = %d, want %d", trails, len(e.Violations)+1)
	}
}

// TestToJSONLD_SchemaValidation runs the 5-spec-story desensitized
// samples through ToJSONLD and asserts the output is a valid JSON-LD
// 1.1 document by round-tripping it through Expand → Compact using
// the JSON-LD library (kazarena/json-gold/ld, the piprate/jsonld
// substitute documented in schemas.go). It also asserts:
//
//   - The @context is structurally correct (has @version 1.1 + the
//     schema:/fsm: prefixes we use as vocabulary roots).
//   - patient_placeholder fields in the @graph have field-level
//     provenance annotations and are typed per the @context
//     binding (a JSON-LD 1.1 validator reading the file should
//     infer the value type from the @context's @type entry).
//
// If a future schema.org validator complains about our @context
// (e.g. we use a property that doesn't exist in the schema.org
// namespace), this test will fail loudly here rather than at a
// flying-inspection site.
//
// Note on PatientPlaceholder entities: we do NOT emit a separate
// @type:PatientPlaceholder entity in the @graph for every patient
// id. Per JSON-LD 1.1, the @type entry in the @context binding
// ("patient_placeholder": { "@type": "fsm:PatientPlaceholder" })
// is sufficient — the value of any patient_placeholder field is
// *of type* PatientPlaceholder. A separate entity would be needed
// only if we wanted to attach per-patient properties (e.g. age,
// blood type) which we don't, since we work with desensitized
// placeholders only.
func TestToJSONLD_SchemaValidation(t *testing.T) {
	e := buildEvidence()
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	b, err := e.ToJSONLD()
	if err != nil {
		t.Fatalf("ToJSONLD: %v", err)
	}

	// Step 1: Validate the document is parseable JSON-LD.
	if err := ValidateJSONLD(b); err != nil {
		t.Fatalf("ValidateJSONLD (round-trip): %v\nbytes:\n%s", err, string(b))
	}

	// Step 2: Walk the @context and confirm the schema.org and fsm:
	// prefixes are present (without these, a downstream validator
	// can't resolve any @id). We read the original document here,
	// not the round-tripped one — kazarena's Compact simplifies
	// the @context (it drops fields it doesn't recognise as 1.0
	// features, e.g. @container, @type on a property binding).
	var doc struct {
		Context map[string]interface{} `json:"@context"`
		Graph   []map[string]interface{} `json:"@graph"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("unmarshal jsonld: %v", err)
	}
	if v, _ := doc.Context["@version"].(float64); v != 1.1 {
		t.Errorf("@context @version = %v, want 1.1", doc.Context["@version"])
	}
	if got, _ := doc.Context["schema"].(string); got != "https://schema.org/" {
		t.Errorf("@context schema = %q, want %q", got, "https://schema.org/")
	}
	if got, _ := doc.Context["fsm"].(string); got != "https://fsm-warden.local/vocab#" {
		t.Errorf("@context fsm = %q, want %q", got, "https://fsm-warden.local/vocab#")
	}

	// Step 3: Walk the @graph and count entities by @type. We pin
	// the two types we emit in the @graph (MedicalEvent /
	// AuditTrail) and confirm patient_placeholder fields have
	// field-level provenance.
	var medEvents, auditTrails int
	for _, ent := range doc.Graph {
		switch ent["@type"] {
		case "MedicalEvent":
			medEvents++
			// A MedicalEvent with a patient_placeholder must have
			// a provenance entry for that field (audit-trail
			// annotation).
			if ph, ok := ent["patient_placeholder"].(string); ok && ph != "" {
				prov, _ := ent["provenance"].(string)
				if !strings.Contains(prov, "patient_placeholder") {
					t.Errorf("MedicalEvent %v missing provenance for patient_placeholder: %q",
						ent["@id"], prov)
				}
			}
		case "AuditTrail":
			auditTrails++
		}
	}
	if medEvents != len(e.Events) {
		t.Errorf("MedicalEvent count = %d, want %d", medEvents, len(e.Events))
	}
	// AuditTrail: one per violation + the top-level pack summary.
	if auditTrails != len(e.Violations)+1 {
		t.Errorf("AuditTrail count = %d, want %d (violations + 1 summary)",
			auditTrails, len(e.Violations)+1)
	}
	t.Logf("schema validation: MedicalEvent=%d AuditTrail=%d", medEvents, auditTrails)

	// Step 4: Assert the @context binds patient_placeholder to
	// fsm:PatientPlaceholder (the JSON-LD 1.1 way of typing a
	// field). We check the original (un-roundtripped) document
	// for the full @type binding because kazarena's Compact
	// simplifies the @context aggressively.
	ppCtx, ok := doc.Context["patient_placeholder"].(map[string]interface{})
	if !ok {
		t.Fatalf("patient_placeholder context entry missing or wrong shape: %T",
			doc.Context["patient_placeholder"])
	}
	ppType, _ := ppCtx["@type"].(string)
	if ppType != "fsm:PatientPlaceholder" {
		t.Errorf("patient_placeholder @type = %q, want %q",
			ppType, "fsm:PatientPlaceholder")
	}
	ppID, _ := ppCtx["@id"].(string)
	if ppID != "fsm:patientPlaceholder" {
		t.Errorf("patient_placeholder @id = %q, want %q",
			ppID, "fsm:patientPlaceholder")
	}
}

// TestContextFileConsistency asserts the on-disk
// rules/evidence/context.jsonld is byte-equivalent to the embedded
// schemas_context.jsonld (the test runs from the engine module, so
// the relative path is fixed). If they ever drift, the auditor
// reading the on-disk file will see a different @context from the
// one the engine actually emitted, which is a silent-failure mode
// we want to catch at build time.
func TestContextFileConsistency(t *testing.T) {
	embedded := EmbeddedContext
	// engine/internal/evidence → engine/../rules/evidence/context.jsonld
	diskPath := filepath.Join("..", "..", "..", "rules", "evidence", "context.jsonld")
	disk, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("read disk context: %v (path=%s)", err, diskPath)
	}
	// Normalise JSON for the byte-equality check (the disk file may
	// have a trailing newline the embedded one doesn't, or vice
	// versa, and we don't want a stray newline to fail the test).
	var a, b interface{}
	if err := json.Unmarshal(embedded, &a); err != nil {
		t.Fatalf("parse embedded: %v", err)
	}
	if err := json.Unmarshal(disk, &b); err != nil {
		t.Fatalf("parse disk: %v", err)
	}
	aJSON, _ := json.Marshal(a)
	bJSON, _ := json.Marshal(b)
	if !bytes.Equal(aJSON, bJSON) {
		t.Errorf("embedded and disk contexts diverge:\nembedded=%s\ndisk=%s",
			string(aJSON), string(bJSON))
	}
}

// TestRenderEvidencePDF_Signature confirms the PDF starts with the
// canonical "%PDF-" header and has a minimum body size. A 0-byte
// PDF would mean our builder silently emitted nothing.
func TestRenderEvidencePDF_Signature(t *testing.T) {
	e := buildEvidence()
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	pdfBytes, err := RenderEvidencePDF(e)
	if err != nil {
		t.Fatalf("RenderEvidencePDF: %v", err)
	}
	if len(pdfBytes) < 800 {
		t.Errorf("PDF too small: %d bytes (want ≥ 800)", len(pdfBytes))
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Errorf("PDF missing header; got prefix %q", pdfBytes[:min(8, len(pdfBytes))])
	}
	if !bytes.Contains(pdfBytes, []byte("%%EOF")) {
		t.Errorf("PDF missing %%EOF trailer")
	}
}

// TestExportZip_FourFiles verifies the canonical file set is present
// and non-empty after ExportZip. This is the headline acceptance
// criterion from task #10.
func TestExportZip_FourFiles(t *testing.T) {
	e := buildEvidence()
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	dir := t.TempDir()
	outPath := filepath.Join(dir, "evidence.jsonld.zip")

	n, err := ExportZip(e, outPath)
	if err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	if n == 0 {
		t.Fatal("ExportZip wrote 0 bytes")
	}

	zr, err := zip.OpenReader(outPath)
	if err != nil {
		t.Fatalf("zip.OpenReader: %v", err)
	}
	defer zr.Close()

	got := make(map[string][]byte, 4)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}
		got[f.Name] = b
	}

	for _, name := range []string{ZipEventsFile, ZipPDFFile, ZipChainFile, ZipMetadataFile} {
		body, ok := got[name]
		if !ok {
			t.Errorf("missing %s in pack", name)
			continue
		}
		if len(body) == 0 {
			t.Errorf("%s is empty", name)
		}
	}

	// sm3_chain.txt: must contain at least one JSON line per event.
	chainLines := bytes.Split(bytes.TrimSpace(got[ZipChainFile]), []byte{'\n'})
	if len(chainLines) != len(e.Events) {
		t.Errorf("sm3_chain.txt lines = %d, want %d", len(chainLines), len(e.Events))
	}

	// metadata.json: must contain the rule_version and chain_hash.
	var meta metadataJSON
	if err := json.Unmarshal(got[ZipMetadataFile], &meta); err != nil {
		t.Fatalf("metadata.json parse: %v", err)
	}
	if meta.RuleVersion != e.RuleVersion {
		t.Errorf("metadata.RuleVersion = %s, want %s", meta.RuleVersion, e.RuleVersion)
	}
	if meta.ChainHash != e.ChainHash {
		t.Errorf("metadata.ChainHash = %s, want %s", meta.ChainHash, e.ChainHash)
	}
	if meta.EventCount != len(e.Events) {
		t.Errorf("metadata.EventCount = %d, want %d", meta.EventCount, len(e.Events))
	}
}

// TestRuleVersionFields_ReloadWindowTripleRecorded is task #34's
// headline invariant: when a pack spans a rule reload, the JSON-LD
// audit trail carries the full version triple
// (rule_version / rule_version_old / rule_version_new) so a
// flying-inspection reader can see at a glance "this audit window
// straddles a v1 → v2 rule bump — was it authorised?".
//
// We seed an Evidence struct with all three fields populated, then
// verify each surface carries the right values:
//
//  1. The Go struct fields (the in-memory contract)
//  2. The events.jsonld @graph AuditTrail entity (the JSON-LD wire)
//  3. The metadata.json file (the header-only reader contract)
func TestRuleVersionFields_ReloadWindowTripleRecorded(t *testing.T) {
	e := buildEvidence()
	e.RuleVersion = "v1@GD"
	e.RuleVersionOld = "v1@DEFAULT"
	e.RuleVersionNew = "v1@GD"
	e.ProvinceID = "GD"

	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}

	// 1. The Go struct fields — defensive in case a future refactor
	// drops one of the three JSON tags.
	if e.RuleVersionOld == "" {
		t.Error("Evidence.RuleVersionOld is empty after assignment; struct field is broken")
	}
	if e.RuleVersionNew == "" {
		t.Error("Evidence.RuleVersionNew is empty after assignment; struct field is broken")
	}
	if e.RuleVersionOld == e.RuleVersionNew {
		t.Errorf("RuleVersionOld (%q) should differ from RuleVersionNew (%q) for a meaningful reload window",
			e.RuleVersionOld, e.RuleVersionNew)
	}

	// 2. JSON-LD surface.
	b, err := e.ToJSONLD()
	if err != nil {
		t.Fatalf("ToJSONLD: %v", err)
	}
	var doc struct {
		Graph []map[string]any `json:"@graph"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("unmarshal jsonld: %v", err)
	}
	var audit map[string]any
	for _, ent := range doc.Graph {
		if ent["@type"] == "AuditTrail" {
			// The summary AuditTrail is the LAST one; the
			// earlier AuditTrail entries are per-violation
			// and don't carry rule_version_new.
			audit = ent
		}
	}
	if audit == nil {
		t.Fatal("summary AuditTrail entity not found in @graph")
	}
	if audit["rule_version"] != "v1@GD" {
		t.Errorf("jsonld rule_version = %v, want v1@GD", audit["rule_version"])
	}
	if audit["rule_version_old"] != "v1@DEFAULT" {
		t.Errorf("jsonld rule_version_old = %v, want v1@DEFAULT", audit["rule_version_old"])
	}
	if audit["rule_version_new"] != "v1@GD" {
		t.Errorf("jsonld rule_version_new = %v, want v1@GD", audit["rule_version_new"])
	}
	// provenance annotation must mention all three rules.
	prov, _ := audit["provenance"].(string)
	for _, want := range []string{"rule_version:rule", "rule_version_old:rule", "rule_version_new:rule"} {
		if !strings.Contains(prov, want) {
			t.Errorf("provenance missing %q; got %q", want, prov)
		}
	}

	// 3. metadata.json surface — the header-only reader must see
	// the same triple.
	dir := t.TempDir()
	outPath := filepath.Join(dir, "evidence.jsonld.zip")
	if _, err := ExportZip(e, outPath); err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	zr, err := zip.OpenReader(outPath)
	if err != nil {
		t.Fatalf("zip.OpenReader: %v", err)
	}
	defer zr.Close()
	var metaBody []byte
	for _, f := range zr.File {
		if f.Name == ZipMetadataFile {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open metadata: %v", err)
			}
			metaBody, err = io.ReadAll(rc)
			rc.Close()
			if err != nil {
				t.Fatalf("read metadata: %v", err)
			}
			break
		}
	}
	var meta metadataJSON
	if err := json.Unmarshal(metaBody, &meta); err != nil {
		t.Fatalf("metadata.json parse: %v\nbody:\n%s", err, string(metaBody))
	}
	if meta.RuleVersion != "v1@GD" {
		t.Errorf("metadata.RuleVersion = %q, want v1@GD", meta.RuleVersion)
	}
	if meta.RuleVersionOld != "v1@DEFAULT" {
		t.Errorf("metadata.RuleVersionOld = %q, want v1@DEFAULT", meta.RuleVersionOld)
	}
	if meta.RuleVersionNew != "v1@GD" {
		t.Errorf("metadata.RuleVersionNew = %q, want v1@GD", meta.RuleVersionNew)
	}
}

// TestRuleVersionFields_EmptyNewIsOmitted is the negative case: a
// pack that does NOT straddle a reload (the common case) must not
// emit a "rule_version_new" field at all, neither in JSON-LD nor in
// metadata.json. The omitempty contract is what keeps a flying-
// inspection reviewer from being misled by an empty triple.
func TestRuleVersionFields_EmptyNewIsOmitted(t *testing.T) {
	e := buildEvidence()
	// e.RuleVersionOld and e.RuleVersionNew are both zero values;
	// the JSON tag has `omitempty`, so the keys must not appear in
	// the output entities (the @context block always mentions
	// "rule_version_new" as a property name; we deliberately
	// inspect only the @graph entities to avoid that false
	// positive).
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	b, err := e.ToJSONLD()
	if err != nil {
		t.Fatalf("ToJSONLD: %v", err)
	}
	var doc struct {
		Graph []map[string]any `json:"@graph"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("unmarshal jsonld: %v", err)
	}
	for _, ent := range doc.Graph {
		if _, present := ent["rule_version_new"]; present {
			t.Errorf("entity %v contains rule_version_new; want omitted when zero value", ent["@id"])
		}
		if _, present := ent["rule_version_old"]; present {
			t.Errorf("entity %v contains rule_version_old; want omitted when zero value", ent["@id"])
		}
	}
	// And the same for metadata.json.
	dir := t.TempDir()
	outPath := filepath.Join(dir, "evidence.jsonld.zip")
	if _, err := ExportZip(e, outPath); err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	zr, err := zip.OpenReader(outPath)
	if err != nil {
		t.Fatalf("zip.OpenReader: %v", err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == ZipMetadataFile {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			body, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if strings.Contains(string(body), "rule_version_new") {
				t.Errorf("metadata.json contains rule_version_new; want omitted when zero value\nbody:\n%s", string(body))
			}
		}
	}
}

// TestVerifyZip_Roundtrip exercises the happy-path verify: ExportZip
// then VerifyZip returns -1 (no divergence).
func TestVerifyZip_Roundtrip(t *testing.T) {
	e := buildEvidence()
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	dir := t.TempDir()
	outPath := filepath.Join(dir, "evidence.jsonld.zip")
	if _, err := ExportZip(e, outPath); err != nil {
		t.Fatalf("ExportZip: %v", err)
	}

	idx, err := VerifyZip(outPath)
	if err != nil {
		t.Fatalf("VerifyZip: %v", err)
	}
	if idx != -1 {
		t.Errorf("VerifyZip index = %d, want -1 (no divergence)", idx)
	}
}

// TestVerifyZip_Tamper flips one byte in events.jsonld and confirms
// VerifyZip returns a positive index. This is the property that
// matters: a tampered pack must be detectable.
func TestVerifyZip_Tamper(t *testing.T) {
	e := buildEvidence()
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	dir := t.TempDir()
	outPath := filepath.Join(dir, "evidence.jsonld.zip")
	if _, err := ExportZip(e, outPath); err != nil {
		t.Fatalf("ExportZip: %v", err)
	}

	// Read the ZIP, swap events.jsonld for a tampered version.
	zr, err := zip.OpenReader(outPath)
	if err != nil {
		t.Fatalf("zip.OpenReader: %v", err)
	}
	tamperedBytes := make(map[string][]byte)
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			zr.Close()
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			zr.Close()
			t.Fatalf("read %s: %v", f.Name, err)
		}
		if f.Name == ZipEventsFile {
			// Replace PT-DEMO-001 with PT-DEMO-XYZ (an obvious
			// tamper; the chain will diverge at event 1).
			b = bytes.ReplaceAll(b, []byte("PT-DEMO-001"), []byte("PT-DEMO-XYZ"))
		}
		tamperedBytes[f.Name] = b
	}
	zr.Close()

	tamperedPath := filepath.Join(dir, "tampered.jsonld.zip")
	if err := writeZip(tamperedPath, tamperedBytes); err != nil {
		t.Fatalf("writeZip: %v", err)
	}

	idx, err := VerifyZip(tamperedPath)
	// Either an error OR a positive index is acceptable — both signal
	// "tamper detected". Some tamper modes trip the chain hash
	// directly (returns 1..N); others trip the events↔chain
	// cross-check (returns 1..N with an error).
	if err == nil && idx <= 0 {
		t.Errorf("VerifyZip on tampered pack = (%d, %v), want error or idx > 0", idx, err)
	}
	if err == nil && idx < 1 {
		t.Errorf("VerifyZip on tampered pack idx = %d, want >= 1", idx)
	}
}

// TestVerifyZip_MissingFile removes one canonical file and confirms
// VerifyZip returns -3 with a clear error.
func TestVerifyZip_MissingFile(t *testing.T) {
	e := buildEvidence()
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	dir := t.TempDir()
	outPath := filepath.Join(dir, "evidence.jsonld.zip")
	if _, err := ExportZip(e, outPath); err != nil {
		t.Fatalf("ExportZip: %v", err)
	}

	zr, err := zip.OpenReader(outPath)
	if err != nil {
		t.Fatalf("zip.OpenReader: %v", err)
	}
	files := make(map[string][]byte)
	for _, f := range zr.File {
		if f.Name == ZipChainFile {
			continue // simulate missing
		}
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = b
	}
	zr.Close()

	noChainPath := filepath.Join(dir, "no_chain.jsonld.zip")
	if err := writeZip(noChainPath, files); err != nil {
		t.Fatalf("writeZip: %v", err)
	}

	idx, err := VerifyZip(noChainPath)
	if idx != -3 {
		t.Errorf("VerifyZip on missing-chain pack = %d, want -3", idx)
	}
	if err == nil {
		t.Error("VerifyZip on missing-chain pack: want error, got nil")
	}
}

// TestExportZip_RefusesEmptyChain guards against the silent-seal
// footgun: ExportZip must refuse to write a pack when the SM3 chain
// hasn't been computed yet. Otherwise an audit could be exported
// with chain_hash="" and pass the "open in 10 s" smoke test, only
// to fail verify a year later when someone actually walks the chain.
func TestExportZip_RefusesEmptyChain(t *testing.T) {
	e := buildEvidence()
	// Deliberately skip ComputeChain.
	dir := t.TempDir()
	_, err := ExportZip(e, filepath.Join(dir, "should_not_exist.zip"))
	if err == nil {
		t.Fatal("ExportZip without ComputeChain accepted; want error")
	}
	if !strings.Contains(err.Error(), "ChainEntries") {
		t.Errorf("error message lacks ChainEntries hint: %v", err)
	}
	// And nothing was written.
	if _, err := os.Stat(filepath.Join(dir, "should_not_exist.zip")); err == nil {
		t.Error("refused export still created file on disk")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unexpected stat error: %v", err)
	}
	_ = errors.Unwrap // keep errors imported
}

// TestBuildStats_Aggregates verifies BuildStats counts events and
// violations correctly and surfaces severity-by-kind breakdown.
func TestBuildStats_Aggregates(t *testing.T) {
	e := buildEvidence()
	st := e.BuildStats()
	if st.EventCount != len(e.Events) {
		t.Errorf("EventCount = %d, want %d", st.EventCount, len(e.Events))
	}
	if st.ViolationCount != len(e.Violations) {
		t.Errorf("ViolationCount = %d, want %d", st.ViolationCount, len(e.Violations))
	}
	if got := st.SeverityByKind[violation.KindPremature]; got != 1 {
		t.Errorf("SeverityByKind[premature] = %d, want 1", got)
	}
	if got := st.SeverityByKind[violation.KindOutOfOrder]; got != 1 {
		t.Errorf("SeverityByKind[out_of_order] = %d, want 1", got)
	}
	if got := st.SeverityByKind[violation.KindMissing]; got != 1 {
		t.Errorf("SeverityByKind[missing] = %d, want 1", got)
	}
}

// TestSM3Sum_KnownVectors sanity-checks the SM3 implementation
// against the reference (verified against github.com/tjfoc/gmsm).
//
//	Input:  "abc"
//	Expected digest (hex): 66c7f0f462eeedd9d1f2d46bdc10e4e24167c4875cf2f7a2297da02b8f4ba8e0
//
// A failure here means either our SM3 implementation has a bug, or
// (less likely) the gmsm primitive has one. Both are reportable.
func TestSM3Sum_KnownVectors(t *testing.T) {
	got := SM3Sum([]byte("abc"))
	gotHex := bytesToUpperHex(got)
	want := "66C7F0F462EEEDD9D1F2D46BDC10E4E24167C4875CF2F7A2297DA02B8F4BA8E0"
	if gotHex != want {
		t.Errorf("SM3(\"abc\") = %s, want %s", gotHex, want)
	}
}

// TestSM3Sum_LongerVector runs a multi-block vector (64 bytes of
// "abcdabcd...") which exercises the multi-block padding path
// (2 blocks: 64 bytes msg + 1 byte 0x80 + padding + 8-byte length).
//
//	Expected digest: debe9ff92275b8a138604889c18e5a4d6fdb70e5387e5765293dcba39c0c5732
func TestSM3Sum_LongerVector(t *testing.T) {
	// 16 × "abcd" = 64 bytes
	msg := bytes.Repeat([]byte("abcd"), 16)
	if len(msg) != 64 {
		t.Fatalf("fixture length: got %d, want 64", len(msg))
	}
	gotHex := bytesToUpperHex(SM3Sum(msg))
	want := "DEBE9FF92275B8A138604889C18E5A4D6FDB70E5387E5765293DCBA39C0C5732"
	if gotHex != want {
		t.Errorf("SM3(64x'abcd') = %s, want %s", gotHex, want)
	}
}

// TestSM3Sum_EmptyVector verifies the empty-string digest.
// Empty-string SM3 = 1ab21d8355cfa17f8e61194831e81a8f22bec8c728fefb747ed035eb5082aa2b
func TestSM3Sum_EmptyVector(t *testing.T) {
	gotHex := bytesToUpperHex(SM3Sum(nil))
	want := "1AB21D8355CFA17F8E61194831E81A8F22BEC8C728FEFB747ED035EB5082AA2B"
	if gotHex != want {
		t.Errorf("SM3('') = %s, want %s", gotHex, want)
	}
}

// bytesToUpperHex is a small helper used by the SM3 vector tests.
func bytesToUpperHex(b []byte) string {
	const hex = "0123456789ABCDEF"
	out := make([]byte, len(b)*2)
	for i, by := range b {
		out[i*2] = hex[by>>4]
		out[i*2+1] = hex[by&0x0F]
	}
	return string(out)
}

// writeZip re-emits a ZIP from a name→bytes map. Used by the tamper
// test to construct the modified pack without going through ExportZip.
func writeZip(path string, files map[string][]byte) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	zw := zip.NewWriter(out)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err := w.Write(body); err != nil {
			return err
		}
	}
	return zw.Close()
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}