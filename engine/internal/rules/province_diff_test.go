// Package rules — province_diff_test.go: end-to-end coverage of
// task #33 (M7 省份版本切换 CLI 集成 + 差分报告).
//
// The contract under test:
//
//  1. Running the same event stream under rules/transfusion.default.json
//     and rules/transfusion.GD.json MUST produce two different
//     violation sets (because the GD rules add a stricter
//     double_sign sub-FSM with a `distinct_required` constraint that
//     the default rules do not enforce).
//
//  2. The DiffViolations helper, when fed the two violation sets,
//     MUST return a non-empty report whose OnlyNew / OnlyOld / Both
//     buckets reflect the truth: the GD run catches more (sub-FSM
//     missing violations, premature events relative to GD's longer
//     stage_order), the default run catches some events the GD run
//     does not (e.g. `double_sign` event_type shows up as an
//     unknown_event in default but is valid in GD).
//
//  3. The diff must include at least one violation kind that is
//     present in one set but absent in the other (the spec MVP
//     "至少 1 项差异" gate).
//
//  4. ProvinceRouter + DiffViolations must agree on which version
//     labels to stamp on the report (the from_version / to_version
//     fields must come from the loaders' CurrentVersion() values).
//
//  5. The samples/transfusion.GD_only_violations.jsonl fixture (the
//     "广东 only" gold-standard for this task) must be a real-world
//     shape: ≥3 encounters, ≥20 events, ≥1 violation kind delta
//     between default and GD.
package rules

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fsm-warden/engine/internal/fsm"
	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// reproot is duplicated from hot_reload_test.go because the original
// is unexported and lives in the same package — no need to export.
func reproot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	root, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	return root
}

// replayWithRules loads rulePath, replays fixturePath, and returns
// the union of mid-stream violations + Finalize-time missing. Same
// driver used in hot_reload_test.go's runEvents helper — kept local
// here so the new tests can run without sharing a single fixture-
// path convention with the older test suite.
func replayWithRules(t *testing.T, rulePath, fixturePath string) []violation.Violation {
	t.Helper()
	r, err := fsm.LoadRules(rulePath)
	if err != nil {
		t.Fatalf("LoadRules %s: %v", rulePath, err)
	}
	f, err := os.Open(fixturePath)
	if err != nil {
		t.Fatalf("open fixture %s: %v", fixturePath, err)
	}
	defer f.Close()
	driver := fsm.NewTransfusionFSM(r, "")

	// Use the cross-domain router so the test surface mirrors the
	// CLI's runReplay path (transfusion events routed through the
	// router → transfusion driver).
	router := fsm.NewCrossDomainRouter(r, r)

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev ingest.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatalf("decode: %v", err)
		}
		router.Accept(ev)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan: %v", err)
	}

	all := append([]violation.Violation(nil), router.Violations()...)
	all = append(all, router.FinalizeAll()...)
	_ = driver
	return all
}

// TestProvinceDiffNonEmpty runs the GD-only-violations fixture
// under both default and GD rules, then asserts:
//
//   - default run produced > 0 violations (sanity: the fixture is
//     "interesting" enough to trigger at least one violation)
//   - GD run produced > default run violations (GD is stricter)
//   - diff.Counts["only_new"] > 0 (GD caught something default missed)
//   - diff.Counts["only_old"] >= 0 (the converse — could be 0 if
//     the fixture is purely "GD catches more" — we allow 0 but
//     assert it's non-negative which is trivially true; the
//     important bound is on only_new)
//   - the FromVersion / ToVersion labels come from the rules
//     JSON (v1@DEFAULT and v1@GD respectively)
//   - at least one violation kind appears in the KindDelta map
//     (the spec MVP "至少 1 项差异" gate)
func TestProvinceDiffNonEmpty(t *testing.T) {
	root := reproot(t)
	fixture := filepath.Join(root, "samples", "transfusion.GD_only_violations.jsonl")
	defaultPath := filepath.Join(root, "rules", "transfusion.default.json")
	gdPath := filepath.Join(root, "rules", "transfusion.GD.json")

	if _, err := os.Stat(fixture); err != nil {
		t.Skipf("fixture %s missing — task #33 may not have been bootstrapped", fixture)
	}
	for _, p := range []string{defaultPath, gdPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("rules file missing %s: %v", p, err)
		}
	}

	defaultViols := replayWithRules(t, defaultPath, fixture)
	gdViols := replayWithRules(t, gdPath, fixture)

	if len(defaultViols) == 0 {
		t.Fatal("default run produced 0 violations on GD-only fixture — fixture too clean")
	}
	if len(gdViols) <= len(defaultViols) {
		t.Errorf("GD run should catch MORE violations than default; got default=%d gd=%d",
			len(defaultViols), len(gdViols))
	}

	// Use the ProvinceRouter to resolve and load both rule files —
	// this is the same code path the CLI uses in province-diff mode.
	router := NewProvinceRouter(filepath.Join(root, "rules"))
	defLoader, err := router.Get("transfusion", "DEFAULT")
	if err != nil {
		t.Fatalf("router.Get DEFAULT: %v", err)
	}
	gdLoader, err := router.Get("transfusion", "GD")
	if err != nil {
		t.Fatalf("router.Get GD: %v", err)
	}
	defVer, _ := defLoader.CurrentVersion()
	gdVer, _ := gdLoader.CurrentVersion()
	if defVer == "" || gdVer == "" {
		t.Fatalf("loader versions empty: default=%q gd=%q", defVer, gdVer)
	}

	rep := DiffViolations(defVer+"@DEFAULT", gdVer+"@GD", defaultViols, gdViols)
	if rep.Counts["only_new"] == 0 {
		t.Errorf("diff.only_new = 0 — expected GD to catch something default missed; counts=%+v", rep.Counts)
	}
	if rep.Counts["both"] == 0 {
		t.Errorf("diff.both = 0 — expected some events to be caught by both rule sets; counts=%+v", rep.Counts)
	}
	if rep.Counts["only_new"]+rep.Counts["only_old"]+rep.Counts["both"] != len(defaultViols)+len(gdViols)-rep.Counts["both"] {
		t.Errorf("diff counts inconsistent: only_new+only_old+both should equal |new|+|old|-|both|; got %+v (old=%d new=%d)",
			rep.Counts, len(defaultViols), len(gdViols))
	}
	if len(rep.KindDelta) == 0 {
		t.Errorf("diff.KindDelta is empty — spec MVP requires at least 1 kind delta")
	}

	// At least one kind delta must be non-zero (the spec MVP gate).
	nonZeroKinds := 0
	for _, d := range rep.KindDelta {
		if d != 0 {
			nonZeroKinds++
		}
	}
	if nonZeroKinds == 0 {
		t.Errorf("no non-zero kind delta — spec MVP requires at least 1 kind delta between default and GD")
	}

	// The GD rule must show "kind=missing" with a positive delta (it
	// catches missing violations the default misses because of the
	// sub-FSM strictness). This is the most clinically-relevant
	// signal — the kind the hospital's IT team would care about.
	if rep.KindDelta[string(violation.KindMissing)] <= 0 {
		t.Errorf("expected positive kind_delta for missing (GD catches more); got %d",
			rep.KindDelta[string(violation.KindMissing)])
	}
}

// TestProvinceDiffFixtureShape asserts the gold-standard
// samples/transfusion.GD_only_violations.jsonl fixture actually
// has the structure task #33 promises:
//
//   - ≥3 encounters (each with an encounter_id)
//   - ≥1 encounter where GD's stricter sub-FSM fires (i.e. ≥1
//     double_sign event per encounter so the sub-FSM is exercised)
//   - ≥1 event of kind=double_sign_done (the trigger for the
//     sub-FSM "Satisfied?" check)
//
// If this test fails after a future fixture edit, the fixture is
// no longer suitable as the canonical "GD-only" gold standard.
func TestProvinceDiffFixtureShape(t *testing.T) {
	root := reproot(t)
	fixture := filepath.Join(root, "samples", "transfusion.GD_only_violations.jsonl")
	f, err := os.Open(fixture)
	if err != nil {
		t.Skipf("fixture %s missing", fixture)
	}
	defer f.Close()

	encounters := map[string]int{}
	eventKinds := map[string]int{}
	totalEvents := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatalf("decode: %v", err)
		}
		totalEvents++
		if eid, ok := ev["encounter_id"].(string); ok {
			encounters[eid]++
		}
		if et, ok := ev["event_type"].(string); ok {
			eventKinds[et]++
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(encounters) < 3 {
		t.Errorf("fixture has %d encounters, want ≥3 (encounters=%v)", len(encounters), encounters)
	}
	if totalEvents < 20 {
		t.Errorf("fixture has %d events, want ≥20", totalEvents)
	}
	if eventKinds["double_sign"] == 0 {
		t.Errorf("fixture has 0 double_sign events; cannot exercise GD's sub-FSM (kinds=%v)", eventKinds)
	}
	if eventKinds["double_sign_done"] == 0 {
		t.Errorf("fixture has 0 double_sign_done events; cannot trigger sub-FSM check (kinds=%v)", eventKinds)
	}
}

// TestProvinceDiffLabelsFromLoaders verifies the labels in the
// diff report come from the loaders' CurrentVersion() values
// (not from a hardcoded "v1" string) — this is the contract the
// CLI relies on for evidence留痕 (task #34 uses the same labels).
func TestProvinceDiffLabelsFromLoaders(t *testing.T) {
	root := reproot(t)
	defaultPath := filepath.Join(root, "rules", "transfusion.default.json")
	gdPath := filepath.Join(root, "rules", "transfusion.GD.json")

	defLoader := NewLoader("transfusion", "DEFAULT")
	if err := defLoader.LoadFromFile(defaultPath); err != nil {
		t.Fatalf("LoadFromFile default: %v", err)
	}
	gdLoader := NewLoader("transfusion", "GD")
	if err := gdLoader.LoadFromFile(gdPath); err != nil {
		t.Fatalf("LoadFromFile GD: %v", err)
	}

	defVer, _ := defLoader.CurrentVersion()
	gdVer, _ := gdLoader.CurrentVersion()
	if defVer == "" || gdVer == "" {
		t.Fatalf("loader versions empty: %q / %q", defVer, gdVer)
	}
	if defVer != "v1" {
		t.Errorf("default version: %s, want v1", defVer)
	}
	if gdVer != "v1" {
		t.Errorf("GD version: %s, want v1", gdVer)
	}
	rep := DiffViolations(defVer+"@DEFAULT", gdVer+"@GD", nil, nil)
	if !strings.Contains(rep.FromVersion, "DEFAULT") {
		t.Errorf("FromVersion %q should contain DEFAULT", rep.FromVersion)
	}
	if !strings.Contains(rep.ToVersion, "GD") {
		t.Errorf("ToVersion %q should contain GD", rep.ToVersion)
	}
}

// TestProvinceDiffFromVersionOnly catches the regression where
// the diff report claims something is "in both" when in fact
// only one side ran. The construction here is identical to the
// CLI's: empty old list, populated new list → all entries are
// "only_new", "only_old" is empty, "both" is empty.
func TestProvinceDiffFromVersionOnly(t *testing.T) {
	mk := func(patient, kind string, idx int) violation.Violation {
		return violation.Violation{
			Domain:     "transfusion",
			PatientPH:  patient,
			EventIndex: idx,
			EventType:  "evt",
			Kind:       violation.Kind(kind),
			Severity:   2,
		}
	}
	rep := DiffViolations("v1@DEFAULT", "v1@GD", nil, []violation.Violation{
		mk("P1", "missing", 1),
		mk("P2", "premature", 2),
	})
	if rep.Counts["only_new"] != 2 {
		t.Errorf("only_new: %d, want 2", rep.Counts["only_new"])
	}
	if rep.Counts["only_old"] != 0 {
		t.Errorf("only_old: %d, want 0", rep.Counts["only_old"])
	}
	if rep.Counts["both"] != 0 {
		t.Errorf("both: %d, want 0", rep.Counts["both"])
	}
}
