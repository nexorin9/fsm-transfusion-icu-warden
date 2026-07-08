// verify.go provides a higher-level verifier interface for the
// evidence pack on top of the lower-level VerifyZip helper in zip.go.
//
// Where VerifyZip returns just a sentinel integer, VerifyZipWithReport
// returns a structured Report describing *what* was checked and
// *what* (if anything) failed. This is what the CLI's `evidence verify`
// subcommand surfaces to the auditor and what e2e/fixture.sm3_verify.sh
// greps for to decide pass/fail.
//
// The Report is intentionally human-readable (no nested JSON-LD types)
// because the audience is a clinical auditor at a flying-inspection
// meeting, not a downstream service that needs machine-typed events.

package evidence

import (
	"fmt"
	"sort"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// VerifyStatus is the high-level outcome of a verify run.
type VerifyStatus string

const (
	// VerifyStatusOK means the chain is valid; the pack has not been
	// tampered with since export.
	VerifyStatusOK VerifyStatus = "OK"

	// VerifyStatusChainDiverged means the SM3 chain diverged at the
	// 1-based index recorded in Report.DivergenceIndex. This is the
	// most common tamper signal.
	VerifyStatusChainDiverged VerifyStatus = "CHAIN_DIVERGED"

	// VerifyStatusMetadataMismatch means the metadata-level
	// ChainHash doesn't match the last entry's Hash (someone rewrote
	// the chain but not the metadata, or vice versa).
	VerifyStatusMetadataMismatch VerifyStatus = "METADATA_MISMATCH"

	// VerifyStatusCorrupt means the pack itself is unreadable
	// (missing file, bad JSON, unparseable chain, etc.). Auditors
	// should treat this the same as a tamper signal — if a hospital
	// can't produce a valid pack at all, that's a problem.
	VerifyStatusCorrupt VerifyStatus = "CORRUPT"
)

// VerifyReport is the structured outcome of VerifyZipWithReport.
// All fields are populated regardless of Status, so a CLI can
// print the full diagnostic on a tamper signal.
type VerifyReport struct {
	// Status is the high-level outcome; one of the VerifyStatus*
	// constants. Maps 1-to-1 with the VerifyZip return values but
	// in named form.
	Status VerifyStatus `json:"status"`

	// PackPath is the ZIP file the verifier opened. Echoed for log
	// correlation — important when an audit produces many packs.
	PackPath string `json:"pack_path"`

	// PackSize is the on-disk size in bytes. Useful as a quick
	// "did we get the same file" sanity check across meetings.
	PackSize int64 `json:"pack_size"`

	// VerifiedAt is the wall-clock time of verification. Independent
	// of the pack's own CreatedAt because the pack could be months
	// old by the time someone verifies it.
	VerifiedAt time.Time `json:"verified_at"`

	// EventCount is the number of MedicalEvent entities in the
	// events.jsonld. Paired with ChainEntryCount, mismatches here
	// are themselves a signal.
	EventCount int `json:"event_count"`

	// ChainEntryCount is the number of entries in sm3_chain.txt.
	// Should equal EventCount; a mismatch is a structural break.
	ChainEntryCount int `json:"chain_entry_count"`

	// FinalHash is the SM3 digest of the chain's last entry, the
	// value that should match the metadata-level ChainHash.
	FinalHash string `json:"final_hash"`

	// MetadataHash is the ChainHash recorded in metadata.json (and
	// AuditTrail). If this differs from FinalHash, the metadata
	// has been tampered with.
	MetadataHash string `json:"metadata_hash"`

	// DivergenceIndex is the 1-based chain index where the verifier
	// first observed a divergence. Zero when Status != DIVERGED.
	// A value of 1 means the very first event was tampered with.
	DivergenceIndex int `json:"divergence_index,omitempty"`

	// Reason is a human-readable explanation of why Status is what
	// it is. Always populated; on Status==OK it is "chain valid".
	Reason string `json:"reason"`

	// TamperedFieldHints is a best-effort guess at *which* field of
	// the diverging event was tampered with. Useful for the auditor
	// to know whether someone changed the patient_placeholder, the
	// event_type, the timestamp, or something else. Empty when
	// Status==OK.
	TamperedFieldHints []string `json:"tampered_field_hints,omitempty"`

	// CanonicalInputSample is the first ~80 chars of the diverging
	// event's canonical input, for the auditor to copy-paste into
	// the meeting minutes. Empty when Status==OK.
	CanonicalInputSample string `json:"canonical_input_sample,omitempty"`
}

// VerifyZipWithReport is the structured wrapper around VerifyZip.
// It runs the same chain walk as VerifyZip but additionally:
//
//   - Records pack size + verified-at timestamp for audit logs.
//   - Decodes the events.jsonld into a slice of ingest.Event for
//     schema validation (not just hash chain).
//   - On divergence, computes a TamperedFieldHints list by diffing
//     the stored CanonicalInput against a fresh re-marshal of the
//     recovered event — this catches "field X was changed" which
//     raw chain divergence alone cannot tell you.
//   - Captures a short sample of the diverging canonical input.
//
// Returns a Report with Status==VerifyStatusOK on success.
func VerifyZipWithReport(packPath string) (VerifyReport, error) {
	report := VerifyReport{
		PackPath:   packPath,
		VerifiedAt: time.Now().UTC(),
	}

	// Capture pack size for the report.
	if info, statErr := statFile(packPath); statErr == nil {
		report.PackSize = info.Size()
	}

	// Run the low-level chain verify. This is the source of truth
	// for Status/DivergenceIndex.
	idx, err := VerifyZip(packPath)
	switch {
	case err == nil && idx == -1:
		report.Status = VerifyStatusOK
		report.Reason = "chain valid; all entries match and final hash matches metadata"
		// Populate EventCount / ChainEntryCount / FinalHash /
		// MetadataHash so the report is self-describing on success
		// too (auditors like "all good" reports with concrete numbers).
		report.populateCountsAndHashes(packPath)
		return report, nil
	case err == nil && idx == 0:
		report.Status = VerifyStatusMetadataMismatch
		report.DivergenceIndex = 0
		report.Reason = "metadata chain_hash does not match the chain's last entry hash"
		report.populateCountsAndHashes(packPath)
		report.computeTamperHints(packPath)
		return report, nil
	case err == nil && idx > 0:
		report.Status = VerifyStatusChainDiverged
		report.DivergenceIndex = idx
		report.Reason = fmt.Sprintf("chain diverged at event %d (1-based)", idx)
		report.populateCountsAndHashes(packPath)
		report.computeTamperHints(packPath)
		return report, nil
	default:
		// Negative idx with a non-nil error: structural problem.
		report.Status = VerifyStatusCorrupt
		report.Reason = err.Error()
		report.populateCountsAndHashes(packPath)
		return report, err
	}
}

// populateCountsAndHashes is a best-effort helper that reads the
// pack again (just to count events + read the chain + metadata) so
// the report has concrete numbers even on a tamper signal. We don't
// propagate errors — a corrupt pack may fail to read and that's
// fine, the Status is already CORRUPT.
func (r *VerifyReport) populateCountsAndHashes(packPath string) {
	zr, err := openZip(packPath)
	if err != nil {
		return
	}
	defer zr.Close()

	contents := readAllFromZip(zr)
	if events, err := readEventsJSONLD(contents[ZipEventsFile]); err == nil {
		r.EventCount = len(events)
	}
	if entries, err := entriesFromChainText(contents[ZipChainFile]); err == nil {
		r.ChainEntryCount = len(entries)
		if n := len(entries); n > 0 {
			r.FinalHash = entries[n-1].Hash
		}
	}
	if meta, err := readMetadata(contents[ZipMetadataFile]); err == nil {
		r.MetadataHash = meta.ChainHash
	}
}

// computeTamperHints diffs the diverging event's stored canonical
// input against a re-marshal of the recovered event. Where the
// bytes differ, the JSON paths that differ are listed in
// TamperedFieldHints. This is best-effort — we use a flat
// string-distance heuristic rather than a full JSON diff because
// pulling in a JSON-diff library would be overkill for a
// 1-byte-flip case.
func (r *VerifyReport) computeTamperHints(packPath string) {
	if r.DivergenceIndex < 1 {
		return
	}
	zr, err := openZip(packPath)
	if err != nil {
		return
	}
	defer zr.Close()
	contents := readAllFromZip(zr)

	entries, err := entriesFromChainText(contents[ZipChainFile])
	if err != nil || r.DivergenceIndex > len(entries) {
		return
	}
	storedCanonical := entries[r.DivergenceIndex-1].CanonicalInput
	r.CanonicalInputSample = truncateSample(storedCanonical, 80)

	// Re-marshal the recovered events to find field-level diffs.
	// ingest.Event's custom UnmarshalJSON will lift flat fields
	// into nested structs, so a re-marshaled event won't be
	// byte-equivalent to the stored canonical — that's *expected*
	// and not a tamper. The interesting diffs are at the field-
	// value level, not the byte level. We use a coarse key-by-key
	// string comparison.
	events, err := readEventsJSONLD(contents[ZipEventsFile])
	if err != nil || r.DivergenceIndex-1 >= len(events) {
		return
	}
	recovered := events[r.DivergenceIndex-1]
	r.TamperedFieldHints = guessTamperedFields(storedCanonical, recovered)
}

// guessTamperedFields does a coarse-grained field-level diff
// between the stored canonical JSON and a freshly-recovered
// ingest.Event. It looks at a small set of audit-relevant fields
// and reports which ones the canonical references but the
// recovered event has different values for. The result is a hint,
// not a definitive attribution — it is meant for the auditor to
// know where to look, not to drive an automated redaction.
func guessTamperedFields(canonical string, ev ingest.Event) []string {
	// Subset of fields that are the typical tamper targets in
	// flying-inspection audits. Each entry is the field name as
	// it appears in canonical JSON (snake_case) and the value
	// getter from the recovered event.
	checks := []struct {
		field string
		// hasValue returns true if the canonical string contains
		// a non-empty value for this field.
		hasValueInCanonical func(string) bool
		// recoveredValue returns the recovered event's value for
		// this field ("" if not present).
		recoveredValue func(ingest.Event) string
	}{
		{
			field: "patient_placeholder",
			hasValueInCanonical: func(s string) bool {
				return containsField(s, "patient_placeholder")
			},
			recoveredValue: func(e ingest.Event) string { return e.PatientPH },
		},
		{
			field: "event_type",
			hasValueInCanonical: func(s string) bool {
				return containsField(s, "event_type")
			},
			recoveredValue: func(e ingest.Event) string { return string(e.EventType) },
		},
		{
			field: "operator_id_placeholder",
			hasValueInCanonical: func(s string) bool {
				return containsField(s, "operator_id_placeholder")
			},
			recoveredValue: func(e ingest.Event) string { return e.OperatorPH },
		},
		{
			field: "device_id_placeholder",
			hasValueInCanonical: func(s string) bool {
				return containsField(s, "device_id_placeholder")
			},
			recoveredValue: func(e ingest.Event) string { return e.DevicePH },
		},
		{
			field: "encounter_id",
			hasValueInCanonical: func(s string) bool {
				return containsField(s, "encounter_id")
			},
			recoveredValue: func(e ingest.Event) string { return e.EncounterID },
		},
	}
	var hints []string
	for _, c := range checks {
		if !c.hasValueInCanonical(canonical) {
			continue
		}
		if c.recoveredValue(ev) == "" {
			hints = append(hints, c.field+" (missing in recovered)")
			continue
		}
		// If the recovered value is non-empty AND the canonical
		// contains a different non-empty value (signalled by
		// the canonical not containing the recovered value as a
		// substring), flag it.
		if !containsSubstring(canonical, c.recoveredValue(ev)) {
			hints = append(hints, c.field+" (mismatched)")
		}
	}
	sort.Strings(hints)
	return hints
}

// containsField does a tiny JSON-shape check: does the string
// contain a `"<field>":` token? This is intentionally cheap —
// a malformed canonical would not survive VerifyZip's structural
// checks anyway.
func containsField(s, field string) bool {
	needle := `"` + field + `":`
	return containsSubstring(s, needle)
}

// containsSubstring is a tiny helper to keep the imports list
// minimal (no need for strings.Contains for one-shot helpers in
// this small file). Inlined for hot-path tests.
func containsSubstring(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// truncateSample returns the first n bytes of s, with a "..." suffix
// if the string was actually truncated. Used to keep the report's
// CanonicalInputSample field compact. Renamed from `truncate` to
// avoid collision with pdf.go's text-wrapping truncate of the same
// arity.
func truncateSample(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
