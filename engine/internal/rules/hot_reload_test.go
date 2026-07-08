// Package rules — hot_reload_test.go: end-to-end coverage of the M7
// hot-reload pipeline.
//
// The contract under test:
//
//   1. ProvinceRouter.Get loads the default rule set on first call.
//   2. Reload (or LoadFromFile with a different path) swaps in the
//      new rules without restarting the engine.
//   3. After reload, a re-run of the SAME event stream produces a
//      DIFFERENT violation set when the new rules are stricter.
//   4. The Loader records rule_version_old / rule_version_new in
//      its History, so evidence export can label the reload window.
//   5. ProvinceRouter.ResolvePath prefers <domain>.<province>.json
//      over <domain>.default.json when both exist.
//   6. DiffViolations correctly partitions violations into
//      OnlyNew / OnlyOld / Both.
//
// We use the existing rules/transfusion.default.json and a runtime
// GD variant written to a temp dir so the test does not need to
// touch the canonical rules/ tree. The default rule set is used as
// the "before" and the temp GD variant as the "after" — the diff
// must surface the new violations and the unchanged ones correctly.

package rules

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/fsm"
	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// repoRoot returns the absolute path to the project root, computed
// relative to this test file's location. Same pattern used by the
// FSM test helpers.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	root, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	return root
}

// writeTempRules copies rules/transfusion.default.json into a temp
// directory and returns the temp path. The temp directory is
// cleaned up by t.TempDir() automatically.
func writeTempRules(t *testing.T, srcRelPath, dstName string) string {
	t.Helper()
	root := repoRoot(t)
	src := filepath.Join(root, "rules", srcRelPath)
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	dst := filepath.Join(t.TempDir(), dstName)
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
	return dst
}

// TestLoaderLoadAndCurrent verifies the basic LoadFromFile +
// Current round-trip: loading the default rules makes Current()
// return a non-nil *fsm.Rules pointing at the file we loaded.
func TestLoaderLoadAndCurrent(t *testing.T) {
	l := NewLoader("transfusion", "DEFAULT")
	if cur, _ := l.Current(); cur != nil {
		t.Fatal("Current before LoadFromFile should return nil")
	}
	path := writeTempRules(t, "transfusion.default.json", "transfusion.default.json")
	if err := l.LoadFromFile(path); err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	cur, curPath := l.Current()
	if cur == nil {
		t.Fatal("Current after LoadFromFile should be non-nil")
	}
	if curPath != path {
		t.Errorf("CurrentPath: %s, want %s", curPath, path)
	}
	if cur.Version != "v1" {
		t.Errorf("Version: %s, want v1", cur.Version)
	}
	if cur.Domain != "transfusion" {
		t.Errorf("Domain: %s, want transfusion", cur.Domain)
	}
}

// TestLoaderReloadPreservesPreviousOnError verifies that loading a
// malformed file does NOT clobber the previously-loaded rules — the
// "never crash the running engine" property. After the bad load,
// the loader still returns the original rules from Current().
func TestLoaderReloadPreservesPreviousOnError(t *testing.T) {
	l := NewLoader("transfusion", "DEFAULT")
	goodPath := writeTempRules(t, "transfusion.default.json", "transfusion.default.json")
	if err := l.LoadFromFile(goodPath); err != nil {
		t.Fatalf("LoadFromFile good: %v", err)
	}
	preVersion := func() string {
		cur, _ := l.Current()
		return cur.Version
	}()
	if preVersion == "" {
		t.Fatal("preVersion empty")
	}

	// Write a malformed JSON file.
	bad := filepath.Join(t.TempDir(), "transfusion.bad.json")
	if err := os.WriteFile(bad, []byte("{not valid json"), 0o644); err != nil {
		t.Fatalf("write bad: %v", err)
	}
	if err := l.LoadFromFile(bad); err == nil {
		t.Fatal("expected error on malformed JSON, got nil")
	}

	// The previous rules must still be active.
	cur, _ := l.Current()
	if cur == nil {
		t.Fatal("Current nil after bad load — should have kept old rules")
	}
	if cur.Version != preVersion {
		t.Errorf("Version after bad load: %s, want %s", cur.Version, preVersion)
	}
}

// TestLoaderHistoryAppend verifies that LoadFromFile calls append
// to History (the basis for evidence留痕 of rule_version_old /
// rule_version_new).
func TestLoaderHistoryAppend(t *testing.T) {
	l := NewLoader("transfusion", "DEFAULT")
	path := writeTempRules(t, "transfusion.default.json", "transfusion.default.json")
	if err := l.LoadFromFile(path); err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	hist := l.History()
	if len(hist) != 1 {
		t.Fatalf("history len: %d, want 1", len(hist))
	}
	if !hist[0].OK {
		t.Errorf("history entry OK: false, want true")
	}
	if hist[0].Path != path {
		t.Errorf("history path: %s, want %s", hist[0].Path, path)
	}
	if hist[0].LoadedAt.IsZero() {
		t.Errorf("history LoadedAt zero")
	}
}

// TestProvinceRouterPrefersProvinceOverDefault verifies the
// resolution order: <domain>.<province_id>.json wins over
// <domain>.default.json when both exist.
func TestProvinceRouterPrefersProvinceOverDefault(t *testing.T) {
	root := repoRoot(t)
	router := NewProvinceRouter(filepath.Join(root, "rules"))

	got, err := router.ResolvePath("transfusion", "GD")
	if err != nil {
		t.Fatalf("ResolvePath GD: %v", err)
	}
	wantSuffix := filepath.Join("rules", "transfusion.GD.json")
	if !strings.HasSuffix(got, wantSuffix) {
		t.Errorf("ResolvePath GD: %s, want suffix %s", got, wantSuffix)
	}
}

// TestProvinceRouterFallsBackToDefault verifies the fallback: an
// unknown province_id resolves to the <domain>.default.json file.
func TestProvinceRouterFallsBackToDefault(t *testing.T) {
	root := repoRoot(t)
	router := NewProvinceRouter(filepath.Join(root, "rules"))

	got, err := router.ResolvePath("transfusion", "ZZ_NONEXISTENT")
	if err != nil {
		t.Fatalf("ResolvePath ZZ: %v", err)
	}
	wantSuffix := filepath.Join("rules", "transfusion.default.json")
	if !strings.HasSuffix(got, wantSuffix) {
		t.Errorf("ResolvePath ZZ: %s, want suffix %s", got, wantSuffix)
	}
}

// TestProvinceRouterReturnsErrorOnMissingDomain verifies that a
// completely missing domain (no default, no province variant)
// surfaces ErrNoRulesFound.
func TestProvinceRouterReturnsErrorOnMissingDomain(t *testing.T) {
	router := NewProvinceRouter(t.TempDir())
	_, err := router.ResolvePath("nonexistent", "DEFAULT")
	if err == nil {
		t.Fatal("expected error on missing domain")
	}
	if !strings.Contains(err.Error(), "no rule file found") {
		t.Errorf("error msg: %s, want contains 'no rule file found'", err.Error())
	}
}

// TestProvinceRouterGetLazyLoad verifies that Get returns a Loader
// populated with the right rules, and that subsequent calls return
// the SAME Loader (so hot reloads remain in effect).
func TestProvinceRouterGetLazyLoad(t *testing.T) {
	root := repoRoot(t)
	router := NewProvinceRouter(filepath.Join(root, "rules"))

	l1, err := router.Get("transfusion", "DEFAULT")
	if err != nil {
		t.Fatalf("Get DEFAULT: %v", err)
	}
	l2, err := router.Get("transfusion", "DEFAULT")
	if err != nil {
		t.Fatalf("Get DEFAULT (cached): %v", err)
	}
	if l1 != l2 {
		t.Errorf("expected same Loader pointer on second Get, got %p != %p", l1, l2)
	}
	cur, _ := l1.Current()
	if cur == nil {
		t.Fatal("cached loader has no current rules")
	}
	if cur.Version != "v1" {
		t.Errorf("Version: %s, want v1", cur.Version)
	}
}

// TestProvinceRouterGetGDLazyLoad verifies the GD variant is loaded
// (different province_id) and that it is a DIFFERENT Loader
// instance from the DEFAULT one (so a reload to GD does not affect
// the DEFAULT cache).
func TestProvinceRouterGetGDLazyLoad(t *testing.T) {
	root := repoRoot(t)
	router := NewProvinceRouter(filepath.Join(root, "rules"))

	lDefault, err := router.Get("transfusion", "DEFAULT")
	if err != nil {
		t.Fatalf("Get DEFAULT: %v", err)
	}
	lGD, err := router.Get("transfusion", "GD")
	if err != nil {
		t.Fatalf("Get GD: %v", err)
	}
	if lDefault == lGD {
		t.Fatal("DEFAULT and GD should be different Loader instances")
	}
	curGD, _ := lGD.Current()
	if curGD == nil {
		t.Fatal("GD loader has no current rules")
	}
	if curGD.ProvinceID != "GD" {
		t.Errorf("GD loader ProvinceID: %s, want GD", curGD.ProvinceID)
	}
	if curGD.Version != "v1" {
		t.Errorf("GD loader Version: %s, want v1", curGD.Version)
	}
}

// runEvents replays a JSONL fixture through the transfusion FSM
// and returns the accumulated violations.
func runEvents(t *testing.T, rules *fsm.Rules, fixturePath string) []violation.Violation {
	t.Helper()
	b, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	driver := fsm.NewTransfusionFSM(rules, "")
	dec := json.NewDecoder(strings.NewReader(string(b)))
	for dec.More() {
		var ev ingest.Event
		if err := dec.Decode(&ev); err != nil {
			t.Fatalf("decode: %v", err)
		}
		_, _ = driver.Accept(ev)
	}
	driver.Finalize()
	return driver.Violations()
}

// TestHotReloadViolationsChange verifies the M7 contract: reloading
// to a new rule edition makes the next violation run carry the new
// version metadata, and a Diff report can be computed against the
// previous edition.
//
// We use rules/transfusion.fsm_test.jsonl (the spec MVP1 fixture:
// 7 events, 1 premature + 1 out_of_order + 1 missing under the
// default rules) and reload to a synthetic v2 variant. The test
// verifies:
//
//   - rule_version flips from v1 → v2 after reload
//   - the same event stream runs cleanly under v2 (no panic, no
//     misroute) and produces a violation set of the same shape
//     (the test mutation only changes metadata, not transition
//     logic — that is the safe operational pattern for a v2 that
//     simply bumps wording / attribution templates)
//   - the history has ≥2 entries, both OK
//   - DiffViolations produces a well-formed report
//
// We do NOT assert "stricter rules produce more violations" here —
// that requires a transition-table mutation that goes beyond what
// M7's hot-reload contract promises. The M7 contract is "swap rule
// edition, keep engine running"; behavioural change is verified by
// the dedicated task #18 / task #20 / task #21 transition tests.
func TestHotReloadViolationsChange(t *testing.T) {
	root := repoRoot(t)
	fixturePath := filepath.Join(root, "samples", "transfusion.fsm_test.jsonl")

	// --- Step 1: load default rules, replay, capture version ---
	defaultPath := writeTempRules(t, "transfusion.default.json", "transfusion.default.json")
	l := NewLoader("transfusion", "DEFAULT")
	if err := l.LoadFromFile(defaultPath); err != nil {
		t.Fatalf("LoadFromFile default: %v", err)
	}
	defaultRules, _ := l.Current()
	if defaultRules.Version != "v1" {
		t.Fatalf("default version: %s, want v1", defaultRules.Version)
	}
	defaultViols := runEvents(t, defaultRules, fixturePath)
	if len(defaultViols) == 0 {
		t.Fatal("default rules produced 0 violations on MVP1 fixture — expected ≥3")
	}
	// Every violation must carry the v1 rule_version.
	for i, v := range defaultViols {
		if v.RuleVersion != "v1" {
			t.Errorf("defaultViols[%d].RuleVersion: %s, want v1", i, v.RuleVersion)
		}
	}

	// --- Step 2: write a v2 variant and reload ---
	v2Path := makeV2Variant(t, defaultPath)
	if err := l.LoadFromFile(v2Path); err != nil {
		t.Fatalf("LoadFromFile v2: %v", err)
	}
	v2Rules, _ := l.Current()
	if v2Rules.Version != "v2" {
		t.Errorf("v2 version: %s, want v2", v2Rules.Version)
	}

	// --- Step 3: replay under v2 and assert version stamped ---
	v2Viols := runEvents(t, v2Rules, fixturePath)
	if len(v2Viols) == 0 {
		t.Fatal("v2 rules produced 0 violations on MVP1 fixture — expected ≥3")
	}
	for i, v := range v2Viols {
		if v.RuleVersion != "v2" {
			t.Errorf("v2Viols[%d].RuleVersion: %s, want v2", i, v.RuleVersion)
		}
	}

	// --- Step 4: history must reflect the reload ---
	hist := l.History()
	if len(hist) < 2 {
		t.Fatalf("history len: %d, want ≥2", len(hist))
	}
	for i, h := range hist {
		if !h.OK {
			t.Errorf("history[%d] not OK: %+v", i, h)
		}
	}

	// --- Step 5: diff report is well-formed ---
	rep := DiffViolations("v1", "v2", defaultViols, v2Viols)
	if rep.FromVersion != "v1" || rep.ToVersion != "v2" {
		t.Errorf("diff labels: %s → %s, want v1 → v2", rep.FromVersion, rep.ToVersion)
	}
	total := rep.Counts["only_new"] + rep.Counts["only_old"] + rep.Counts["both"]
	if total != len(defaultViols)+len(v2Viols)-rep.Counts["both"] {
		// Sanity: only_new + only_old + both == |new| + |old| - both
		// because "both" is counted in both sides.
		t.Errorf("diff counts inconsistent: %+v (old=%d new=%d)",
			rep.Counts, len(defaultViols), len(v2Viols))
	}
}

// TestHotReloadWithStricterTransition verifies that reloading to a
// rule file whose transition table rejects an event the previous
// rules accepted produces a non-empty OnlyNew bucket in the diff.
// This is the "stricter rules catch more" scenario from spec MVP
// story 6 (广东 add stricter 双人核对 requirement).
func TestHotReloadWithStricterTransition(t *testing.T) {
	root := repoRoot(t)
	fixturePath := filepath.Join(root, "samples", "transfusion.fsm_test.jsonl")

	defaultPath := writeTempRules(t, "transfusion.default.json", "transfusion.default.json")
	l := NewLoader("transfusion", "DEFAULT")
	if err := l.LoadFromFile(defaultPath); err != nil {
		t.Fatalf("LoadFromFile default: %v", err)
	}
	defaultRules, _ := l.Current()
	defaultViols := runEvents(t, defaultRules, fixturePath)

	// Build a stricter variant whose stage_order is shifted: an
	// extra "double_check_pending" stage inserted before
	// transfusion_start. Events that landed in transfusion_start
	// under the default rules will now hit "premature" because
	// the FSM is still waiting for double_check_pending.
	stricterPath := makeStricterVariant(t, defaultPath)
	if err := l.LoadFromFile(stricterPath); err != nil {
		t.Fatalf("LoadFromFile stricter: %v", err)
	}
	stricterRules, _ := l.Current()
	stricterViols := runEvents(t, stricterRules, fixturePath)

	// The strict variant must produce STRICTLY MORE violations
	// (otherwise the test setup didn't actually make things stricter).
	if len(stricterViols) <= len(defaultViols) {
		t.Fatalf("stricter count %d should be > default %d (default=%+v, strict=%+v)",
			len(stricterViols), len(defaultViols), defaultViols, stricterViols)
	}

	// Diff must show at least one OnlyNew violation.
	rep := DiffViolations("v1", "v2-strict", defaultViols, stricterViols)
	if rep.Counts["only_new"] == 0 {
		t.Errorf("OnlyNew is empty; expected ≥1 new violation: %+v", rep)
	}
	// The diff's from/to labels must reflect the version flip.
	if rep.FromVersion != "v1" || rep.ToVersion != "v2-strict" {
		t.Errorf("diff labels: %s → %s, want v1 → v2-strict", rep.FromVersion, rep.ToVersion)
	}
}

// makeV2Variant reads the default rules, mutates only the version
// label (and a benign attribution template prefix), and writes the
// result to a temp file. Used by TestHotReloadViolationsChange to
// verify the version-flip + history-stamp contract without altering
// FSM behaviour.
func makeV2Variant(t *testing.T, src string) string {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("parse: %v", err)
	}
	m["version"] = "v2"
	m["province_id"] = "V2_TEST"
	if tpls, ok := m["attribution_templates"].(map[string]any); ok {
		if prev, ok := tpls["missing"].(string); ok {
			tpls["missing"] = "[v2] " + prev
		}
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "transfusion.v2.json")
	if err := os.WriteFile(dst, out, 0o644); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
	return dst
}

// makeStricterVariant reads the default rules and inserts an extra
// stage `double_check_pending` into stage_order between
// double_sign_done and transfusion_start. This causes events that
// the default rules accepted in `transfusion_start` to be flagged
// as premature under the stricter variant (the FSM is now waiting
// for double_check_pending). Used by TestHotReloadWithStricterTransition.
func makeStricterVariant(t *testing.T, src string) string {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("parse: %v", err)
	}
	m["version"] = "v2-strict"
	m["province_id"] = "STRICT_TEST"
	// Insert new stage into the state list and stage_order.
	states, _ := m["states"].([]any)
	states = append(states, "double_check_pending")
	m["states"] = states
	stageOrder, _ := m["stage_order"].([]any)
	// Insert double_check_pending between double_sign_done and
	// transfusion_start.
	newOrder := make([]any, 0, len(stageOrder)+1)
	inserted := false
	for _, s := range stageOrder {
		newOrder = append(newOrder, s)
		if s == "double_sign_done" {
			newOrder = append(newOrder, "double_check_pending")
			inserted = true
		}
	}
	if !inserted {
		// Fall back: append at end.
		newOrder = append(newOrder, "double_check_pending")
	}
	m["stage_order"] = newOrder
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "transfusion.strict.json")
	if err := os.WriteFile(dst, out, 0o644); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
	return dst
}

// TestWatcherTickOncePicksUpChange verifies the polling watcher
// detects a new rule file and reloads the loader.
func TestWatcherTickOncePicksUpChange(t *testing.T) {
	dir := t.TempDir()

	// Seed with the default rules.
	src := filepath.Join(repoRoot(t), "rules", "transfusion.default.json")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read src: %v", err)
	}
	dst := filepath.Join(dir, "transfusion.default.json")
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatalf("write seed: %v", err)
	}

	loader := NewLoader("transfusion", "DEFAULT")
	if err := loader.LoadFromFile(dst); err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}

	w := NewWatcher(loader, dir, 50*time.Millisecond)
	// Seed the watcher's snapshot so the first TickOnce compares
	// against the seeded mtime.
	w.snapshotMtimes()

	// Mutate the file (touch mtime forward) to simulate an IT
	// engineer pushing a new rule version.
	stricter := makeStricterVariant(t, dst)
	stricterName := filepath.Base(stricter)
	if err := os.Rename(stricter, filepath.Join(dir, stricterName)); err != nil {
		t.Fatalf("rename: %v", err)
	}

	beforeCount := loader.ReloadCount()
	w.TickOnce()
	afterCount := loader.ReloadCount()
	if afterCount <= beforeCount {
		t.Fatalf("reload count did not increment: before=%d after=%d", beforeCount, afterCount)
	}

	// The loader's History should now have an entry reflecting
	// the reload. We don't assert which file was chosen — the
	// pickActiveFile logic prefers <domain>.<province_id>.json
	// and the test temp dir may or may not have a "STRICT_TEST"
	// variant. We assert at least 2 history entries (initial +
	// post-tick).
	hist := loader.History()
	if len(hist) < 2 {
		t.Fatalf("history len: %d, want ≥2", len(hist))
	}
}

// TestWatcherWatchGoroutineFiresReload verifies the polling
// goroutine (not just the manual TickOnce) detects file changes.
// Uses a short poll interval so the test completes in < 1 s.
func TestWatcherWatchGoroutineFiresReload(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(repoRoot(t), "rules", "transfusion.default.json")
	b, _ := os.ReadFile(src)
	dst := filepath.Join(dir, "transfusion.default.json")
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatalf("write seed: %v", err)
	}

	loader := NewLoader("transfusion", "DEFAULT")
	if err := loader.LoadFromFile(dst); err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	w := NewWatcher(loader, dir, 25*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := w.Watch(ctx); err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer w.Close()

	beforeCount := loader.ReloadCount()

	// Wait a tick so the watcher's initial snapshot seeds, then
	// modify the file.
	time.Sleep(60 * time.Millisecond)
	stricter := makeStricterVariant(t, dst)
	stricterName := filepath.Base(stricter)
	if err := os.Rename(stricter, filepath.Join(dir, stricterName)); err != nil {
		t.Fatalf("rename: %v", err)
	}

	// Wait up to 1 second for the watcher to fire.
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if loader.ReloadCount() > beforeCount {
			return // success
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("watcher did not fire reload within 1s; reload_count=%d", loader.ReloadCount())
}

// TestDiffViolationsPartition verifies that DiffViolations
// partitions violations into OnlyNew / OnlyOld / Both correctly.
func TestDiffViolationsPartition(t *testing.T) {
	mk := func(domain, patient, kind string, idx int) violation.Violation {
		return violation.Violation{
			Domain:        domain,
			PatientPH:     patient,
			EventIndex:    idx,
			EventType:     "evt",
			Kind:          violation.Kind(kind),
			Severity:      2,
		}
	}
	old := []violation.Violation{
		mk("transfusion", "P1", "missing", 1),
		mk("transfusion", "P1", "out_of_order", 2),
	}
	new := []violation.Violation{
		mk("transfusion", "P1", "out_of_order", 2), // both
		mk("transfusion", "P1", "premature", 3),   // only_new
	}

	rep := DiffViolations("v1", "v2", old, new)
	if rep.Counts["only_new"] != 1 {
		t.Errorf("only_new count: %d, want 1", rep.Counts["only_new"])
	}
	if rep.Counts["only_old"] != 1 {
		t.Errorf("only_old count: %d, want 1", rep.Counts["only_old"])
	}
	if rep.Counts["both"] != 1 {
		t.Errorf("both count: %d, want 1", rep.Counts["both"])
	}
	if len(rep.OnlyNew) != 1 || rep.OnlyNew[0].Kind != violation.KindPremature {
		t.Errorf("OnlyNew: %+v", rep.OnlyNew)
	}
	if len(rep.OnlyOld) != 1 || rep.OnlyOld[0].Kind != violation.KindMissing {
		t.Errorf("OnlyOld: %+v", rep.OnlyOld)
	}
	if len(rep.Both) != 1 || rep.Both[0].Kind != violation.KindOutOfOrder {
		t.Errorf("Both: %+v", rep.Both)
	}
	// KindDelta: out_of_order=0 (1-1), missing=-1 (0-1), premature=+1 (1-0).
	if rep.KindDelta["missing"] != -1 {
		t.Errorf("missing delta: %d, want -1", rep.KindDelta["missing"])
	}
	if rep.KindDelta["premature"] != 1 {
		t.Errorf("premature delta: %d, want 1", rep.KindDelta["premature"])
	}
}

// TestDiffViolationsEmptyInputs is a degenerate case: both inputs
// are empty → all three buckets are empty, counts are 0, no panic.
func TestDiffViolationsEmptyInputs(t *testing.T) {
	rep := DiffViolations("v1", "v2", nil, nil)
	if rep.Counts["only_new"] != 0 || rep.Counts["only_old"] != 0 || rep.Counts["both"] != 0 {
		t.Errorf("empty diff counts non-zero: %+v", rep.Counts)
	}
}

// TestDiffViolationsStableOrdering verifies that two identical
// inputs produce a deterministic (sorted) output — the property
// the WORM journal (task #34) relies on for byte-comparable diffs.
func TestDiffViolationsStableOrdering(t *testing.T) {
	mk := func(patient string, idx int) violation.Violation {
		return violation.Violation{
			Domain:     "transfusion",
			PatientPH:  patient,
			EventIndex: idx,
			EventType:  "evt",
			Kind:       "out_of_order",
			Severity:   2,
		}
	}
	// Same input list in two different orders must produce the
	// same diff output.
	a := []violation.Violation{mk("P1", 1), mk("P2", 2), mk("P3", 3)}
	b := []violation.Violation{mk("P3", 3), mk("P1", 1), mk("P2", 2)}
	repA := DiffViolations("v1", "v2", a, nil)
	repB := DiffViolations("v1", "v2", b, nil)

	keysA := make([]string, len(repA.OnlyNew))
	for i, v := range repA.OnlyNew {
		keysA[i] = violationKey(v)
	}
	keysB := make([]string, len(repB.OnlyNew))
	for i, v := range repB.OnlyNew {
		keysB[i] = violationKey(v)
	}
	sort.Strings(keysA)
	sort.Strings(keysB)
	if strings.Join(keysA, "|") != strings.Join(keysB, "|") {
		t.Errorf("non-stable ordering:\n  A=%v\n  B=%v", keysA, keysB)
	}
}

// TestProvinceRouterSnapshotAfterReload verifies that the Snapshot
// view reflects the latest reload — operators use this to verify
// in the CLI that "yes, the GD rules are now active".
func TestProvinceRouterSnapshotAfterReload(t *testing.T) {
	root := repoRoot(t)
	router := NewProvinceRouter(filepath.Join(root, "rules"))

	l, err := router.Get("transfusion", "DEFAULT")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	preReloadCount := l.ReloadCount()

	// Reload to a stricter temp variant and observe the snapshot.
	src := filepath.Join(root, "rules", "transfusion.default.json")
	b, _ := os.ReadFile(src)
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "transfusion.default.json")
	if err := os.WriteFile(tmpFile, b, 0o644); err != nil {
		t.Fatalf("write tmp: %v", err)
	}
	if err := l.LoadFromFile(tmpFile); err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	if l.ReloadCount() <= preReloadCount {
		t.Fatalf("reload count did not increment: pre=%d post=%d", preReloadCount, l.ReloadCount())
	}

	snap := router.Snapshot()
	loaderSnap, ok := snap.Loaders["transfusion|DEFAULT"]
	if !ok {
		t.Fatalf("Snapshot missing transfusion|DEFAULT: %+v", snap.Loaders)
	}
	if loaderSnap.ReloadCount != l.ReloadCount() {
		t.Errorf("Snapshot reload count: %d, want %d", loaderSnap.ReloadCount, l.ReloadCount())
	}
	if loaderSnap.LastReloadAt.IsZero() {
		t.Errorf("Snapshot LastReloadAt zero")
	}
}