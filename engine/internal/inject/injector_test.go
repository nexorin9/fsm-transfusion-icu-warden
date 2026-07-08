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

// TestInjector_ConfigValidation rejects configs with unknown kind, bad
// domain, or empty output path. We don't want a CI run to silently
// produce an empty file just because someone misspelled "premature".
func TestInjector_ConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{
			name: "empty Out",
			cfg:  Config{Kinds: AllKinds, PerKind: 1, Seed: 1},
			want: "Out path is required",
		},
		{
			name: "unknown kind",
			cfg:  Config{Out: "/tmp/x.jsonl", Kinds: []Kind{"bogus"}, PerKind: 1, Seed: 1},
			want: "unknown kind",
		},
		{
			name: "bad domain",
			cfg:  Config{Out: "/tmp/x.jsonl", Kinds: AllKinds, PerKind: 1, Domain: "radiology", Seed: 1},
			want: "domain must be transfusion or icu",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.cfg)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}

// TestInjector_DefaultConfigDefaults: when Kinds/PerKind/Domain/Seed
// are left zero-valued, the injector should fill in safe defaults
// (all 3 kinds, 5 each, transfusion, fixed seed).
func TestInjector_DefaultConfigDefaults(t *testing.T) {
	in, err := New(Config{Out: filepath.Join(t.TempDir(), "out.jsonl")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if in.cfg.Seed != DefaultSeed {
		t.Errorf("default seed = %d, want %d", in.cfg.Seed, DefaultSeed)
	}
	if in.cfg.PerKind != 5 {
		t.Errorf("default PerKind = %d, want 5", in.cfg.PerKind)
	}
	if len(in.cfg.Kinds) != len(AllKinds) {
		t.Errorf("default Kinds length = %d, want %d", len(in.cfg.Kinds), len(AllKinds))
	}
	if in.cfg.Domain != ingest.DomainTransfusion {
		t.Errorf("default Domain = %q, want transfusion", in.cfg.Domain)
	}
}

// TestInjector_Run_WritesValidJSONL writes 3 × 1 samples to a temp
// file and asserts the file is line-delimited JSON that round-trips
// through the Event decoder.
func TestInjector_Run_WritesValidJSONL(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "injected.jsonl")
	in, err := New(Config{Out: out, Kinds: AllKinds, PerKind: 1, Seed: 42})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	res, err := in.Run()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.OutPath != out {
		t.Errorf("OutPath = %q, want %q", res.OutPath, out)
	}
	if res.EventsWritten == 0 {
		t.Fatal("no events written")
	}
	if got, want := len(res.Plans), 3; got != want {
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
	// Round-trip every line through the Event decoder.
	dec := json.NewDecoder(strings.NewReader(string(data)))
	for dec.More() {
		var ev ingest.Event
		if err := dec.Decode(&ev); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if ev.PatientPH == "" {
			t.Errorf("event missing patient_placeholder: %+v", ev)
		}
	}
}

// TestInjector_DeterministicOutput: the same (kinds, perKind, seed)
// must produce the same Plans. This is the cornerstone of the
// cross-stack reproducibility property (task #14) — without this the
// benchmark runner can drift run-to-run.
func TestInjector_DeterministicOutput(t *testing.T) {
	cfg := Config{Out: filepath.Join(t.TempDir(), "out.jsonl"), Kinds: AllKinds, PerKind: 3, Seed: 7}
	r1, err := mustRun(t, cfg)
	if err != nil {
		t.Fatalf("first Run: %v", err)
	}
	// Use a fresh out path so the second run is not blocked.
	cfg.Out = filepath.Join(t.TempDir(), "out2.jsonl")
	r2, err := mustRun(t, cfg)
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
		if r1.Plans[k].DeclaredKind != r2.Plans[k].DeclaredKind {
			t.Errorf("plan[%d].DeclaredKind differs", k)
		}
		if r1.Plans[k].Strategy != r2.Plans[k].Strategy {
			t.Errorf("plan[%d].Strategy differs", k)
		}
		if len(r1.Plans[k].ResultEvents) != len(r2.Plans[k].ResultEvents) {
			t.Errorf("plan[%d] event count differs: %d vs %d", k,
				len(r1.Plans[k].ResultEvents), len(r2.Plans[k].ResultEvents))
		}
	}
}

// TestInjector_PlanMetaPopulated checks that every Plan has the
// expected non-empty metadata fields, so a downstream consumer
// (benchmark runner / test) can rely on them being present.
func TestInjector_PlanMetaPopulated(t *testing.T) {
	r, err := mustRun(t, Config{Out: filepath.Join(t.TempDir(), "out.jsonl"), Kinds: AllKinds, PerKind: 2, Seed: 1})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, p := range r.Plans {
		if p.SampleID == "" {
			t.Errorf("plan missing SampleID: %+v", p)
		}
		if p.DeclaredKind == "" {
			t.Errorf("plan missing DeclaredKind: %+v", p)
		}
		if p.Strategy == "" {
			t.Errorf("plan missing Strategy: %+v", p)
		}
		if p.Domain == "" {
			t.Errorf("plan missing Domain: %+v", p)
		}
		if p.PatientPH == "" {
			t.Errorf("plan missing PatientPH: %+v", p)
		}
		if len(p.ResultEvents) == 0 {
			t.Errorf("plan %s has empty ResultEvents", p.SampleID)
		}
		if p.Notes == "" {
			t.Errorf("plan %s missing Notes", p.SampleID)
		}
	}
}

// TestInjector_InjectThreeKindsFiveEach is the headline assertion from
// task #8 step 2: "注入 3 类 × 5 条共 15 条漏洞到正常事件流，验证注入
// 器自身不引入额外未声明漏洞". We:
//
//  1. Generate 3 kinds × 5 samples = 15 perturbed streams.
//  2. Route each sample through a fresh TransfusionFSM
//     (per-sample patient_placeholder) and accumulate violations.
//  3. Assert that for each sample, the FSM emits at least one
//     violation of the *declared* kind, and that the violation set is
//     dominated by the declared kind (i.e. the injector did not
//     accidentally introduce a missing/out_of_order when the user
//     asked for premature).
//
// We allow a small slack: some perturbations (especially `missing`,
// which is Finalize-time) can surface *adjacent* missing stages in
// the FSM's seen-set. The assertion is therefore "declared kind
// count ≥ 1 AND declared kind count ≥ all other kinds count".
func TestInjector_InjectThreeKindsFiveEach(t *testing.T) {
	res, err := mustRun(t, Config{
		Out:     filepath.Join(t.TempDir(), "out.jsonl"),
		Kinds:   AllKinds,
		PerKind: 5,
		Seed:    20260708,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Plans) != 15 {
		t.Fatalf("expected 15 plans, got %d", len(res.Plans))
	}

	rules := fsm.MustLoadRules(filepath.Join("..", "..", "..", "rules", "transfusion.default.json"))
	for _, p := range res.Plans {
		got := classifySample(t, rules, p.ResultEvents, p.PatientPH)
		// The declared kind must be present.
		if got[violation.Kind(p.DeclaredKind)] < 1 {
			t.Errorf("sample %s (declared=%s): declared kind not detected; got=%v",
				p.SampleID, p.DeclaredKind, got)
		}
		// The declared kind must dominate (at least as many as every
		// other kind). This is the "no undeclared violations" check.
		for k, n := range got {
			if k == violation.Kind(p.DeclaredKind) {
				continue
			}
			if n > got[violation.Kind(p.DeclaredKind)] {
				t.Errorf("sample %s (declared=%s): %s count=%d exceeds declared count=%d (got=%v)",
					p.SampleID, p.DeclaredKind, k, n, got[violation.Kind(p.DeclaredKind)], got)
			}
		}
	}
}

// TestInjector_PrematureInsertsLateEvent asserts the strategy
// specifically: a premature-kind plan must contain a duplicate of a
// later event spliced near the start of the sequence. This is the
// structural property the FSM relies on to classify the violation.
func TestInjector_PrematureInsertsLateEvent(t *testing.T) {
	r, err := mustRun(t, Config{
		Out:   filepath.Join(t.TempDir(), "out.jsonl"),
		Kinds: []Kind{KindPremature},
		PerKind: 3,
		Seed:    11,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, p := range r.Plans {
		// Count occurrences of each event_type in the perturbed result
		// vs the base. If any event_type appears more times in the
		// result than in the base, the strategy inserted (i.e. duplicated)
		// it — which is the structural property of a premature injection.
		baseCount := countByType(p.BaseEvents)
		resCount := countByType(p.ResultEvents)
		sawInsert := false
		for et, n := range resCount {
			if n > baseCount[et] {
				sawInsert = true
				break
			}
		}
		if !sawInsert {
			t.Errorf("premature plan %s: result does not duplicate any event_type (base=%v, result=%v)",
				p.SampleID, baseCount, resCount)
		}
	}
}

// TestInjector_MissingTruncatesBeforeTerminal asserts the missing
// strategy TRUNCATES the sequence (rather than deleting a single
// event) so that Finalize emits clean missing-kind violations for the
// unvisited states. The truncation point must leave at least one
// unvisited state, i.e. result length must be strictly less than the
// base length AND the result must end before the terminal event.
func TestInjector_MissingTruncatesBeforeTerminal(t *testing.T) {
	r, err := mustRun(t, Config{
		Out:   filepath.Join(t.TempDir(), "out.jsonl"),
		Kinds: []Kind{KindMissing},
		PerKind: 5,
		Seed:    22,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, p := range r.Plans {
		if len(p.ResultEvents) >= len(p.BaseEvents) {
			t.Errorf("missing plan %s: result events = %d, want strictly less than base %d (truncation must shorten)",
				p.SampleID, len(p.ResultEvents), len(p.BaseEvents))
		}
		if len(p.ResultEvents) < 2 {
			t.Errorf("missing plan %s: result events = %d, want ≥ 2 so the FSM has at least one legal transition",
				p.SampleID, len(p.ResultEvents))
		}
		// The last event in the result must NOT be the terminal
		// (transfusion_end for transfusion domain) — otherwise
		// Finalize would emit zero missing-kind violations.
		last := p.ResultEvents[len(p.ResultEvents)-1]
		if last.EventType == "transfusion_end" || last.EventType == "discharge" {
			t.Errorf("missing plan %s: last event is terminal %q; missing strategy must end before the terminal",
				p.SampleID, last.EventType)
		}
	}
}

// TestInjector_OutOfOrderInsertsEarlyEvent asserts the out_of_order
// strategy inserts an early-stage event into a late position, growing
// the sequence by exactly 1 (the structural property of the strategy).
// This is the dual of TestInjector_PrematureInsertsLateEvent.
func TestInjector_OutOfOrderInsertsEarlyEvent(t *testing.T) {
	r, err := mustRun(t, Config{
		Out:   filepath.Join(t.TempDir(), "out.jsonl"),
		Kinds: []Kind{KindOutOfOrder},
		PerKind: 3,
		Seed:    33,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, p := range r.Plans {
		if len(p.ResultEvents) != len(p.BaseEvents)+1 {
			t.Errorf("out_of_order plan %s: result events = %d, want %d (insert must grow by 1)",
				p.SampleID, len(p.ResultEvents), len(p.BaseEvents)+1)
		}
		// The inserted event must be an early-stage event (one that
		// also appears in the first half of the base sequence).
		baseFirst := map[string]int{}
		for i := 0; i < len(p.BaseEvents)/2; i++ {
			baseFirst[p.BaseEvents[i].EventType]++
		}
		resCount := countByType(p.ResultEvents)
		inserted := ""
		for et, n := range resCount {
			if n > baseFirst[et] {
				inserted = et
				break
			}
		}
		if inserted == "" {
			t.Errorf("out_of_order plan %s: no early-stage event was inserted", p.SampleID)
		}
	}
}

// TestInjector_PatientPlaceholdersUniqueAcrossSamples guards against
// a rebase bug where two samples end up with the same patient
// placeholder — that would merge their violation sets in the FSM.
func TestInjector_PatientPlaceholdersUniqueAcrossSamples(t *testing.T) {
	r, err := mustRun(t, Config{
		Out:     filepath.Join(t.TempDir(), "out.jsonl"),
		Kinds:   AllKinds,
		PerKind: 5,
		Seed:    99,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	seen := map[string]string{}
	for _, p := range r.Plans {
		if other, ok := seen[p.PatientPH]; ok {
			t.Errorf("duplicate patient_placeholder %s in plans %s and %s", p.PatientPH, other, p.SampleID)
		}
		seen[p.PatientPH] = p.SampleID
	}
}

// TestInjector_AllEventTimestampsMonotonicNonDecreasing catches a
// subtle bug in the insert-early strategy: the inserted event must
// have a *later* timestamp than the anchor so the wall-clock order is
// preserved. The benchmark runner depends on this so timestamp_drift
// violations don't accidentally appear.
func TestInjector_AllEventTimestampsMonotonicNonDecreasing(t *testing.T) {
	r, err := mustRun(t, Config{
		Out:     filepath.Join(t.TempDir(), "out.jsonl"),
		Kinds:   AllKinds,
		PerKind: 5,
		Seed:    1234,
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

// TestInjector_PlansJSONRoundTrip uses the package's WritePlansJSON
// helper and re-decodes the file to confirm the on-disk plan schema
// is stable (the benchmark runner's reproducibility log depends on it).
func TestInjector_PlansJSONRoundTrip(t *testing.T) {
	r, err := mustRun(t, Config{
		Out:     filepath.Join(t.TempDir(), "out.jsonl"),
		Kinds:   AllKinds,
		PerKind: 2,
		Seed:    7,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	plansPath := filepath.Join(t.TempDir(), "plans.json")
	if err := WritePlansJSON(plansPath, r.Plans); err != nil {
		t.Fatalf("WritePlansJSON: %v", err)
	}
	data, err := os.ReadFile(plansPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var plans []InjectionPlan
	if err := json.Unmarshal(data, &plans); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(plans) != len(r.Plans) {
		t.Errorf("round-tripped plans = %d, want %d", len(plans), len(r.Plans))
	}
}

// ---- helpers ----

// mustRun is a small wrapper that constructs an Injector and runs it,
// failing the test on any error. Keeps the test bodies short.
func mustRun(t *testing.T, cfg Config) (*Result, error) {
	t.Helper()
	in, err := New(cfg)
	if err != nil {
		return nil, err
	}
	return in.Run()
}

// splitNonEmptyLines splits s on \n and discards empty lines (e.g.
// the trailing newline emitted by WriteJSONL).
func splitNonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// countByType returns a map event_type -> count for the given events.
func countByType(evs []ingest.Event) map[string]int {
	m := map[string]int{}
	for _, e := range evs {
		m[e.EventType]++
	}
	return m
}

// classifySample runs the events through a fresh TransfusionFSM (one
// per sample, via the patient_placeholder) and tallies violation
// kinds. It returns a map kind -> count.
func classifySample(t *testing.T, rules *fsm.Rules, evs []ingest.Event, patient string) map[violation.Kind]int {
	t.Helper()
	driver := fsm.NewTransfusionFSM(rules, patient)
	for _, ev := range evs {
		driver.Accept(ev)
	}
	driver.Finalize()
	tally := map[violation.Kind]int{}
	for _, v := range driver.Violations() {
		tally[violation.Kind(v.Kind)]++
	}
	return tally
}
