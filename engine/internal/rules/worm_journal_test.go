// Package rules — worm_journal_test.go: end-to-end test of the WORM
// journal contract documented in worm_journal.go.
//
// We test the journal as a black box (Append + Count + ReadAll on a
// real file in t.TempDir) so a future refactor that swaps the
// in-process representation cannot break the audit log shape that
// external auditors grep against.

package rules

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWORMJournal_AppendCountsAndRoundtrips is the headline invariant:
// every Append produces exactly one line; Count and ReadAll agree;
// re-encoding the JSON gives a byte-for-byte stable shape (modulo
// timestamp).
func TestWORMJournal_AppendCountsAndRoundtrips(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rules_worm.jsonl")
	j := NewWORMJournal(path)

	now := time.Date(2026, 7, 8, 14, 32, 18, 0, time.UTC)
	recs := []WORMRecord{
		{
			Timestamp: now, Path: "/abs/rules/transfusion.default.json",
			RuleHash: "abc123", RuleVersion: "v1", RuleVersionOld: "",
			Domain: "transfusion", ProvinceID: "DEFAULT",
			Trigger: TriggerExplicit, OK: true, OperatorPH: "OP-1", DevicePH: "DEV-1",
		},
		{
			Timestamp: now.Add(time.Second), Path: "/abs/rules/transfusion.GD.json",
			RuleHash: "def456", RuleVersion: "v1", RuleVersionOld: "v1",
			Domain: "transfusion", ProvinceID: "GD",
			Trigger: TriggerExplicit, OK: true, OperatorPH: "OP-2",
		},
		{
			Timestamp: now.Add(2 * time.Second), Path: "/abs/rules/icu.default.json",
			RuleHash: "ghi789", RuleVersion: "v1", RuleVersionOld: "",
			Domain: "icu", ProvinceID: "DEFAULT",
			Trigger: TriggerPolling, OK: false,
			ErrSummary: "json: cannot unmarshal string into Go struct field",
		},
	}
	for _, r := range recs {
		if _, err := j.Append(r); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	gotCount, err := j.Count()
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if gotCount != len(recs) {
		t.Errorf("Count = %d, want %d", gotCount, len(recs))
	}

	all, err := j.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(all) != len(recs) {
		t.Fatalf("ReadAll len = %d, want %d", len(all), len(recs))
	}
	for i, r := range all {
		if r.RuleHash != recs[i].RuleHash {
			t.Errorf("record %d RuleHash = %q, want %q", i, r.RuleHash, recs[i].RuleHash)
		}
		if r.RuleVersion != recs[i].RuleVersion {
			t.Errorf("record %d RuleVersion = %q, want %q", i, r.RuleVersion, recs[i].RuleVersion)
		}
		if r.ProvinceID != recs[i].ProvinceID {
			t.Errorf("record %d ProvinceID = %q, want %q", i, r.ProvinceID, recs[i].ProvinceID)
		}
		if r.OK != recs[i].OK {
			t.Errorf("record %d OK = %v, want %v", i, r.OK, recs[i].OK)
		}
		if r.ErrSummary != recs[i].ErrSummary {
			t.Errorf("record %d ErrSummary = %q, want %q", i, r.ErrSummary, recs[i].ErrSummary)
		}
	}
}

// TestWORMJournal_FileIsChmodReadOnly verifies the WORM half of the
// WORM acronym: after Append, the file mode is 0444 so a stray
// `echo > file` cannot truncate the audit log.
func TestWORMJournal_FileIsChmodReadOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rules_worm.jsonl")
	j := NewWORMJournal(path)
	if _, err := j.Append(WORMRecord{Path: "/x", OK: true}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o444 {
		t.Errorf("perm = %o, want 0444 (WORM)", perm)
	}
}

// TestWORMJournal_NilSafe guards the production path where a Loader
// has no journal attached. Append must be a no-op (not a panic, not
// a misleading error).
func TestWORMJournal_NilSafe(t *testing.T) {
	var j *WORMJournal
	if _, err := j.Append(WORMRecord{Path: "/x", OK: true}); err == nil {
		t.Error("Append on nil journal: want error, got nil")
	}

	// Unconfigured (path == "") journal is also an error rather
	// than a silent no-op — it would be too easy to wire up a
	// Loader that "thinks" it has a journal but actually doesn't.
	j2 := NewWORMJournal("")
	if _, err := j2.Append(WORMRecord{Path: "/x", OK: true}); err == nil {
		t.Error("Append on unconfigured journal: want error, got nil")
	}
}

// TestWORMJournal_LongErrSummaryCapped ensures a malformed rule file
// producing a 10 KB parser error doesn't blow the journal line up to
// 10 KB. We cap at 256 chars to keep the journal grep-friendly.
func TestWORMJournal_LongErrSummaryCapped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rules_worm.jsonl")
	j := NewWORMJournal(path)

	long := strings.Repeat("x", 5000)
	if _, err := j.Append(WORMRecord{Path: "/x", OK: false, ErrSummary: long}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	all, err := j.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("ReadAll len = %d, want 1", len(all))
	}
	if len(all[0].ErrSummary) > 256 {
		t.Errorf("ErrSummary len = %d, want <= 256", len(all[0].ErrSummary))
	}
}

// TestWORMJournal_JSONLNewlineDelimited guards the file shape
// invariant. The journal is "one JSON record per line" so
// `grep '^}' rules_worm.jsonl` from a shell terminal should return
// one match per record. This is the "audit log is greppable" property
// the spec promises.
func TestWORMJournal_JSONLNewlineDelimited(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rules_worm.jsonl")
	j := NewWORMJournal(path)
	for i := 0; i < 5; i++ {
		if _, err := j.Append(WORMRecord{Path: "/x", RuleVersion: "v1", OK: true}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) != 5 {
		t.Errorf("line count = %d, want 5", len(lines))
	}
	for i, line := range lines {
		var r WORMRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Errorf("line %d not valid JSON: %v", i, err)
		}
	}
}

// TestWORMJournal_LoaderAttachesAndAppendsOnReload is the
// integration test that ties the WORM journal to the Loader: every
// successful LoadFromFile call appends exactly one record with the
// correct version pair (rule_version_old = previous, rule_version =
// new). Failed loads also append (with ok=false). This is the
// property task #34's spec demands.
func TestWORMJournal_LoaderAttachesAndAppendsOnReload(t *testing.T) {
	dir := t.TempDir()
	journalPath := filepath.Join(dir, "rules_worm.jsonl")
	rulePath := filepath.Join(dir, "transfusion.default.json")

	// A minimal valid rule file. We use the smallest fsm.Rules
	// shape that fsm.LoadRules will accept (the same shape the
	// production rules/*.json files use, trimmed to essentials).
	if err := os.WriteFile(rulePath, []byte(`{
		"domain": "transfusion",
		"province_id": "DEFAULT",
		"version": "v1",
		"max_drift_seconds": 300,
		"required_fields": ["patient_placeholder","event_type","timestamp"],
		"states": ["idle","precheck_done","crossmatch_done","blood_issued","transfusion_start","transfusion_end"],
		"stage_order": ["idle","precheck_done","crossmatch_done","blood_issued","transfusion_start","transfusion_end"],
		"transitions": {
			"idle":            {"precheck": "precheck_done"},
			"precheck_done":   {"crossmatch": "crossmatch_done"},
			"crossmatch_done": {"blood_issued": "blood_issued"},
			"blood_issued":    {"transfusion_start": "transfusion_start"},
			"transfusion_start":{"transfusion_end": "transfusion_end"}
		},
		"severity": {"premature": 2, "out_of_order": 2, "missing": 3, "timestamp_drift": 1, "data_blank": 1}
	}`), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	loader := NewLoader("transfusion", "DEFAULT")
	journal := NewWORMJournal(journalPath)
	loader.SetWORMJournal(journal)
	loader.SetOperator("OP-ADMIN-007")
	loader.SetDevice("DEV-WORKSTATION-1")

	// First load: no previous version.
	if err := loader.LoadFromFile(rulePath); err != nil {
		t.Fatalf("LoadFromFile #1: %v", err)
	}

	// Bump the version on disk and reload.
	if err := os.WriteFile(rulePath, []byte(`{
		"domain": "transfusion",
		"province_id": "DEFAULT",
		"version": "v2",
		"max_drift_seconds": 300,
		"required_fields": ["patient_placeholder","event_type","timestamp"],
		"states": ["idle","precheck_done","crossmatch_done","blood_issued","transfusion_start","transfusion_end"],
		"stage_order": ["idle","precheck_done","crossmatch_done","blood_issued","transfusion_start","transfusion_end"],
		"transitions": {
			"idle":            {"precheck": "precheck_done"},
			"precheck_done":   {"crossmatch": "crossmatch_done"},
			"crossmatch_done": {"blood_issued": "blood_issued"},
			"blood_issued":    {"transfusion_start": "transfusion_start"},
			"transfusion_start":{"transfusion_end": "transfusion_end"}
		},
		"severity": {"premature": 2, "out_of_order": 2, "missing": 3, "timestamp_drift": 1, "data_blank": 1}
	}`), 0o644); err != nil {
		t.Fatalf("WriteFile v2: %v", err)
	}
	if err := loader.LoadFromFile(rulePath); err != nil {
		t.Fatalf("LoadFromFile #2: %v", err)
	}

	// Failed load: malformed JSON, then re-attempt succeeds.
	if err := os.WriteFile(rulePath, []byte(`{not-valid-json`), 0o644); err != nil {
		t.Fatalf("WriteFile bad: %v", err)
	}
	if err := loader.LoadFromFile(rulePath); err == nil {
		t.Error("LoadFromFile on malformed: want error, got nil")
	}

	all, err := journal.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("WORM record count = %d, want 3 (1 first OK + 1 second OK + 1 fail)", len(all))
	}

	// Record 1: first load, no previous version.
	if all[0].RuleVersionOld != "" {
		t.Errorf("record 0 RuleVersionOld = %q, want empty (first load)", all[0].RuleVersionOld)
	}
	if all[0].RuleVersion != "v1" {
		t.Errorf("record 0 RuleVersion = %q, want v1", all[0].RuleVersion)
	}
	if !all[0].OK {
		t.Errorf("record 0 OK = false, want true")
	}

	// Record 2: reload from v1 → v2.
	if all[1].RuleVersionOld != "v1" {
		t.Errorf("record 1 RuleVersionOld = %q, want v1", all[1].RuleVersionOld)
	}
	if all[1].RuleVersion != "v2" {
		t.Errorf("record 1 RuleVersion = %q, want v2", all[1].RuleVersion)
	}
	if !all[1].OK {
		t.Errorf("record 1 OK = false, want true")
	}

	// Record 3: failed load (malformed JSON).
	if all[2].OK {
		t.Errorf("record 2 OK = true, want false")
	}
	if all[2].ErrSummary == "" {
		t.Errorf("record 2 ErrSummary empty; want parser error")
	}
	if all[2].RuleVersion != "" {
		t.Errorf("record 2 RuleVersion = %q, want empty (parse failed before version read)", all[2].RuleVersion)
	}
	if all[2].RuleVersionOld != "v2" {
		t.Errorf("record 2 RuleVersionOld = %q, want v2 (the version in effect when the load was attempted)", all[2].RuleVersionOld)
	}

	// Operator / device stamps survive across records.
	for i, r := range all {
		if r.OperatorPH != "OP-ADMIN-007" {
			t.Errorf("record %d OperatorPH = %q, want OP-ADMIN-007", i, r.OperatorPH)
		}
		if r.DevicePH != "DEV-WORKSTATION-1" {
			t.Errorf("record %d DevicePH = %q, want DEV-WORKSTATION-1", i, r.DevicePH)
		}
	}
}

// TestWORMJournal_NoJournalNoFilesystemIO confirms that a Loader
// without a journal attached is a no-op filesystem-wise: it must
// not create the journal file, not touch the data/ directory, and
// not error. This keeps unit tests in other packages fast.
func TestWORMJournal_NoJournalNoFilesystemIO(t *testing.T) {
	dir := t.TempDir()
	loader := NewLoader("transfusion", "DEFAULT")
	// Deliberately do NOT call SetWORMJournal.

	rulePath := filepath.Join(dir, "transfusion.default.json")
	if err := os.WriteFile(rulePath, []byte(`{
		"domain": "transfusion",
		"province_id": "DEFAULT",
		"version": "v1",
		"max_drift_seconds": 300,
		"required_fields": ["patient_placeholder","event_type","timestamp"],
		"states": ["idle","precheck_done","crossmatch_done","blood_issued","transfusion_start","transfusion_end"],
		"stage_order": ["idle","precheck_done","crossmatch_done","blood_issued","transfusion_start","transfusion_end"],
		"transitions": {
			"idle":            {"precheck": "precheck_done"},
			"precheck_done":   {"crossmatch": "crossmatch_done"},
			"crossmatch_done": {"blood_issued": "blood_issued"},
			"blood_issued":    {"transfusion_start": "transfusion_start"},
			"transfusion_start":{"transfusion_end": "transfusion_end"}
		},
		"severity": {"premature": 2, "out_of_order": 2, "missing": 3, "timestamp_drift": 1, "data_blank": 1}
	}`), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := loader.LoadFromFile(rulePath); err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}

	// The dir must contain only the rule file we created — no
	// data/ subdirectory, no rules_worm.jsonl.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("dir entries = %d, want 1 (no WORM file should be created)", len(entries))
	}
}

// TestHashFile_KnownVectors sanity-checks hashFile against two
// trivially-known SHA-256 digests: empty input and "abc".
func TestHashFile_KnownVectors(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatalf("WriteFile empty: %v", err)
	}
	got, err := hashFile(empty)
	if err != nil {
		t.Fatalf("hashFile empty: %v", err)
	}
	const wantEmpty = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if got != wantEmpty {
		t.Errorf("empty hash = %s, want %s", got, wantEmpty)
	}

	abc := filepath.Join(dir, "abc")
	if err := os.WriteFile(abc, []byte("abc"), 0o644); err != nil {
		t.Fatalf("WriteFile abc: %v", err)
	}
	got, err = hashFile(abc)
	if err != nil {
		t.Fatalf("hashFile abc: %v", err)
	}
	const wantAbc = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got != wantAbc {
		t.Errorf("abc hash = %s, want %s", got, wantAbc)
	}
}
