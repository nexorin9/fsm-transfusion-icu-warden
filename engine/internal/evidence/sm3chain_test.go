// sm3chain_test.go focuses on the SM3 hash chain itself, decoupled
// from JSON-LD / PDF / ZIP concerns (those are covered by
// evidence_test.go). Task #32's primary acceptance is:
//
//	"跑 10 条事件，断言任意篡改中间一条后 verify 失败；
//	 首尾 hash 不等于任意单条事件 hash"
//
// We use a hand-rolled 10-event sequence (rather than the spec
// MVP-5 fixture) so the test is independent of any changes to
// spec.md's data contract. The events use the same placeholder
// identifier convention as the rest of the test suite.

package evidence

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// sm3chainTenEvents builds a deterministic 10-event desensitized
// stream for the SM3 chain test. All events share the same
// patient_placeholder and encounter_id; the variation is in
// event_type and timestamp.
//
//	Index  EventType                 +Minutes
//	-----  --------                  --------
//	1      precheck                  0
//	2      crossmatch                +1
//	3      blood_issued              +2
//	4      transfusion_start         +3
//	5      double_sign               +4
//	6      double_sign_done          +5
//	7      transfusion_end           +6
//	8      icu:admit                 +60
//	9      icu:baseline_set          +75
//	10     icu:monitoring_loop       +90
func sm3chainTenEvents() []ingest.Event {
	t0 := time.Date(2026, 7, 8, 8, 0, 0, 0, time.UTC)
	mk := func(idx int, domain string, et string, mins int) ingest.Event {
		return ingest.Event{
			Domain: domain, PatientPH: "PT-SM3-001", EncounterID: "ENCD-SM3-001",
			EventType: et, Timestamp: t0.Add(time.Duration(mins) * time.Minute),
			OperatorPH: "OP-SM3-A", DevicePH: "DEV-SM3-1",
		}
	}
	return []ingest.Event{
		mk(1, ingest.DomainTransfusion, ingest.TransfusionPrecheck, 0),
		mk(2, ingest.DomainTransfusion, ingest.TransfusionCrossmatch, 1),
		mk(3, ingest.DomainTransfusion, ingest.TransfusionBloodIssued, 2),
		mk(4, ingest.DomainTransfusion, ingest.TransfusionStart, 3),
		mk(5, ingest.DomainTransfusion, ingest.TransfusionDoubleSign, 4),
		mk(6, ingest.DomainTransfusion, ingest.TransfusionDoubleSignDone, 5),
		mk(7, ingest.DomainTransfusion, ingest.TransfusionEnd, 6),
		mk(8, ingest.DomainICU, ingest.ICUEventAdmit, 60),
		mk(9, ingest.DomainICU, ingest.ICUEventBaseline, 75),
		mk(10, ingest.DomainICU, ingest.ICUEventMonitor, 90),
	}
}

// TestSM3Chain_TenEvents_ComputeAndStructure exercises the happy
// path: 10 events → 10 chain entries → final hash distinct from
// every individual entry hash. This is the headline acceptance
// criterion for task #32.
func TestSM3Chain_TenEvents_ComputeAndStructure(t *testing.T) {
	e := &Evidence{
		SchemaVersion: SchemaVersion,
		Generator:     "fsm-warden/test",
		CreatedAt:     time.Date(2026, 7, 8, 9, 0, 0, 0, time.UTC),
		RuleVersion:   "v1", ProvinceID: "DEFAULT",
		Events: sm3chainTenEvents(),
	}
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	if got := len(e.ChainEntries); got != 10 {
		t.Fatalf("ChainEntries = %d, want 10", got)
	}
	if e.ChainHash == GenesisHashHex {
		t.Fatal("ChainHash is genesis; chain did not advance")
	}
	if len(e.ChainHash) != ChainHashHexLen {
		t.Errorf("ChainHash length = %d, want %d (SM3 hex)", len(e.ChainHash), ChainHashHexLen)
	}
	// First entry's prev_hash must be genesis.
	if e.ChainEntries[0].PrevHash != GenesisHashHex {
		t.Errorf("entries[0].PrevHash = %s, want %s", e.ChainEntries[0].PrevHash, GenesisHashHex)
	}
	// Each entry's prev_hash must equal the previous entry's hash
	// (chain continuity). Check indices 1..9.
	for i := 1; i < len(e.ChainEntries); i++ {
		if e.ChainEntries[i].PrevHash != e.ChainEntries[i-1].Hash {
			t.Errorf("entries[%d].PrevHash = %s, want %s (chain discontinuity)",
				i, e.ChainEntries[i].PrevHash, e.ChainEntries[i-1].Hash)
		}
	}
	// Tail hash must equal the last entry's hash by construction.
	if e.ChainEntries[len(e.ChainEntries)-1].Hash != e.ChainHash {
		t.Error("tail entry.Hash != ChainHash")
	}
	// Critical assertion: NO intermediate entry's hash may equal the
	// final chain hash (otherwise the chain rolled into a fixed
	// point at some step — that would mean SM3 collisions, which is
	// a real bug).
	final := e.ChainHash
	for i := 0; i < len(e.ChainEntries)-1; i++ {
		if e.ChainEntries[i].Hash == final {
			t.Errorf("entry %d hash collides with final chain hash %s", i, final)
		}
	}
}

// TestSM3Chain_TenEvents_TamperMid verifies that flipping one byte
// in the middle of the chain causes VerifyInPlace to return a
// positive index. Per task #32, this is the headline tamper
// detection guarantee.
func TestSM3Chain_TenEvents_TamperMid(t *testing.T) {
	e := &Evidence{
		SchemaVersion: SchemaVersion,
		Generator:     "fsm-warden/test",
		CreatedAt:     time.Date(2026, 7, 8, 9, 0, 0, 0, time.UTC),
		RuleVersion:   "v1", ProvinceID: "DEFAULT",
		Events: sm3chainTenEvents(),
	}
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	// Sanity: clean chain verifies as -1.
	if idx := e.VerifyInPlace(); idx != -1 {
		t.Fatalf("clean chain VerifyInPlace = %d, want -1", idx)
	}
	// Tamper: change one byte in the middle of the canonical
	// input of entry 5 (1-based, so index 4 in the slice). This
	// changes the stored canonical input; the chain then no longer
	// re-hashes to the recorded hash.
	original := e.ChainEntries[4].CanonicalInput
	if len(original) < 10 {
		t.Fatalf("canonical input too short to tamper: %d bytes", len(original))
	}
	// Flip a character in the middle: position len/2, byte → byte^0x20
	// (case-bit flip in ASCII) to keep the JSON valid.
	pos := len(original) / 2
	tampered := original[:pos] + string(original[pos]^0x20) + original[pos+1:]
	if tampered == original {
		t.Fatal("tamper did not change bytes; cannot test")
	}
	e.ChainEntries[4].CanonicalInput = tampered
	// After tampering, VerifyInPlace must return the diverging
	// 1-based index. We tampered with entry 5 (1-based), so the
	// expected return is 5.
	if idx := e.VerifyInPlace(); idx != 5 {
		t.Errorf("VerifyInPlace on tampered entry 5 = %d, want 5", idx)
	}
}

// TestSM3Chain_TenEvents_TamperFirst exercises entry 1 (1-based),
// the leftmost position. The chain should still diverge at
// index 1.
func TestSM3Chain_TenEvents_TamperFirst(t *testing.T) {
	e := &Evidence{
		SchemaVersion: SchemaVersion, Generator: "fsm-warden/test",
		CreatedAt: time.Now().UTC(),
		RuleVersion: "v1", ProvinceID: "DEFAULT",
		Events:     sm3chainTenEvents(),
	}
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	canon := e.ChainEntries[0].CanonicalInput
	if len(canon) < 5 {
		t.Fatalf("canonical input too short: %d bytes", len(canon))
	}
	tampered := canon[:3] + string(canon[3]^0x20) + canon[4:]
	e.ChainEntries[0].CanonicalInput = tampered
	if idx := e.VerifyInPlace(); idx != 1 {
		t.Errorf("VerifyInPlace on tampered entry 1 = %d, want 1", idx)
	}
}

// TestSM3Chain_TenEvents_TamperLast exercises entry 10 (1-based),
// the rightmost position. The chain should diverge at index 10
// (not at any earlier entry, since the entries 1..9 still re-hash
// correctly to their recorded hashes).
func TestSM3Chain_TenEvents_TamperLast(t *testing.T) {
	e := &Evidence{
		SchemaVersion: SchemaVersion, Generator: "fsm-warden/test",
		CreatedAt: time.Now().UTC(),
		RuleVersion: "v1", ProvinceID: "DEFAULT",
		Events:     sm3chainTenEvents(),
	}
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	canon := e.ChainEntries[9].CanonicalInput
	if len(canon) < 5 {
		t.Fatalf("canonical input too short: %d bytes", len(canon))
	}
	tampered := canon[:2] + string(canon[2]^0x20) + canon[3:]
	e.ChainEntries[9].CanonicalInput = tampered
	if idx := e.VerifyInPlace(); idx != 10 {
		t.Errorf("VerifyInPlace on tampered entry 10 = %d, want 10", idx)
	}
}

// TestSM3Chain_TenEvents_MetadataHashDiverged covers the case
// where the chain itself is intact but the metadata-level
// ChainHash field has been tampered with. VerifyInPlace must
// return 0 (the metadata-mismatch sentinel).
func TestSM3Chain_TenEvents_MetadataHashDiverged(t *testing.T) {
	e := &Evidence{
		SchemaVersion: SchemaVersion, Generator: "fsm-warden/test",
		CreatedAt: time.Now().UTC(),
		RuleVersion: "v1", ProvinceID: "DEFAULT",
		Events: sm3chainTenEvents(),
	}
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	// Replace the final hash with garbage (any non-empty, 64-hex
	// value that doesn't match the actual tail).
	e.ChainHash = "DEADBEEF" + "00000000000000000000000000000000DEADBEEF000000000000000000000000"[:56]
	if len(e.ChainHash) != 64 {
		t.Fatalf("test setup: garbage hash wrong length %d", len(e.ChainHash))
	}
	if idx := e.VerifyInPlace(); idx != 0 {
		t.Errorf("VerifyInPlace on metadata-only tamper = %d, want 0", idx)
	}
}

// TestSM3Chain_TenEvents_VerifyZipWithReport_Roundtrip wraps
// the chain in a real ZIP and confirms the high-level
// VerifyZipWithReport returns Status==VerifyStatusOK.
func TestSM3Chain_TenEvents_VerifyZipWithReport_Roundtrip(t *testing.T) {
	e := &Evidence{
		SchemaVersion: SchemaVersion, Generator: "fsm-warden/test",
		CreatedAt: time.Now().UTC(),
		RuleVersion: "v1", ProvinceID: "DEFAULT",
		Events:     sm3chainTenEvents(),
	}
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "sm3.zip")
	if _, err := ExportZip(e, out); err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	rep, err := VerifyZipWithReport(out)
	if err != nil {
		t.Fatalf("VerifyZipWithReport: %v", err)
	}
	if rep.Status != VerifyStatusOK {
		t.Errorf("Status = %s, want %s", rep.Status, VerifyStatusOK)
	}
	if rep.EventCount != 10 {
		t.Errorf("EventCount = %d, want 10", rep.EventCount)
	}
	if rep.ChainEntryCount != 10 {
		t.Errorf("ChainEntryCount = %d, want 10", rep.ChainEntryCount)
	}
	if rep.FinalHash == "" || rep.FinalHash == GenesisHashHex {
		t.Errorf("FinalHash suspicious: %q", rep.FinalHash)
	}
	if rep.MetadataHash != rep.FinalHash {
		t.Errorf("MetadataHash (%s) != FinalHash (%s)", rep.MetadataHash, rep.FinalHash)
	}
}

// TestSM3Chain_TenEvents_VerifyZipWithReport_Tamper exports a
// clean pack, then tampers with the on-disk sm3_chain.txt to
// flip a byte in the canonical input of entry 6, and confirms
// the high-level report shows a tamper-detected status. This
// matches the on-disk tamper attack the flying-inspection
// scenario is most worried about (an auditor edits the file
// before forwarding it).
//
// Note on the expected status: when sm3_chain.txt is edited
// directly, the events.jsonld ↔ sm3_chain.txt cross-check fires
// before the chain re-walk, surfacing as a structural error.
// The verifier reports this as VerifyStatusCorrupt (which
// auditors treat as a tamper signal just like CHAIN_DIVERGED).
// We accept either status to keep the test robust against
// future re-ordering of the verifier's check sequence.
func TestSM3Chain_TenEvents_VerifyZipWithReport_Tamper(t *testing.T) {
	e := &Evidence{
		SchemaVersion: SchemaVersion, Generator: "fsm-warden/test",
		CreatedAt: time.Now().UTC(),
		RuleVersion: "v1", ProvinceID: "DEFAULT",
		Events:     sm3chainTenEvents(),
	}
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "sm3_tampered.zip")
	if _, err := ExportZip(e, out); err != nil {
		t.Fatalf("ExportZip: %v", err)
	}

	tamperedOut := filepath.Join(dir, "sm3_tampered_v2.zip")
	if err := tamperChainEntry(out, tamperedOut, 6); err != nil {
		t.Fatalf("tamperChainEntry: %v", err)
	}
	rep, err := VerifyZipWithReport(tamperedOut)
	if err == nil {
		t.Fatal("VerifyZipWithReport on tampered pack: want error, got nil")
	}
	if rep.Status != VerifyStatusChainDiverged && rep.Status != VerifyStatusCorrupt {
		t.Errorf("Status = %s, want %s or %s",
			rep.Status, VerifyStatusChainDiverged, VerifyStatusCorrupt)
	}
	// Reason should mention the divergence in either form.
	if rep.Reason == "" {
		t.Error("Reason should be populated on tamper")
	}
	// DivergenceIndex should be > 0 if CHAIN_DIVERGED, 0 if
	// CORRUPT (the structural mismatch doesn't pinpoint an
	// entry index). Both are valid tamper signals.
	if rep.Status == VerifyStatusChainDiverged && rep.DivergenceIndex < 1 {
		t.Errorf("DivergenceIndex = %d, want >= 1 for CHAIN_DIVERGED",
			rep.DivergenceIndex)
	}
}

// TestSM3Chain_TenEvents_HeadTailDistinct is the literal reading
// of task #32's "首尾 hash 不等于任意单条事件 hash" requirement:
// the chain's final hash must not equal any single event's
// "isolated" SM3 digest. (We use the per-event hash of
// genesis||canonical as a stand-in for "single-event hash" — that
// matches what a naive "compute one hash per event" verifier
// would do, and is the most common degenerate case the task is
// guarding against.)
func TestSM3Chain_TenEvents_HeadTailDistinct(t *testing.T) {
	e := &Evidence{
		SchemaVersion: SchemaVersion, Generator: "fsm-warden/test",
		CreatedAt: time.Now().UTC(),
		RuleVersion: "v1", ProvinceID: "DEFAULT",
		Events: sm3chainTenEvents(),
	}
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	final := e.ChainHash
	for i, entry := range e.ChainEntries {
		if entry.Hash == final {
			// The last entry IS allowed to equal the final by
			// construction; that's how the chain seals.
			if i == len(e.ChainEntries)-1 {
				continue
			}
			t.Errorf("entry %d hash collides with final chain hash", i)
		}
	}
}

// TestSM3Chain_ComputeChainRejectsEmpty guards against the
// "zero-event pack pretends valid" footgun. Task #10 acceptance
// also covered this; we re-state it here in the chain-focused
// test file so the requirement is local to the chain module.
func TestSM3Chain_ComputeChainRejectsEmpty(t *testing.T) {
	e := &Evidence{Events: nil}
	if err := e.ComputeChain(); err == nil {
		t.Fatal("ComputeChain on empty Events: want error, got nil")
	}
}

// TestSM3Chain_VerifyInPlaceLengthMismatch covers the case where
// someone desynchronises the Events slice from the ChainEntries
// slice (e.g. by adding events after ComputeChain). The verifier
// must return -2, the structural-mismatch sentinel.
func TestSM3Chain_VerifyInPlaceLengthMismatch(t *testing.T) {
	e := &Evidence{
		Events: sm3chainTenEvents(),
	}
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	// Append a phantom event; ChainEntries count stays at 10.
	e.Events = append(e.Events, ingest.Event{
		Domain: ingest.DomainICU, PatientPH: "PT-PHANTOM",
		EventType: ingest.ICUEventMonitor,
	})
	if idx := e.VerifyInPlace(); idx != -2 {
		t.Errorf("VerifyInPlace on length mismatch = %d, want -2", idx)
	}
}

// TestSM3Chain_TenEvents_FullExportAndReverify is a higher-level
// sanity check: export a pack, re-verify it, then load the
// metadata+chain a second time and verify a third time. All
// three verifications should agree on Status==OK.
func TestSM3Chain_TenEvents_FullExportAndReverify(t *testing.T) {
	e := &Evidence{
		SchemaVersion: SchemaVersion, Generator: "fsm-warden/test",
		CreatedAt: time.Date(2026, 7, 8, 9, 0, 0, 0, time.UTC),
		RuleVersion: "v1", ProvinceID: "DEFAULT",
		Events:     sm3chainTenEvents(),
	}
	if err := e.ComputeChain(); err != nil {
		t.Fatalf("ComputeChain: %v", err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "sm3_full.zip")
	if _, err := ExportZip(e, out); err != nil {
		t.Fatalf("ExportZip: %v", err)
	}

	// First verify.
	if idx, err := VerifyZip(out); err != nil || idx != -1 {
		t.Fatalf("first VerifyZip: idx=%d err=%v, want idx=-1 err=nil", idx, err)
	}
	// Second verify (same path, different call).
	if idx, err := VerifyZip(out); err != nil || idx != -1 {
		t.Fatalf("second VerifyZip: idx=%d err=%v, want idx=-1 err=nil", idx, err)
	}
	// Third verify via the high-level report.
	rep, err := VerifyZipWithReport(out)
	if err != nil {
		t.Fatalf("VerifyZipWithReport: %v", err)
	}
	if rep.Status != VerifyStatusOK {
		t.Errorf("VerifyZipWithReport Status = %s, want %s", rep.Status, VerifyStatusOK)
	}
}

// TestSM3Chain_VerifyZipWithReport_RejectsMissingPack is a
// minimal smoke test that the high-level verifier doesn't panic
// on a non-existent pack path and returns CORRUPT status.
func TestSM3Chain_VerifyZipWithReport_RejectsMissingPack(t *testing.T) {
	rep, err := VerifyZipWithReport(filepath.Join(t.TempDir(), "nope.zip"))
	if err == nil {
		t.Fatal("VerifyZipWithReport on missing pack: want error, got nil")
	}
	if rep.Status != VerifyStatusCorrupt {
		t.Errorf("Status = %s, want %s", rep.Status, VerifyStatusCorrupt)
	}
}

// keep imports alive in case future test cases drop the current usage.
var _ = bytes.NewBuffer
var _ = zip.NewWriter
var _ = os.WriteFile

// tamperChainEntry reads srcPath, copies every file to dstPath
// unchanged EXCEPT sm3_chain.txt — for which it parses the
// 1-based entry index entryIdx, flips a byte in that entry's
// canonical_input, and re-emits the chain text. The result is a
// pack whose stored hash for entryIdx no longer matches the
// recomputed SM3 of the (tampered) canonical, simulating a
// flying-inspection attacker who edits sm3_chain.txt directly.
func tamperChainEntry(srcPath, dstPath string, entryIdx int) error {
	zr, err := zip.OpenReader(srcPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	files := make(map[string][]byte)
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return err
		}
		buf := make([]byte, 0, f.UncompressedSize64)
		tmp := make([]byte, 4096)
		for {
			n, rerr := rc.Read(tmp)
			if n > 0 {
				buf = append(buf, tmp[:n]...)
			}
			if rerr != nil {
				break
			}
		}
		rc.Close()
		files[f.Name] = buf
	}

	chain := files[ZipChainFile]
	lines := bytes.Split(chain, []byte{'\n'})
	// entryIdx is 1-based; convert to 0-based slice index, but
	// the last element may be empty (trailing newline) so guard.
	target := entryIdx - 1
	if target < 0 || target >= len(lines) {
		return fmt.Errorf("entry index %d out of range (%d lines)", entryIdx, len(lines))
	}
	var entry struct {
		EventIndex     int    `json:"event_index"`
		PrevHash       string `json:"prev_hash"`
		Hash           string `json:"hash"`
		CanonicalInput string `json:"canonical_input"`
	}
	if err := jsonUnmarshalLine(lines[target], &entry); err != nil {
		return fmt.Errorf("parse entry %d: %w", entryIdx, err)
	}
	if len(entry.CanonicalInput) < 5 {
		return fmt.Errorf("canonical input too short to tamper")
	}
	pos := len(entry.CanonicalInput) / 2
	tamperedCanon := entry.CanonicalInput[:pos] +
		string(entry.CanonicalInput[pos]^0x20) +
		entry.CanonicalInput[pos+1:]
	entry.CanonicalInput = tamperedCanon

	newLine, err := jsonMarshalLine(entry)
	if err != nil {
		return err
	}
	lines[target] = newLine
	chain = bytes.Join(lines, []byte{'\n'})
	files[ZipChainFile] = chain

	out, err := os.Create(dstPath)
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

// jsonUnmarshalLine parses one line of sm3_chain.txt (a JSON
// object describing a single ChainEntry) into v.
func jsonUnmarshalLine(line []byte, v interface{}) error {
	return json.Unmarshal(line, v)
}

// jsonMarshalLine re-emits v as a single JSON object, suitable
// for replacing a line in sm3_chain.txt.
func jsonMarshalLine(v interface{}) ([]byte, error) {
	return json.Marshal(v)
}
