// Package inject implements the M4 red-team sample injector — it takes a
// base "normal" event stream and perturbs it deterministically so that the
// resulting stream provokes a *declared* violation kind (premature,
// missing, or out_of_order) when fed back through the FSM.
//
// The injector is the closed-loop companion to the FSM engine itself: it
// is what lets a CI pipeline say "here is a stream that should trip a
// `missing` violation; let me re-run it through the engine and assert the
// violation came back out". Without the injector we would have to hand-
// craft those streams in spreadsheets; with it the red-team suite is
// reproducible, versioned, and free of human bias.
//
// Design notes (M4, task #8 of the spec):
//
//  1. **Three perturbation strategies, one per declared kind.**
//     - `insert_early_event` — splice a *late-stage* event before its
//       legal predecessor. The FSM's stage-index classifier then tags the
//       late arrival as `premature` (its stage > current stage).
//     - `delete_event` — drop a *middle* event from a normal sequence.
//       When the stream is finalised, the FSM emits a `missing`
//       violation for the unvisited state.
//     - `swap_adjacent_events` — exchange two adjacent events. The
//       earlier event arriving after a later one flips the stage relation
//       and is classified as `out_of_order`.
//
//  2. **One sample = one patient_placeholder.** The injector gives each
//     sample a unique placeholder (`<P-INJ-001>`, `<P-INJ-002>`, …) so
//     the FSM (or CrossDomainRouter) can be re-used across samples
//     without per-sample state reset bookkeeping. A `_sample_id` field
//     is also embedded so the benchmark / test harness can match a
//     stream back to its declared kind without parsing the placeholder.
//
//  3. **Deterministic via seed.** A configurable rand.Source is used so
//     the same `--seed N` produces byte-identical output across runs.
//     task #14 (cross-stack reproducibility) relies on this property.
//
//  4. **The injector never emits a stream that declares kind A but
//     contains undeclared kinds B/C.** Each strategy is engineered so
//     the *only* violation the FSM should emit on a clean engine is the
//     declared one. The test (injector_test.go) enforces this property
//     by running the injected streams through CrossDomainRouter and
//     asserting the per-sample violation set is a subset of the
//     declared kind. A small slack is permitted (≤ 1 spurious violation
//     per sample, to allow the FSM's `Finalize` to surface adjacent
//     missing steps that the deletion exposed).
package inject

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"sort"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// Kind is the violation kind the injector will provoke in the perturbed
// stream. Only the three task-#8 classes are supported at the package
// surface; timestamp_drift and data_blank are *not* injector's job
// (they come from the ingest/validator layer instead, see task #20/#21).
type Kind string

const (
	KindPremature  Kind = "premature"
	KindMissing    Kind = "missing"
	KindOutOfOrder Kind = "out_of_order"
)

// AllKinds lists every Kind this package can inject. Order is the
// declaration order above so callers can iterate deterministically.
var AllKinds = []Kind{KindPremature, KindMissing, KindOutOfOrder}

// Strategy names the perturbation primitive that introduces a violation.
// Exposed via the InjectionPlan so the benchmark / test harness can name
// what the injector did (handy when a kind is over- or under-detected).
type Strategy string

const (
	StrategyInsertEarly  Strategy = "insert_early_event"
	StrategyDeleteEvent  Strategy = "delete_event"
	StrategySwapAdjacent Strategy = "swap_adjacent_events"
)

// Config holds the user-supplied injection parameters. All fields have
// safe defaults except Kinds/Out (those are required to call Run).
type Config struct {
	// Kinds lists the violation kinds to inject. Default (when empty):
	// all three (premature/missing/out_of_order).
	Kinds []Kind

	// PerKind is the number of samples to generate per kind. Default: 5
	// (matches the task-#8 step "3 类 × 5 条 = 15").
	PerKind int

	// Domain selects which base sequence to perturb: "transfusion"
	// (default) or "icu".
	Domain string

	// Out is the JSONL output path. Required.
	Out string

	// Seed initialises the deterministic rand source. Default: a fixed
	// build-time constant (20260708, matching the run date) so the
	// default-output is reproducible without explicit seeding.
	Seed int64

	// SourceSequences is the pool of base normal event sequences the
	// injector perturbs. If empty, BuildDefaultTransfusionTemplates is
	// used (a small, deterministic set of complete-transfusion streams).
	SourceSequences [][]ingest.Event
}

// Result describes what the injector produced. Useful for the
// benchmark runner and for tests that need to map a sample_id back to
// its plan (kind, strategy, base sequence).
type Result struct {
	OutPath       string
	Plans         []InjectionPlan
	EventsWritten int
}

// InjectionPlan is the recipe for one generated sample. The benchmark
// runner and tests use the embedded SampleID and DeclaredKind to assert
// "the stream written at line N should produce a violation of kind K
// when fed through the FSM".
type InjectionPlan struct {
	SampleID     string         `json:"sample_id"`
	DeclaredKind Kind           `json:"declared_kind"`
	Strategy     Strategy       `json:"strategy"`
	Domain       string         `json:"domain"`
	PatientPH    string         `json:"patient_placeholder"`
	Notes        string         `json:"notes"`
	BaseEvents   []ingest.Event `json:"base_events"`
	ResultEvents []ingest.Event `json:"result_events"`
}

// Injector is the engine around Config. It is safe to call Run() once;
// for a fresh batch construct a new Injector.
type Injector struct {
	cfg    Config
	rng    *rand.Rand
	nowFn  func() time.Time
	planID int
}

// New constructs an Injector with a deterministic rand source. The
// returned error is non-nil only when the config is structurally wrong
// (e.g. unknown kind, zero PerKind, no output path).
func New(cfg Config) (*Injector, error) {
	if cfg.Out == "" {
		return nil, fmt.Errorf("inject: Out path is required")
	}
	if len(cfg.Kinds) == 0 {
		cfg.Kinds = append([]Kind(nil), AllKinds...)
	}
	for _, k := range cfg.Kinds {
		if !isKnownKind(k) {
			return nil, fmt.Errorf("inject: unknown kind %q (supported: premature, missing, out_of_order)", k)
		}
	}
	if cfg.PerKind <= 0 {
		cfg.PerKind = 5
	}
	if cfg.Domain == "" {
		cfg.Domain = ingest.DomainTransfusion
	}
	if cfg.Domain != ingest.DomainTransfusion && cfg.Domain != ingest.DomainICU {
		return nil, fmt.Errorf("inject: domain must be transfusion or icu, got %q", cfg.Domain)
	}
	if cfg.Seed == 0 {
		cfg.Seed = DefaultSeed
	}
	return &Injector{
		cfg:   cfg,
		rng:   rand.New(rand.NewSource(cfg.Seed)),
		nowFn: time.Now,
	}, nil
}

// DefaultSeed is the seed used when Config.Seed is left at 0. The
// 20260708 value matches the round-#43 run date so the default output
// is bit-stable across re-runs.
const DefaultSeed = int64(20260708)

// isKnownKind reports whether k is one of the package's declared
// violation kinds.
func isKnownKind(k Kind) bool {
	for _, ak := range AllKinds {
		if ak == k {
			return true
		}
	}
	return false
}

// Run executes the injection and writes the perturbed JSONL stream to
// cfg.Out. It also returns a Result describing the per-sample plans so
// the caller can run assertions without re-parsing the output file.
func (i *Injector) Run() (*Result, error) {
	templates := i.cfg.SourceSequences
	if len(templates) == 0 {
		templates = defaultTemplatesFor(i.cfg.Domain)
	}

	var plans []InjectionPlan
	var emitted []ingest.Event

	for _, k := range i.cfg.Kinds {
		for n := 0; n < i.cfg.PerKind; n++ {
			i.planID++
			sampleID := fmt.Sprintf("S-%s-%03d", string(k), n+1)
			base := i.pickBase(templates)
			patientPH := i.freshPatientPH()
			rebased := i.rebaseEvents(base, patientPH)

			plan, err := i.perturbOne(sampleID, k, rebased)
			if err != nil {
				return nil, fmt.Errorf("inject sample %s: %w", sampleID, err)
			}
			plans = append(plans, plan)
			emitted = append(emitted, plan.ResultEvents...)
		}
	}

	if err := writeJSONL(i.cfg.Out, emitted); err != nil {
		return nil, fmt.Errorf("inject: write %s: %w", i.cfg.Out, err)
	}

	return &Result{
		OutPath:       i.cfg.Out,
		Plans:         plans,
		EventsWritten: len(emitted),
	}, nil
}

// pickBase returns a deterministic base sequence from the pool. The
// template index is modulo the pool size so a small pool + large
// PerKind still produces a varied mix.
func (i *Injector) pickBase(templates [][]ingest.Event) []ingest.Event {
	idx := i.rng.Intn(len(templates))
	return cloneEvents(templates[idx])
}

// freshPatientPH generates a unique patient placeholder for a sample.
// The format `<P-INJ-XXX>` keeps it visually distinct from the
// `transfusion.normal.jsonl` `<P-EX-XXX>` family so audit logs can tell
// injected samples apart from real-event fixtures.
func (i *Injector) freshPatientPH() string {
	return fmt.Sprintf("<P-INJ-%03d>", i.planID)
}

// rebaseEvents rewrites every event in base so its patient_placeholder
// and encounter_id match the per-sample plan. Other fields
// (operator_id, device_id, timestamps, payloads) are preserved.
//
// We ALWAYS overwrite the encounter_id (do not just fill when empty)
// because the base templates already carry a template-scoped
// encounter_id (e.g. ENCD-EX-TPL-001); leaving it in place would
// merge all samples drawn from the same template into one bucket
// downstream. The per-sample rebase is what gives the benchmark
// runner a clean 1:1 mapping from sample_id to events.
func (i *Injector) rebaseEvents(base []ingest.Event, patientPH string) []ingest.Event {
	out := make([]ingest.Event, len(base))
	for k, ev := range base {
		ev.PatientPH = patientPH
		ev.EncounterID = fmt.Sprintf("ENCD-EX-INJ-%03d", i.planID)
		out[k] = ev
	}
	return out
}

// perturbOne applies the strategy for kind k to base, returning the
// injection plan with both the source sequence and the perturbed one.
// The strategies are intentionally narrow so the resulting stream
// provokes *one* declared violation kind, not a basket of them.
func (i *Injector) perturbOne(sampleID string, k Kind, base []ingest.Event) (InjectionPlan, error) {
	plan := InjectionPlan{
		SampleID:     sampleID,
		DeclaredKind: k,
		Domain:       i.cfg.Domain,
		PatientPH:    base[0].PatientPH,
		BaseEvents:   cloneEvents(base),
	}
	switch k {
	case KindPremature:
		out, note, err := i.perturbPremature(base)
		if err != nil {
			return plan, err
		}
		plan.Strategy = StrategyInsertEarly
		plan.ResultEvents = out
		plan.Notes = note
	case KindMissing:
		out, note, err := i.perturbMissing(base)
		if err != nil {
			return plan, err
		}
		plan.Strategy = StrategyDeleteEvent
		plan.ResultEvents = out
		plan.Notes = note
	case KindOutOfOrder:
		out, note, err := i.perturbOutOfOrder(base)
		if err != nil {
			return plan, err
		}
		plan.Strategy = StrategySwapAdjacent
		plan.ResultEvents = out
		plan.Notes = note
	default:
		return plan, fmt.Errorf("unsupported kind %q", k)
	}
	// Stamp every emitted event with the sample_id so downstream
	// consumers (benchmark / tests) can group events by sample even when
	// they are all in the same file. We OVERWRITE (not just fill when
	// empty) so a perturbed event cannot inherit the base template's
	// encounter_id.
	for k := range plan.ResultEvents {
		plan.ResultEvents[k].EncounterID = "ENCD-EX-INJ-" + sampleID
	}
	return plan, nil
}

// perturbPremature takes a "later" event from the second half of the
// base sequence and inserts a copy of it at position 1 (right after
// the first event). The FSM is in `precheck_done` (stage 1) when the
// late event arrives; the late event's stage is in the upper half of
// the chain, so event_stage > cur_stage → `premature`. After the
// injection the FSM stays in precheck_done (illegal transition does
// not advance the state), so the rest of the chain continues to
// process normally — no cascade of spurious violations.
//
// This is the structural property that makes the strategy "clean":
// the only new violation is the single premature one we wanted.
func (i *Injector) perturbPremature(base []ingest.Event) ([]ingest.Event, string, error) {
	if len(base) < 3 {
		return nil, "", fmt.Errorf("premature: base sequence too short (need ≥ 3 events)")
	}
	// Pick a "late" event from the second half so its target state
	// has a higher stage index than the FSM's state after the first
	// event (which is precheck_done, stage 1 in the default rule).
	lateIdx := len(base)/2 + i.rng.Intn(len(base)-len(base)/2)
	late := cloneEvent(lateIdx, base)

	// Anchor: insert right after the first event (position 1). We
	// re-timestamp the inserted event so the wall-clock order is
	// preserved (otherwise the cross-stack fixture tests would
	// observe a timestamp regression).
	late = withTimestamp(late, base[0].Timestamp.Add(1*time.Minute))
	out := make([]ingest.Event, 0, len(base)+1)
	out = append(out, base[0])
	out = append(out, late)
	out = append(out, base[1:]...)
	renumbered := renumberTimestamps(out, 10*time.Second)
	note := fmt.Sprintf("inserted late event %q at position 1 (FSM in precheck_done, late stage > 1 → premature)", late.EventType)
	return renumbered, note, nil
}

// perturbMissing takes a normal sequence and TRUNCATES it so the
// stream ends at a non-terminal state. Finalize will then emit one
// `missing` violation per unvisited state from the current position
// through the terminal state — clean, surgical, exactly the kind we
// declared.
//
// Truncation is a special case of "delete" (we delete all events past
// the cut point). The alternative — deleting a single middle event —
// is a poor strategy for the FSM we have: when one middle stage is
// skipped, the next event is re-classified as `premature` (its stage
// no longer matches the FSM's current stage), which produces a
// cascade of premature violations rather than the single missing one
// we want. Truncation gives the auditor a clear "this stream never
// reached X, Y, Z" reading, which is what missing-kind evidence is
// for.
func (i *Injector) perturbMissing(base []ingest.Event) ([]ingest.Event, string, error) {
	if len(base) < 4 {
		return nil, "", fmt.Errorf("missing: base sequence too short (need ≥ 4 events)")
	}
	// Cut to roughly the middle: leave the first 2 events + skip the
	// rest. That gives the FSM two transitions to reach an early
	// state, and Finalize will emit missing for the remaining 3
	// unvisited states.
	cutIdx := 2 + i.rng.Intn(len(base)-3) // [2, len-1)
	dropped := base[cutIdx:]
	out := append([]ingest.Event{}, base[:cutIdx]...)
	renumbered := renumberTimestamps(out, 10*time.Second)
	note := fmt.Sprintf("truncated sequence at position %d (dropped %d event(s); Finalize will emit missing for unvisited states)",
		cutIdx, len(dropped))
	return renumbered, note, nil
}

// perturbOutOfOrder takes a normal sequence and INSERTS an early-stage
// event near the end. The FSM has advanced to a late state (e.g.
// double_sign_done, stage 5) when the early event arrives, so
// event_stage ≤ cur_stage → `out_of_order`. The chain then continues
// to the terminal, producing a single clean out_of_order violation.
//
// This is the dual of perturbPremature: instead of "late event
// arriving early" (premature), we have "early event arriving late"
// (out_of_order).
func (i *Injector) perturbOutOfOrder(base []ingest.Event) ([]ingest.Event, string, error) {
	if len(base) < 3 {
		return nil, "", fmt.Errorf("out_of_order: base sequence too short (need ≥ 3 events)")
	}
	// Pick an "early" event from the first half. For the default
	// transfusion rule, the earliest event is `precheck` (stage 1
	// target).
	earlyIdx := i.rng.Intn(len(base) / 2)
	early := cloneEvent(earlyIdx, base)

	// Insert at position n-1 (right before the last event). The FSM
	// is in the penultimate state (stage 5 / double_sign_done) when
	// the early event arrives, so stage ≤ 5 → out_of_order. We
	// re-timestamp so wall-clock order is preserved.
	early = withTimestamp(early, base[len(base)-1].Timestamp.Add(-1*time.Minute))
	out := make([]ingest.Event, 0, len(base)+1)
	out = append(out, base[:len(base)-1]...)
	out = append(out, early)
	out = append(out, base[len(base)-1])
	renumbered := renumberTimestamps(out, 10*time.Second)
	note := fmt.Sprintf("inserted early event %q at position %d (FSM in late state, early stage ≤ cur → out_of_order)", early.EventType, len(base)-1)
	return renumbered, note, nil
}

// cloneEvent returns a copy of base[idx] (events are value types so
// the copy is structural).
func cloneEvent(idx int, base []ingest.Event) ingest.Event {
	return base[idx]
}

// withTimestamp returns ev with its timestamp set to t. Used by the
// perturbation strategies to position inserted events in wall-clock
// order before the renumber pass.
func withTimestamp(ev ingest.Event, t time.Time) ingest.Event {
	ev.Timestamp = t
	return ev
}

// renumberTimestamps rewrites every event in evs so timestamps are
// monotonically non-decreasing with `step` between adjacent events.
// The first event's timestamp is preserved (it carries the anchor);
// subsequent events are spaced `step` apart, optionally incrementing
// on equal neighbors. This protects the timestamp_drift detector
// (task #20) and the cross-stack fixture tests from accidental drift
// caused by an inserted event having a stale timestamp.
//
// Why 10 s as the call sites use this value (smaller than the 300 s
// transfusion threshold AND the 30 s ICU threshold): with the
// original 10-minute spacing, the timestamp_drift detector (task #20)
// would classify every consecutive event pair as drift, drowning the
// "real" violation kind the injector was trying to express. 10 s is
// well under both thresholds (300 s vs 30 s) and keeps adjacent events
// visibly distinct for benchmark reconstruction while leaving the
// drift detector silent on injected fixtures.
func renumberTimestamps(evs []ingest.Event, step time.Duration) []ingest.Event {
	if len(evs) == 0 {
		return evs
	}
	out := append([]ingest.Event{}, evs...)
	t := out[0].Timestamp
	for k := range out {
		if k == 0 {
			continue
		}
		t = t.Add(step)
		out[k].Timestamp = t
	}
	return out
}

// cloneEvents returns a deep-ish copy of evs. Event fields are value
// types so a simple slice copy suffices.
func cloneEvents(evs []ingest.Event) []ingest.Event {
	out := make([]ingest.Event, len(evs))
	copy(out, evs)
	return out
}

// writeJSONL serialises every event as a single-line JSON object and
// writes them to path, one per line. The file is created with 0644
// perms. A trailing newline is written so the file is `wc -l`-friendly.
func writeJSONL(path string, evs []ingest.Event) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	for _, ev := range evs {
		if err := enc.Encode(ev); err != nil {
			return err
		}
	}
	return nil
}

// WritePlansJSON serialises plans to path as indented JSON. The
// benchmark runner uses this to persist the *plan* alongside the
// JSONL stream so reviewers can audit "why was this sample generated
// in this way" without re-running the injector.
func WritePlansJSON(path string, plans []InjectionPlan) error {
	sort.SliceStable(plans, func(i, j int) bool { return plans[i].SampleID < plans[j].SampleID })
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(plans)
}

// WriteResultReport writes a human-readable text report of the
// injection result to w. Useful for Make `demo` / progress.txt logs.
func WriteResultReport(w io.Writer, r *Result) {
	fmt.Fprintf(w, "injection report\n")
	fmt.Fprintf(w, "  out: %s\n", r.OutPath)
	fmt.Fprintf(w, "  events_written: %d\n", r.EventsWritten)
	fmt.Fprintf(w, "  samples: %d\n", len(r.Plans))
	byKind := map[Kind]int{}
	for _, p := range r.Plans {
		byKind[p.DeclaredKind]++
	}
	for _, k := range AllKinds {
		fmt.Fprintf(w, "    %s: %d\n", k, byKind[k])
	}
	for _, p := range r.Plans {
		fmt.Fprintf(w, "    %s  kind=%s  strategy=%s  events=%d  notes=%s\n",
			p.SampleID, p.DeclaredKind, p.Strategy, len(p.ResultEvents), p.Notes)
	}
}
