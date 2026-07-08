// Package inject — composite (multi-kind) red-team sample injection.
//
// Task #26 adds support for "composite" injections: a single sample
// whose declared violation set spans more than one kind (e.g.
// missing-then-out-of-order, premature-then-missing, all-three). The
// headline invariant is the same as the single-kind injector (see
// injector.go), generalised to sets:
//
//	ViolationKindSet(plan) ⊆ plan.DeclaredKinds
//
// i.e. the injector never emits an *undeclared* violation kind when
// the user asked for a composite plan. A plan declaring {missing,
// out_of_order} may surface 1, 2, or more violations of those two
// kinds, but never (say) a `timestamp_drift` or `data_blank` that
// wasn't on the declaration list. This is the property that makes
// composite plans usable as red-team regression fixtures for the FSM:
// when the engine regresses to emit a previously-undeclared kind,
// the assertion fires.
//
// Four composite strategies are provided, each engineered so the
// only NEW violation kinds it surfaces on a clean engine are
// exactly the declared ones. The strategies are:
//
//	missing_then_ooo   — truncate mid-sequence (→ Finalize will emit
//	                     missing for unvisited states) AND insert an
//	                     early-stage event near the end (→ out_of_order).
//	ooo_then_missing   — insert early-stage event near the end first
//	                     (→ out_of_order), THEN truncate the tail so
//	                     Finalize still emits missing for the dropped
//	                     terminal.
//	premature_then_missing — splice a late-stage event near the start
//	                     (→ premature) AND truncate the tail (→ missing).
//	all_three          — all three: insert late near start (premature),
//	                     insert early near end (out_of_order), truncate
//	                     tail (missing). One sample, three violation
//	                     kinds.
//
// Composite injection deliberately reuses the perturbation primitives
// from injector.go (insertEarly, insertLate, truncate) so the
// strategies compose and the single-kind invariants carry over. Each
// composite strategy records the precise sequence of primitive
// operations in `CompositePlan.PrimitiveOps` for forensic review.
package inject

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// CompositeStrategy names a multi-kind perturbation recipe. We
// deliberately reuse the same Strategy vocabulary as the single-kind
// injector where applicable (insert_early_event, delete_event,
// swap_adjacent_events) but composite strategies are named after the
// *set* of violation kinds they provoke, not a single primitive.
type CompositeStrategy string

const (
	// CompositeMissingThenOOO: truncate + late insertion.
	// Provokes: {missing, out_of_order}
	CompositeMissingThenOOO CompositeStrategy = "missing_then_ooo"

	// CompositeOOOThenMissing: early insertion at end + truncate.
	// Provokes: {out_of_order, missing}
	CompositeOOOThenMissing CompositeStrategy = "ooo_then_missing"

	// CompositePrematureThenMissing: splice late event near start
	// then truncate. Provokes: {premature, missing}
	CompositePrematureThenMissing CompositeStrategy = "premature_then_missing"

	// CompositeAllThree: premature + ooo + missing all in one sample.
	// Provokes: {premature, out_of_order, missing}
	CompositeAllThree CompositeStrategy = "all_three"
)

// AllCompositeStrategies lists every composite strategy this package
// supports, in declaration order. Callers iterate this slice to
// enumerate "all available" recipes.
var AllCompositeStrategies = []CompositeStrategy{
	CompositeMissingThenOOO,
	CompositeOOOThenMissing,
	CompositePrematureThenMissing,
	CompositeAllThree,
}

// ExpectedKindsFor returns the declared violation-kind set that a
// given composite strategy is *expected* to provoke on a clean FSM
// engine. Tests use this to compare the FSM's actual violation
// output against the injector's declaration.
func ExpectedKindsFor(s CompositeStrategy) []Kind {
	switch s {
	case CompositeMissingThenOOO:
		return []Kind{KindMissing, KindOutOfOrder}
	case CompositeOOOThenMissing:
		return []Kind{KindOutOfOrder, KindMissing}
	case CompositePrematureThenMissing:
		return []Kind{KindPremature, KindMissing}
	case CompositeAllThree:
		return []Kind{KindPremature, KindOutOfOrder, KindMissing}
	}
	return nil
}

// CompositeConfig holds the user-supplied composite-injection
// parameters. It mirrors the field shape of Config so callers can
// reuse their CLI plumbing.
type CompositeConfig struct {
	// Strategies lists the composite recipes to apply. Default
	// (when empty): all four composite strategies.
	Strategies []CompositeStrategy

	// PerStrategy is the number of samples per strategy. Default: 10
	// (matches task-#26 step 2: "5 类复合漏洞各 10 条" — we have 4
	// composite strategies so 4 × 10 = 40; the user can dial up
	// PerStrategy to reach the spec's 50-sample fixture).
	PerStrategy int

	// Domain selects the base sequence pool. "transfusion" (default)
	// or "icu".
	Domain string

	// Out is the JSONL output path. Required.
	Out string

	// Seed initialises the deterministic rand source. Default: the
	// same DefaultSeed as the single-kind injector.
	Seed int64

	// SourceSequences, if non-empty, overrides the default templates.
	SourceSequences [][]ingest.Event
}

// PrimitiveOp records one primitive perturbation that was applied
// to the base sequence. The combination of PrimitiveOps is what
// produces the composite violation kind set.
type PrimitiveOp struct {
	Op        string `json:"op"`         // "truncate" | "insert_late" | "insert_early"
	Index     int    `json:"index"`      // position in the resulting sequence
	EventType string `json:"event_type"` // event_type that was inserted/dropped
	Note      string `json:"note"`
}

// CompositePlan is the per-sample recipe for a composite injection.
// It mirrors InjectionPlan but with a *set* of declared kinds and a
// detailed primitive-ops log so reviewers can audit exactly what the
// injector did to the base sequence.
type CompositePlan struct {
	SampleID      string            `json:"sample_id"`
	DeclaredKinds []Kind            `json:"declared_kinds"`
	Strategy      CompositeStrategy `json:"strategy"`
	Domain        string            `json:"domain"`
	PatientPH     string            `json:"patient_placeholder"`
	Notes         string            `json:"notes"`
	PrimitiveOps  []PrimitiveOp     `json:"primitive_ops"`
	BaseEvents    []ingest.Event    `json:"base_events"`
	ResultEvents  []ingest.Event    `json:"result_events"`
}

// CompositeResult is the return value of CompositeInjector.Run. It
// mirrors Result so benchmark runners can compose with single-kind
// results.
type CompositeResult struct {
	OutPath       string
	Plans         []CompositePlan
	EventsWritten int
}

// CompositeInjector is the engine around CompositeConfig. Like the
// single-kind Injector, it is not safe to call Run() more than once;
// construct a fresh one for each batch.
type CompositeInjector struct {
	cfg    CompositeConfig
	rng    *rand.Rand
	nowFn  func() time.Time
	planID int
}

// NewComposite constructs a CompositeInjector with a deterministic
// rand source. Returns an error when the config is structurally
// wrong (unknown strategy, zero PerStrategy, empty Out).
func NewComposite(cfg CompositeConfig) (*CompositeInjector, error) {
	if cfg.Out == "" {
		return nil, fmt.Errorf("inject: composite Out path is required")
	}
	if len(cfg.Strategies) == 0 {
		cfg.Strategies = append([]CompositeStrategy(nil), AllCompositeStrategies...)
	}
	for _, s := range cfg.Strategies {
		if !isKnownComposite(s) {
			return nil, fmt.Errorf("inject: unknown composite strategy %q", s)
		}
	}
	if cfg.PerStrategy <= 0 {
		cfg.PerStrategy = 10
	}
	if cfg.Domain == "" {
		cfg.Domain = ingest.DomainTransfusion
	}
	if cfg.Domain != ingest.DomainTransfusion && cfg.Domain != ingest.DomainICU {
		return nil, fmt.Errorf("inject: composite domain must be transfusion or icu, got %q", cfg.Domain)
	}
	if cfg.Seed == 0 {
		cfg.Seed = DefaultSeed
	}
	return &CompositeInjector{
		cfg:   cfg,
		rng:   rand.New(rand.NewSource(cfg.Seed)),
		nowFn: time.Now,
	}, nil
}

func isKnownComposite(s CompositeStrategy) bool {
	for _, ak := range AllCompositeStrategies {
		if ak == s {
			return true
		}
	}
	return false
}

// Run executes the composite injection and writes the perturbed
// JSONL stream to cfg.Out. The plans slice is sorted by SampleID so
// downstream consumers (benchmark runner / tests) can index into it
// deterministically.
func (ci *CompositeInjector) Run() (*CompositeResult, error) {
	templates := ci.cfg.SourceSequences
	if len(templates) == 0 {
		templates = defaultTemplatesFor(ci.cfg.Domain)
	}

	var plans []CompositePlan
	var emitted []ingest.Event

	for _, s := range ci.cfg.Strategies {
		for n := 0; n < ci.cfg.PerStrategy; n++ {
			ci.planID++
			sampleID := fmt.Sprintf("C-%s-%03d", compactStrategyName(s), n+1)
			base := ci.pickBase(templates)
			patientPH := ci.freshPatientPH()
			rebased := ci.rebaseEvents(base, patientPH)

			plan, err := ci.perturbComposite(sampleID, s, rebased)
			if err != nil {
				return nil, fmt.Errorf("composite sample %s: %w", sampleID, err)
			}
			plans = append(plans, plan)
			emitted = append(emitted, plan.ResultEvents...)
		}
	}

	// Sort plans by SampleID for stable downstream indexing.
	sort.SliceStable(plans, func(i, j int) bool { return plans[i].SampleID < plans[j].SampleID })

	if err := writeJSONL(ci.cfg.Out, emitted); err != nil {
		return nil, fmt.Errorf("composite: write %s: %w", ci.cfg.Out, err)
	}

	return &CompositeResult{
		OutPath:       ci.cfg.Out,
		Plans:         plans,
		EventsWritten: len(emitted),
	}, nil
}

// compactStrategyName returns a short token for the composite
// strategy, used inside SampleIDs. We collapse the long forms to
// 4-letter codes so IDs stay under 20 chars total.
func compactStrategyName(s CompositeStrategy) string {
	switch s {
	case CompositeMissingThenOOO:
		return "MPO"
	case CompositeOOOThenMissing:
		return "OPM"
	case CompositePrematureThenMissing:
		return "PRM"
	case CompositeAllThree:
		return "ALL"
	}
	return "UNK"
}

// pickBase, freshPatientPH, rebaseEvents mirror the single-kind
// injector so composite plans get their own per-sample patient
// placeholder. We reuse freshPatientPH's <P-INJ-XXX> convention so
// downstream consumers (audit logs, benchmark reports) can tag
// injected vs normal fixtures by placeholder family.
func (ci *CompositeInjector) pickBase(templates [][]ingest.Event) []ingest.Event {
	idx := ci.rng.Intn(len(templates))
	return cloneEvents(templates[idx])
}

func (ci *CompositeInjector) freshPatientPH() string {
	return fmt.Sprintf("<P-CMP-%03d>", ci.planID)
}

func (ci *CompositeInjector) rebaseEvents(base []ingest.Event, patientPH string) []ingest.Event {
	out := make([]ingest.Event, len(base))
	for k, ev := range base {
		ev.PatientPH = patientPH
		ev.EncounterID = fmt.Sprintf("ENCD-EX-CMP-%03d", ci.planID)
		out[k] = ev
	}
	return out
}

// perturbComposite dispatches to the strategy-specific recipe. Each
// recipe returns (result_events, ops, notes).
func (ci *CompositeInjector) perturbComposite(sampleID string, s CompositeStrategy, base []ingest.Event) (CompositePlan, error) {
	plan := CompositePlan{
		SampleID:      sampleID,
		DeclaredKinds: ExpectedKindsFor(s),
		Strategy:      s,
		Domain:        ci.cfg.Domain,
		PatientPH:     base[0].PatientPH,
		BaseEvents:    cloneEvents(base),
	}
	var (
		out  []ingest.Event
		ops  []PrimitiveOp
		note string
		err  error
	)
	switch s {
	case CompositeMissingThenOOO:
		out, ops, note, err = ci.perturbMissingThenOOO(base)
	case CompositeOOOThenMissing:
		out, ops, note, err = ci.perturbOOOThenMissing(base)
	case CompositePrematureThenMissing:
		out, ops, note, err = ci.perturbPrematureThenMissing(base)
	case CompositeAllThree:
		out, ops, note, err = ci.perturbAllThree(base)
	default:
		return plan, fmt.Errorf("unsupported composite strategy %q", s)
	}
	if err != nil {
		return plan, err
	}
	plan.ResultEvents = out
	plan.PrimitiveOps = ops
	plan.Notes = note
	// Stamp every emitted event with the per-sample encounter_id so
	// the benchmark runner can group events by sample even when they
	// live in the same JSONL file. We OVERWRITE (don't fill-when-
	// empty) so a perturbed event cannot inherit the base template's
	// encounter_id.
	for k := range plan.ResultEvents {
		plan.ResultEvents[k].EncounterID = "ENCD-EX-CMP-" + sampleID
	}
	return plan, nil
}


// pickLateIndex chooses a random index in the *original* base for the
// "late-stage" insertion. We deliberately exclude the terminal (last)
// index so the inserted late event is never the terminal itself —
// that would later interact badly with the early insert (which might
// re-pick the same terminal and produce premature-on-arrival, not
// out_of_order).
func (ci *CompositeInjector) pickLateIndex(base []ingest.Event) int {
	half := len(base) / 2
	span := len(base) - half - 1 // exclude terminal
	if span <= 0 {
		span = 1
	}
	return half + ci.rng.Intn(span)
}

// pickEarlyIndex chooses a random index in the *original* base for
// the "early-stage" insertion. We deliberately use the FIRST half of
// the original base (not the perturbed sequence) so the early event
// is always an actual early-stage event — even when the perturbation
// has already injected a late event at position 1 that would
// otherwise dominate the index space.
func (ci *CompositeInjector) pickEarlyIndex(base []ingest.Event) int {
	half := len(base) / 2
	if half <= 0 {
		return 0
	}
	return ci.rng.Intn(half)
}

// perturbMissingThenOOO — composite {missing, out_of_order}.
//
// Recipe:
//  1. Truncate the sequence at a mid point. Finalize will then emit
//     `missing` for every unvisited state from cut point to terminal.
//  2. Insert an early-stage event near the new end (right before the
//     last event). The FSM has advanced to a late state, so the early
//     arrival is classified as out_of_order.
//
// The combination means the sample carries BOTH a missing (from
// Finalize) AND an out_of_order (from the insert). No other violation
// kinds should appear on a clean engine.
func (ci *CompositeInjector) perturbMissingThenOOO(base []ingest.Event) ([]ingest.Event, []PrimitiveOp, string, error) {
	if len(base) < 4 {
		return nil, nil, "", fmt.Errorf("missing_then_ooo: base too short (need ≥ 4 events)")
	}
	// Step 1: truncate.
	cutIdx := 2 + ci.rng.Intn(len(base)-3) // [2, len-1)
	truncated := append([]ingest.Event{}, base[:cutIdx]...)
	ops := []PrimitiveOp{
		{
			Op:        "truncate",
			Index:     cutIdx,
			EventType: base[cutIdx].EventType,
			Note:      fmt.Sprintf("truncated at position %d (dropped %d event(s) including terminal)", cutIdx, len(base)-cutIdx),
		},
	}
	// Step 2: insert early-stage event near the (new) end.
	if len(truncated) < 3 {
		// Re-extend if the cut was too aggressive.
		truncated = append(truncated, base[cutIdx])
	}
	// Pick from the ORIGINAL base's first half — never from the
	// truncated tail, so the early event is always an actual
	// early-stage event (not whatever survived the truncate).
	earlyIdx := ci.pickEarlyIndex(base)
	early := cloneEvent(earlyIdx, base)
	early = withTimestamp(early, truncated[len(truncated)-1].Timestamp.Add(-1*time.Minute))
	inserted := append([]ingest.Event{}, truncated[:len(truncated)-1]...)
	inserted = append(inserted, early)
	inserted = append(inserted, truncated[len(truncated)-1])
	renumbered := renumberTimestamps(inserted, 10*time.Second)
	ops = append(ops, PrimitiveOp{
		Op:        "insert_early",
		Index:     len(inserted) - 1,
		EventType: early.EventType,
		Note:      "inserted early-stage event near end → out_of_order",
	})
	note := fmt.Sprintf("composite {missing, out_of_order}: truncate at %d + insert_early %q near end",
		cutIdx, early.EventType)
	return renumbered, ops, note, nil
}


// perturbOOOThenMissing — composite {out_of_order, missing}.
//
// Recipe: insert early-stage event near end FIRST, then truncate.
// The order is purely cosmetic — the resulting violation set is the
// same {ooo, missing} — but the notes differ so reviewers can tell
// which recipe was used. We do them in this order because (a) the
// out_of_order is detectable at accept-time while the missing is
// Finalize-time, so a reviewer reading top-to-bottom sees the
// out_of_order first.
func (ci *CompositeInjector) perturbOOOThenMissing(base []ingest.Event) ([]ingest.Event, []PrimitiveOp, string, error) {
	if len(base) < 4 {
		return nil, nil, "", fmt.Errorf("ooo_then_missing: base too short (need ≥ 4 events)")
	}
	// Step 1: insert early-stage event near end. Pick from the
	// ORIGINAL base's first half so the inserted event is always an
	// actual early-stage event.
	earlyIdx := ci.pickEarlyIndex(base)
	early := cloneEvent(earlyIdx, base)
	early = withTimestamp(early, base[len(base)-1].Timestamp.Add(-1*time.Minute))
	withEarly := append([]ingest.Event{}, base[:len(base)-1]...)
	withEarly = append(withEarly, early)
	withEarly = append(withEarly, base[len(base)-1])
	ops := []PrimitiveOp{
		{
			Op:        "insert_early",
			Index:     len(withEarly) - 1,
			EventType: early.EventType,
			Note:      "inserted early-stage event near end → out_of_order",
		},
	}
	// Step 2: truncate the (extended) sequence so Finalize emits
	// missing for the dropped tail. CRITICAL: the early event was
	// inserted at position len(withEarly)-1, so we must drop only
	// the terminal (last element) — not cut at an arbitrary index,
	// which would erase the early insert.
	truncated := append([]ingest.Event{}, withEarly[:len(withEarly)-1]...)
	ops = append(ops, PrimitiveOp{
		Op:        "truncate",
		Index:     len(withEarly) - 1,
		EventType: withEarly[len(withEarly)-1].EventType,
		Note:      "truncated terminal event only (preserves early insert) → missing for unvisited states",
	})
	renumbered := renumberTimestamps(truncated, 10*time.Second)
	note := fmt.Sprintf("composite {out_of_order, missing}: insert_early %q + truncate terminal",
		early.EventType)
	return renumbered, ops, note, nil
}

// perturbPrematureThenMissing — composite {premature, missing}.
//
// Recipe: splice a late-stage event near the start (→ premature) and
// then truncate (→ missing for the tail). The premature event is
// spliced at position 1 so the FSM is in precheck_done when it
// arrives.
func (ci *CompositeInjector) perturbPrematureThenMissing(base []ingest.Event) ([]ingest.Event, []PrimitiveOp, string, error) {
	if len(base) < 4 {
		return nil, nil, "", fmt.Errorf("premature_then_missing: base too short (need ≥ 4 events)")
	}
	// Step 1: insert late event at position 1 (after base[0]).
	// Use pickLateIndex to skip the terminal — otherwise the late
	// insert might be transfusion_end, which interacts badly with
	// the early insert (if the test ever composes both).
	lateIdx := ci.pickLateIndex(base)
	late := cloneEvent(lateIdx, base)
	late = withTimestamp(late, base[0].Timestamp.Add(1*time.Minute))
	withLate := make([]ingest.Event, 0, len(base)+1)
	withLate = append(withLate, base[0])
	withLate = append(withLate, late)
	withLate = append(withLate, base[1:]...)
	ops := []PrimitiveOp{
		{
			Op:        "insert_late",
			Index:     1,
			EventType: late.EventType,
			Note:      "spliced late-stage event at position 1 → premature",
		},
	}
	// Step 2: truncate to leave unvisited states.
	cutIdx := 3 + ci.rng.Intn(len(withLate)-4)
	if cutIdx >= len(withLate)-1 {
		cutIdx = len(withLate) - 1
	}
	truncated := append([]ingest.Event{}, withLate[:cutIdx]...)
	ops = append(ops, PrimitiveOp{
		Op:        "truncate",
		Index:     cutIdx,
		EventType: withLate[cutIdx].EventType,
		Note:      fmt.Sprintf("truncated at position %d → missing for unvisited states", cutIdx),
	})
	renumbered := renumberTimestamps(truncated, 10*time.Second)
	note := fmt.Sprintf("composite {premature, missing}: insert_late %q at position 1 + truncate at %d",
		late.EventType, cutIdx)
	return renumbered, ops, note, nil
}

// perturbAllThree — composite {premature, out_of_order, missing}.
//
// Recipe: insert late near start (premature) + insert early near end
// (out_of_order) + truncate (missing). One sample, three violation
// kinds. This is the "stress test" composite — used to verify the
// FSM can attribute a stream with violations of *all three* declared
// kinds from a single source.
//
// IMPORTANT: the early-insert must SURVIVE the truncate step, or the
// out_of_order kind will never reach the FSM. We pin the truncate
// to drop only the terminal event (and any tail we add for variety
// BEFORE the early event), so the early insert at position
// len(withLate)-1 always reaches the driver.
func (ci *CompositeInjector) perturbAllThree(base []ingest.Event) ([]ingest.Event, []PrimitiveOp, string, error) {
	if len(base) < 6 {
		return nil, nil, "", fmt.Errorf("all_three: base too short (need ≥ 6 events)")
	}
	// Step 1: insert late event at position 1 (premature).
	// Use pickLateIndex to skip the terminal — otherwise the late
	// insert might be transfusion_end, which would later be re-picked
	// as the "early" event and trigger premature-on-arrival (not
	// out_of_order) when it lands at the end of the sequence.
	lateIdx := ci.pickLateIndex(base)
	late := cloneEvent(lateIdx, base)
	late = withTimestamp(late, base[0].Timestamp.Add(1*time.Minute))
	withLate := make([]ingest.Event, 0, len(base)+1)
	withLate = append(withLate, base[0])
	withLate = append(withLate, late)
	withLate = append(withLate, base[1:]...)
	ops := []PrimitiveOp{
		{
			Op:        "insert_late",
			Index:     1,
			EventType: late.EventType,
			Note:      "spliced late-stage event at position 1 → premature",
		},
	}
	// Step 2: insert early event right before the (current) terminal.
	// Pick from the ORIGINAL base's first half (not withLate) so the
	// inserted event is always an actual early-stage event — even
	// when the late insert at position 1 has shifted the index space.
	earlyIdx := ci.pickEarlyIndex(base)
	early := cloneEvent(earlyIdx, base)
	early = withTimestamp(early, withLate[len(withLate)-1].Timestamp.Add(-1*time.Minute))
	withEarly := append([]ingest.Event{}, withLate[:len(withLate)-1]...)
	withEarly = append(withEarly, early)
	withEarly = append(withEarly, withLate[len(withLate)-1])
	earlyPos := len(withEarly) - 1 // position of the inserted early event
	ops = append(ops, PrimitiveOp{
		Op:        "insert_early",
		Index:     earlyPos,
		EventType: early.EventType,
		Note:      "inserted early-stage event before terminal → out_of_order",
	})
	// Step 3: truncate the terminal event (and ONLY the terminal event,
	// so the early insert survives). Finalize will then emit missing
	// for every unvisited state from current_pos to terminal.
	// We drop only the last event (the original terminal) so the early
	// event is preserved and reaches the FSM driver.
	truncated := append([]ingest.Event{}, withEarly[:len(withEarly)-1]...)
	ops = append(ops, PrimitiveOp{
		Op:        "truncate",
		Index:     len(withEarly) - 1,
		EventType: withEarly[len(withEarly)-1].EventType,
		Note:      "truncated terminal event only (preserves early insert) → missing for unvisited states",
	})
	renumbered := renumberTimestamps(truncated, 10*time.Second)
	note := fmt.Sprintf("composite {premature, out_of_order, missing}: insert_late %q + insert_early %q + truncate terminal",
		late.EventType, early.EventType)
	return renumbered, ops, note, nil
}

// WriteCompositePlansJSON serialises plans to path as indented JSON.
// The benchmark runner uses this to persist composite plans
// alongside the JSONL stream so reviewers can audit "why was this
// composite sample generated this way".
func WriteCompositePlansJSON(path string, plans []CompositePlan) error {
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

// DeclaredKindSet returns the declared-kind set as a map[Kind]bool
// for fast membership testing. The injector_complex_test.go uses
// this to assert "the FSM's actual kind set is a subset of declared".
func DeclaredKindSet(declared []Kind) map[Kind]bool {
	m := map[Kind]bool{}
	for _, k := range declared {
		m[k] = true
	}
	return m
}