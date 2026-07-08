// zip.go assembles the four-file evidence pack ZIP.
//
// Pack contents (file names are stable so the CLI and the verify
// command can dispatch on them):
//
//	events.jsonld      — the JSON-LD 1.1 document (jsonld.go)
//	timeline.pdf       — the printable PDF summary (pdf.go)
//	sm3_chain.txt      — one ChainEntry per line (sm3chain.go)
//	metadata.json      — header fields (rule_version / chain_hash /
//	                     counts) for quick inspection without
//	                     unpacking JSON-LD
//
// The pack is a standard archive/zip file with no compression (Store
// mode) so the auditor can `unzip -p` any file mid-meeting without
// paying the inflate cost on the others. The contents are already
// machine-friendly (JSON / PDF binary), so DEFLATE would mostly just
// slow down the meeting.
//
// We expose two top-level helpers:
//
//   - ExportZip(e *Evidence, path string) — assemble and write.
//   - VerifyZip(path string) — read back and validate chain.

package evidence

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// Canonical file names inside the ZIP. Exported so the CLI and the
// verifier can reference them symbolically.
const (
	ZipEventsFile   = "events.jsonld"
	ZipPDFFile      = "timeline.pdf"
	ZipChainFile    = "sm3_chain.txt"
	ZipMetadataFile = "metadata.json"
)

// metadataJSON is the on-disk shape of metadata.json. It is a
// subset of Evidence (only the header fields) so a header-only
// reader doesn't have to parse the entire JSON-LD graph.
type metadataJSON struct {
	SchemaVersion  string    `json:"schema_version"`
	Generator      string    `json:"generator"`
	GeneratedAt    time.Time `json:"generated_at"`
	RuleVersion    string    `json:"rule_version"`
	RuleVersionOld string    `json:"rule_version_old,omitempty"`
	RuleVersionNew string    `json:"rule_version_new,omitempty"`
	ProvinceID     string    `json:"province_id"`
	OperatorPH     string    `json:"operator_id_placeholder,omitempty"`
	DevicePH       string    `json:"device_id_placeholder,omitempty"`
	EventCount     int       `json:"event_count"`
	ViolationCount int       `json:"violation_count"`
	ChainEntries   int       `json:"chain_entries"`
	ChainHash      string    `json:"chain_hash"`
}

// ExportZip assembles the evidence pack for e and writes it to
// path. It returns the number of bytes written.
//
// Pre-conditions (caller's responsibility; we re-check and return
// errors rather than panic):
//   - e.SchemaVersion, e.Generator, e.CreatedAt must be populated.
//   - e.ChainEntries must be populated (call Evidence.ComputeChain
//     first). We don't auto-compute here so the caller has the
//     explicit "I am sealing this pack" moment.
func ExportZip(e *Evidence, path string) (int, error) {
	if e == nil {
		return 0, errors.New("evidence: ExportZip called with nil Evidence")
	}
	if e.SchemaVersion == "" {
		e.SchemaVersion = SchemaVersion
	}
	if e.Generator == "" {
		e.Generator = "fsm-warden/0.0.0"
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	if len(e.ChainEntries) == 0 {
		return 0, errors.New("evidence: ExportZip requires ChainEntries; call Evidence.ComputeChain first")
	}

	// 1. JSON-LD
	jsonld, err := e.ToJSONLD()
	if err != nil {
		return 0, fmt.Errorf("evidence: render jsonld: %w", err)
	}

	// 2. PDF
	pdfBytes, err := RenderEvidencePDF(e)
	if err != nil {
		return 0, fmt.Errorf("evidence: render pdf: %w", err)
	}

	// 3. SM3 chain text — one entry per line, each line is a JSON
	//    object. Plain-JSON-per-line is grep-friendly.
	var chainBuf bytes.Buffer
	for _, c := range e.ChainEntries {
		b, err := json.Marshal(c)
		if err != nil {
			return 0, fmt.Errorf("evidence: marshal chain entry %d: %w", c.EventIndex, err)
		}
		chainBuf.Write(b)
		chainBuf.WriteByte('\n')
	}

	// 4. Metadata header
	stats := e.BuildStats()
	meta := metadataJSON{
		SchemaVersion:  e.SchemaVersion,
		Generator:      e.Generator,
		GeneratedAt:    e.CreatedAt,
		RuleVersion:    e.RuleVersion,
		RuleVersionOld: e.RuleVersionOld,
		RuleVersionNew: e.RuleVersionNew,
		ProvinceID:     e.ProvinceID,
		OperatorPH:     e.OperatorPH,
		DevicePH:       e.DevicePH,
		EventCount:     stats.EventCount,
		ViolationCount: stats.ViolationCount,
		ChainEntries:   stats.ChainEntries,
		ChainHash:      e.ChainHash,
	}
	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return 0, fmt.Errorf("evidence: marshal metadata: %w", err)
	}
	metaBytes = append(metaBytes, '\n')

	// Write the ZIP. Store mode (no compression) for instant `unzip -p`.
	files := []struct {
		name string
		body []byte
	}{
		{ZipEventsFile, jsonld},
		{ZipPDFFile, pdfBytes},
		{ZipChainFile, chainBuf.Bytes()},
		{ZipMetadataFile, metaBytes},
	}

	out, err := os.Create(path)
	if err != nil {
		return 0, fmt.Errorf("evidence: create %s: %w", path, err)
	}
	defer out.Close()

	zw := zip.NewWriter(out)
	written := 0
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			zw.Close()
			return written, fmt.Errorf("evidence: zip create %s: %w", f.name, err)
		}
		n, err := w.Write(f.body)
		written += n
		if err != nil {
			zw.Close()
			return written, fmt.Errorf("evidence: zip write %s: %w", f.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return written, fmt.Errorf("evidence: zip close: %w", err)
	}
	return written, nil
}

// VerifyZip reads an evidence pack from path and verifies its SM3
// chain. Returns the 1-based index of the first divergence (matching
// VerifyInPlace), or one of the sentinel values:
//
//   - -1: chain valid
//   - -2: events count mismatch with chain entries
//   - -3: pack missing one of the canonical files
//   - -4: pack corrupted (could not parse)
//
// On any negative return, the second value is a human-readable
// reason. On 0, the metadata-level ChainHash mismatch is the cause.
func VerifyZip(path string) (int, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return -2, fmt.Errorf("evidence: open %s: %w", path, err)
	}
	defer zr.Close()

	contents := make(map[string][]byte, 4)
	for _, f := range zr.File {
		switch f.Name {
		case ZipEventsFile, ZipPDFFile, ZipChainFile, ZipMetadataFile:
			rc, err := f.Open()
			if err != nil {
				return -2, fmt.Errorf("evidence: open %s in zip: %w", f.Name, err)
			}
			b, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return -2, fmt.Errorf("evidence: read %s: %w", f.Name, err)
			}
			contents[f.Name] = b
		}
	}
	for _, name := range []string{ZipEventsFile, ZipPDFFile, ZipChainFile, ZipMetadataFile} {
		if _, ok := contents[name]; !ok {
			return -3, fmt.Errorf("evidence: pack missing %s", name)
		}
	}

	// Parse events.jsonld back into a list of ingest.Event + the
	// embedded canonical strings (which are the bytes used for hashing).
	events, canonicals, chainHash, err := evidenceFromJSONLD(contents[ZipEventsFile])
	if err != nil {
		return -4, fmt.Errorf("evidence: parse events.jsonld: %w", err)
	}
	// Parse sm3_chain.txt back into ChainEntries.
	entries, err := entriesFromChainText(contents[ZipChainFile])
	if err != nil {
		return -4, fmt.Errorf("evidence: parse sm3_chain.txt: %w", err)
	}

	// Cross-check: events.jsonld's canonical strings must match
	// sm3_chain.txt's CanonicalInput fields. This catches tampering
	// with events.jsonld that doesn't touch sm3_chain.txt.
	if len(canonicals) != len(entries) {
		return -2, fmt.Errorf("evidence: events.jsonld has %d canonicals but sm3_chain.txt has %d entries", len(canonicals), len(entries))
	}
	for i, c := range canonicals {
		if c != entries[i].CanonicalInput {
			return i + 1, fmt.Errorf("evidence: events.jsonld event %d canonical differs from sm3_chain.txt", i+1)
		}
	}

	ev := &Evidence{Events: events, ChainEntries: entries, ChainHash: chainHash}
	return ev.VerifyInPlace(), nil
}

// evidenceFromJSONLD reconstructs the Events slice, the per-event
// canonical hash-input strings, and the top-level chain hash from a
// JSON-LD file.
//
// Returns:
//   - events: best-effort ingest.Event reconstructions (one per
//     MedicalEvent). These are for human display; the canonical
//     strings (next return value) are what the verifier uses for
//     cross-checking.
//   - canonicals: the exact bytes that were hashed, in JSON-LD
//     @graph order. The verifier compares these against the
//     sm3_chain.txt entries' CanonicalInput fields to detect tampering.
//   - chainHash: the metadata-level chain_hash from the AuditTrail
//     entity.
//
// Why we return both events and canonicals: the ingest.Event has a
// custom UnmarshalJSON that lifts flat vendor fields into nested
// structs, so json.Marshal(recoveredEvent) is NOT byte-equivalent
// to the original hash input. The canonical string IS byte-equivalent
// (we stored it verbatim), so it's the only safe cross-check.
func evidenceFromJSONLD(b []byte) ([]ingest.Event, []string, string, error) {
	var doc struct {
		Graph []json.RawMessage `json:"@graph"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, nil, "", fmt.Errorf("unmarshal @graph: %w", err)
	}
	var out []ingest.Event
	var canonicals []string
	var chainHash string
	for _, raw := range doc.Graph {
		var head struct {
			Type string `json:"@type"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, nil, "", fmt.Errorf("scan @type: %w", err)
		}
		switch head.Type {
		case "AuditTrail":
			var trail struct {
				ChainHash string `json:"chain_hash"`
			}
			if err := json.Unmarshal(raw, &trail); err != nil {
				return nil, nil, "", fmt.Errorf("decode audit trail: %w", err)
			}
			chainHash = trail.ChainHash
		case "MedicalEvent":
			var canonWrap struct {
				Canonical string `json:"fsm:event_canonical"`
			}
			if err := json.Unmarshal(raw, &canonWrap); err == nil && canonWrap.Canonical != "" {
				// Best-effort ingest.Event decode for display purposes.
				var ev ingest.Event
				if err := json.Unmarshal([]byte(canonWrap.Canonical), &ev); err == nil {
					out = append(out, ev)
				} else {
					out = append(out, ingest.Event{})
				}
				canonicals = append(canonicals, canonWrap.Canonical)
				continue
			}
			// Fallback: decode MedicalEvent directly.
			var ev ingest.Event
			if err := json.Unmarshal(raw, &ev); err != nil {
				out = append(out, ingest.Event{})
				canonicals = append(canonicals, "")
				continue
			}
			out = append(out, ev)
			canonicals = append(canonicals, "")
		}
	}
	if out == nil {
		out = []ingest.Event{}
	}
	return out, canonicals, chainHash, nil
}

// entriesFromChainText parses sm3_chain.txt back into ChainEntries.
// The file is one JSON object per line; blank lines and trailing
// whitespace are tolerated.
func entriesFromChainText(b []byte) ([]ChainEntry, error) {
	var entries []ChainEntry
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		line = []byte(strings.TrimSpace(string(line)))
		if len(line) == 0 {
			continue
		}
		var e ChainEntry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("parse chain line: %w", err)
		}
		entries = append(entries, e)
	}
	return entries, nil
}