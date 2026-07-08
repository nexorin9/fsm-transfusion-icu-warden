package inject

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/fsm"
	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// TestComposite_ConfigValidation rejects composite configs that
// don't satisfy the structural invariants (empty Out, unknown
// strategy, bad domain).
func TestComposite_ConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		cfg  CompositeConfig
		want string
	}{
		{
			name: "empty Out",
			cfg:  CompositeConfig{Strategies: AllCompositeStrategies, PerStrategy: 1, Seed: 1},
			want: "Out path is required",
		},
		{
			name: "unknown strategy",
			cfg: CompositeConfig{
				Out:        "/tmp/x.jsonl",
				Strategies: []CompositeStrategy{"bogus_recipe"},
				PerStrategy: 1,
				Seed:       1,
			},
			want: "unknown composite strategy",
		},
		{
			name: "bad domain",
			cfg: CompositeConfig{
				Out:        "/tmp/x.jsonl",
				Strategies: AllCompositeStrategies,
				PerStrategy: 1,
				Domain:     "radiology",
				Seed:       1,
			},
			want: "composite domain must be transfusion or icu",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewComposite(tc.cfg)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}

// TestComposite_DefaultConfigDefaults — when Strategies/PerStrategy/
// Domain/Seed are zero-valued, the injector should fill in safe
// defaults (all 4 strategies, 10 each, transfusion, fixed seed).
func TestComposite_DefaultConfigDefaults(t *testing.T) {
	ci, err := NewComposite(CompositeConfig{Out: filepath.Join(t.TempDir(), "out.jsonl")})
	if err != nil {
		t.Fatalf("NewComposite: %v", err)
	}
	if ci.cfg.Seed != DefaultSeed {
		t.Errorf("default seed = %d, want %d", ci.cfg.Seed, DefaultSeed)
	}
	if ci.cfg.PerStrategy != 10 {
		t.Errorf("default PerStrategy = %d, want 10", ci.cfg.PerStrategy)
	}
	if len(ci.cfg.Strategies) != len(AllCompositeStrategies) {
		t.Errorf("default Strategies length = %d, want %d", len(ci.cfg.Strategies), len(AllCompositeStrategies))
	}
	if ci.cfg.Domain != "transfusion" {
		t.Errorf("default Domain = %q, want transfusion", ci.cfg.Domain)
	}
}

// TestComposite_Run_WritesValidJSONL — the headline write-test: 4
// strategies × 1 sample produces a JSONL file that round-trips
// through the Event decoder.
func TestComposite_Run_WritesValidJSONL(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "injected_complex.jsonl")
	ci, err := NewComposite(CompositeConfig{
		Out:         out,
		Strategies:  AllCompositeStrategies,
		PerStrategy: 1,
		Seed:        42,
	})
	if err != nil {
		t.Fatalf("NewComposite: %v", err)
	}
	res, err := ci.Run()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.OutPath != out {
		t.Errorf("OutPath = %q, want %q", res.OutPath, out)
	}
	if res.EventsWritten == 0 {
		t.Fatal("no events written")
	}
	if got, want := len(res.Plans), len(AllCompositeStrategies); got != want {
		t.Errorf("Plans length = %d, want %d", got, want)
	}

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := splitNonEmptyLines(string(data))
	if len(lines) != res.EventsWritten {
		t.Errorf("file lines = %d, want %d", len(lines), res.EventsWritten)
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	for dec.More() {
		var ev struct {
			PatientPH string `json:"patient_placeholder"`
		}
		if err := dec.Decode(&ev); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if ev.PatientPH == "" {
			t.Errorf("event missing patient_placeholder")
		}
	}
}

// TestComposite_DeterministicOutput — the same (strategies,
// perStrategy, seed) must produce identical plans. This is the
// cornerstone of cross-stack reproducibility.
func TestComposite_DeterministicOutput(t *testing.T) {
	cfg := CompositeConfig{
		Out:         filepath.Join(t.TempDir(), "out.jsonl"),
		Strategies:  AllCompositeStrategies,
		PerStrategy: 3,
		Seed:        7,
	}
	r1, err := mustRunComposite(t, cfg)
	if err != nil {
		t.Fatalf("first Run: %v", err)
	}
	cfg.Out = filepath.Join(t.TempDir(), "out2.jsonl")
	r2, err := mustRunComposite(t, cfg)
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if len(r1.Plans) != len(r2.Plans) {
		t.Fatalf("plan counts differ: %d vs %d", len(r1.Plans), len(r2.Plans))
	}
	for k := range r1.Plans {
		if r1.Plans[k].SampleID != r2.Plans[k].SampleID {
			t.Errorf("plan[%d].SampleID differs: %q vs %q", k, r1.Plans[k].SampleID, r2.Plans[k].SampleID)
		}
		if r1.Plans[k].Strategy != r2.Plans[k].Strategy {
			t.Errorf("plan[%d].Strategy differs", k)
		}
		if !kindsEqual(r1.Plans[k].DeclaredKinds, r2.Plans[k].DeclaredKinds) {
			t.Errorf("plan[%d].DeclaredKinds differs: %v vs %v", k,
				r1.Plans[k].DeclaredKinds, r2.Plans[k].DeclaredKinds)
		}
		if len(r1.Plans[k].ResultEvents) != len(r2.Plans[k].ResultEvents) {
			t.Errorf("plan[%d] event count differs", k)
		}
	}
}

// TestComposite_NoUndeclaredKinds — the headline assertion from task
// #26 step 2: "注入 5 类复合漏洞各 10 条，断言注入器产物的总违规
// kind 集合 ⊆ 声明 kind 集合（不引入未声明漏洞）".
//
// We:
//  1. Generate 4 composite strategies × 10 samples = 40 perturbed streams.
//  2. Route each sample through a fresh TransfusionFSM (per-sample
//     patient_placeholder) and accumulate violations.
//  3. For each sample, assert that every kind the FSM emits is in the
//     declared kind set — i.e. the injector did not accidentally
//     introduce a kind B when the user asked for {A, C}.
//
// We allow the converse (a declared kind may not actually surface if
// the FSM happens not to classify this particular perturbation as
// such) — the assertion is one-directional: actual ⊆ declared.
func TestComposite_NoUndeclaredKinds(t *testing.T) {
	res, err := mustRunComposite(t, CompositeConfig{
		Out:         filepath.Join(t.TempDir(), "out.jsonl"),
		Strategies:  AllCompositeStrategies,
		PerStrategy: 10,
		Seed:        20260708,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	expectedTotal := len(AllCompositeStrategies) * 10
	if len(res.Plans) != expectedTotal {
		t.Fatalf("expected %d plans, got %d", expectedTotal, len(res.Plans))
	}

	rules := fsm.MustLoadRules(filepath.Join("..", "..", "..", "rules", "transfusion.default.json"))
	for _, p := range res.Plans {
		declared := DeclaredKindSet(p.DeclaredKinds)
		actual := classifyCompositeSample(t, rules, p.ResultEvents, p.PatientPH)
		for k := range actual {
			if !declared[k] {
				t.Errorf("sample %s (declared=%v): undeclared violation kind %q surfaced (actual=%v)",
					p.SampleID, p.DeclaredKinds, k, actual)
			}
		}
		// Sanity: at least one declared kind should be present (the
		// perturbation was designed to provoke them).
		hit := false
		for k := range actual {
			if declared[k] {
				hit = true
				break
			}
		}
		if !hit {
			t.Errorf("sample %s (declared=%v): none of the declared kinds surfaced (actual=%v) — perturbation ineffective",
				p.SampleID, p.DeclaredKinds, actual)
		}
	}
}

// TestComposite_StrategiesHaveExpectedKinds — each composite
// strategy declares a specific kind set; verify the declaration
// matches ExpectedKindsFor().
func TestComposite_StrategiesHaveExpectedKinds(t *testing.T) {
	cases := []struct {
		strat CompositeStrategy
		want  []Kind
	}{
		{CompositeMissingThenOOO, []Kind{KindMissing, KindOutOfOrder}},
		{CompositeOOOThenMissing, []Kind{KindOutOfOrder, KindMissing}},
		{CompositePrematureThenMissing, []Kind{KindPremature, KindMissing}},
		{CompositeAllThree, []Kind{KindPremature, KindOutOfOrder, KindMissing}},
	}
	for _, tc := range cases {
		got := ExpectedKindsFor(tc.strat)
		if !kindsEqual(got, tc.want) {
			t.Errorf("ExpectedKindsFor(%s) = %v, want %v", tc.strat, got, tc.want)
		}
	}
}

// TestComposite_PlansContainPrimitiveOps — every composite plan
// must carry at least one PrimitiveOp so reviewers can audit the
// perturbation.
func TestComposite_PlansContainPrimitiveOps(t *testing.T) {
	r, err := mustRunComposite(t, CompositeConfig{
		Out:         filepath.Join(t.TempDir(), "out.jsonl"),
		Strategies:  AllCompositeStrategies,
		PerStrategy: 3,
		Seed:        1,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, p := range r.Plans {
		if len(p.PrimitiveOps) == 0 {
			t.Errorf("plan %s missing PrimitiveOps", p.SampleID)
		}
		// All ops must carry a non-empty op label + event_type.
		for k, op := range p.PrimitiveOps {
			if op.Op == "" {
				t.Errorf("plan %s op[%d] missing op label", p.SampleID, k)
			}
			if op.EventType == "" {
				t.Errorf("plan %s op[%d] missing event_type", p.SampleID, k)
			}
		}
	}
}

// TestComposite_TimestampsMonotonic — composite perturbations must
// preserve monotonic timestamp order so the timestamp_drift detector
// (task #20) doesn't fire on injected fixtures.
func TestComposite_TimestampsMonotonic(t *testing.T) {
	r, err := mustRunComposite(t, CompositeConfig{
		Out:         filepath.Join(t.TempDir(), "out.jsonl"),
		Strategies:  AllCompositeStrategies,
		PerStrategy: 5,
		Seed:        1234,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, p := range r.Plans {
		for i := 1; i < len(p.ResultEvents); i++ {
			prev := p.ResultEvents[i-1].Timestamp
			cur := p.ResultEvents[i].Timestamp
			if cur.Before(prev) {
				t.Errorf("plan %s: timestamp regression at event %d (%s < %s)",
					p.SampleID, i, cur.Format(time.RFC3339), prev.Format(time.RFC3339))
			}
		}
	}
}

// TestComposite_PatientPlaceholdersUnique — each composite plan must
// have a unique patient placeholder so samples don't merge their
// FSM state when re-played.
func TestComposite_PatientPlaceholdersUnique(t *testing.T) {
	r, err := mustRunComposite(t, CompositeConfig{
		Out:         filepath.Join(t.TempDir(), "out.jsonl"),
		Strategies:  AllCompositeStrategies,
		PerStrategy: 5,
		Seed:        99,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	seen := map[string]string{}
	for _, p := range r.Plans {
		if other, ok := seen[p.PatientPH]; ok {
			t.Errorf("duplicate patient_placeholder %s in plans %s and %s",
				p.PatientPH, other, p.SampleID)
		}
		seen[p.PatientPH] = p.SampleID
	}
}

// TestComposite_AllThreeStrategyHitsAllThree — the headline stress
// test: the all_three composite strategy must surface all three
// declared violation kinds (premature + out_of_order + missing) on
// every sample it produces. This catches a regression where one of
// the three primitive ops (insert_late, insert_early, truncate)
// silently stops contributing its violation kind.
func TestComposite_AllThreeStrategyHitsAllThree(t *testing.T) {
	res, err := mustRunComposite(t, CompositeConfig{
		Out:         filepath.Join(t.TempDir(), "out.jsonl"),
		Strategies:  []CompositeStrategy{CompositeAllThree},
		PerStrategy: 10,
		Seed:        20260708,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	rules := fsm.MustLoadRules(filepath.Join("..", "..", "..", "rules", "transfusion.default.json"))
	for _, p := range res.Plans {
		actual := classifyCompositeSample(t, rules, p.ResultEvents, p.PatientPH)
		for _, want := range []Kind{KindPremature, KindOutOfOrder, KindMissing} {
			if !actual[want] {
				t.Errorf("all_three sample %s: declared kind %q missing from FSM output (actual=%v)",
					p.SampleID, want, actual)
			}
		}
	}
}

// TestComposite_PlansJSONRoundTrip uses WriteCompositePlansJSON and
// re-decodes the file to confirm the on-disk composite plan schema
// is stable.
func TestComposite_PlansJSONRoundTrip(t *testing.T) {
	r, err := mustRunComposite(t, CompositeConfig{
		Out:         filepath.Join(t.TempDir(), "out.jsonl"),
		Strategies:  AllCompositeStrategies,
		PerStrategy: 2,
		Seed:        7,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	plansPath := filepath.Join(t.TempDir(), "composite_plans.json")
	if err := WriteCompositePlansJSON(plansPath, r.Plans); err != nil {
		t.Fatalf("WriteCompositePlansJSON: %v", err)
	}
	data, err := os.ReadFile(plansPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var plans []CompositePlan
	if err := json.Unmarshal(data, &plans); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(plans) != len(r.Plans) {
		t.Errorf("round-tripped plans = %d, want %d", len(plans), len(r.Plans))
	}
}

// TestComposite_SampleIDFormat — SampleID must be deterministic and
// sortable: starts with "C-", followed by the strategy code (MPO/
// OPM/PRM/ALL) and a 3-digit counter. Tests downstream tooling
// that pattern-matches these IDs.
func TestComposite_SampleIDFormat(t *testing.T) {
	r, err := mustRunComposite(t, CompositeConfig{
		Out:         filepath.Join(t.TempDir(), "out.jsonl"),
		Strategies:  AllCompositeStrategies,
		PerStrategy: 2,
		Seed:        1,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := map[CompositeStrategy]string{
		CompositeMissingThenOOO:     "C-MPO-",
		CompositeOOOThenMissing:     "C-OPM-",
		CompositePrematureThenMissing: "C-PRM-",
		CompositeAllThree:           "C-ALL-",
	}
	seen := map[string]bool{}
	for _, p := range r.Plans {
		prefix, ok := want[p.Strategy]
		if !ok {
			t.Errorf("plan %s: unknown strategy %q", p.SampleID, p.Strategy)
			continue
		}
		if !strings.HasPrefix(p.SampleID, prefix) {
			t.Errorf("plan %s: SampleID prefix %q != expected %q", p.SampleID, p.SampleID[:6], prefix)
		}
		if seen[p.SampleID] {
			t.Errorf("plan %s: duplicate SampleID", p.SampleID)
		}
		seen[p.SampleID] = true
	}
}

// ---- helpers ----

// mustRunComposite is a small wrapper that constructs a
// CompositeInjector and runs it, failing the test on any error.
func mustRunComposite(t *testing.T, cfg CompositeConfig) (*CompositeResult, error) {
	t.Helper()
	ci, err := NewComposite(cfg)
	if err != nil {
		return nil, err
	}
	return ci.Run()
}

// kindsEqual returns true if a and b contain the same set of
// Kinds, ignoring order. Tests use this to compare declared-kind
// lists without worrying about ExpectedKindsFor()'s ordering.
func kindsEqual(a, b []Kind) bool {
	if len(a) != len(b) {
		return false
	}
	am := map[Kind]int{}
	for _, k := range a {
		am[k]++
	}
	for _, k := range b {
		am[k]--
		if am[k] < 0 {
			return false
		}
	}
	for _, n := range am {
		if n != 0 {
			return false
		}
	}
	return true
}

// classifyCompositeSample runs the events through a fresh
// TransfusionFSM (one per sample, via patient_placeholder) and
// tallies violation kinds. Returns a map kind -> bool (true if
// present at least once).
func classifyCompositeSample(t *testing.T, rules *fsm.Rules, evs []ingest.Event, patient string) map[Kind]bool {
	t.Helper()
	driver := fsm.NewTransfusionFSM(rules, patient)
	for _, ev := range evs {
		driver.Accept(ev)
	}
	driver.Finalize()
	seen := map[Kind]bool{}
	for _, v := range driver.Violations() {
		seen[Kind(string(violation.Kind(v.Kind)))] = true
	}
	return seen
}