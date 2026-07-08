package fsm

import (
	"math/rand"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// benchChain builds a stream of n events for a single patient. The chain
// follows the legal pipeline N times, with one of every ~47 events
// deliberately injected as an out-of-order event so the FSM has real work
// to do (vs. just happy-path). New patient every 200 events to exercise
// the per-patient state separation path.
func benchChain(rng *rand.Rand, n int) []ingest.Event {
	evs := make([]ingest.Event, 0, n)
	patients := []string{"<P-EX-001>", "<P-EX-002>", "<P-EX-003>", "<P-EX-004>"}
	operators := []string{"<OP-001>", "<OP-002>", "<OP-003>", "<OP-004>", "<OP-005>", "<OP-006>"}
	legal := []string{"precheck", "crossmatch_done", "blood_issued", "transfusion_start", "double_sign_done", "transfusion_end"}
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	patient := patients[0]
	step := 0
	for i := 0; i < n; i++ {
		if i%200 == 0 && i > 0 {
			patient = patients[rng.Intn(len(patients))]
			step = 0
		}
		// Every ~47th event, inject an out-of-order event.
		et := legal[step%len(legal)]
		if i%47 == 0 && step > 0 {
			et = legal[(step-1+len(legal))%len(legal)] // go back one stage
		}
		evs = append(evs, ingest.Event{
			Domain:     ingest.DomainTransfusion,
			PatientPH:  patient,
			EventType:  et,
			OperatorPH: operators[rng.Intn(len(operators))],
			DevicePH:   "<DEV-001>",
			Timestamp:  base.Add(time.Duration(i) * time.Second),
		})
		step++
	}
	return evs
}

// BenchmarkTransfusionFSM_3k runs 3000 events through the FSM. Spec.md
// performance budget: ≤ 5s. b.ResetTimer is set after the seed so the
// reported ns/op reflects only the FSM work.
func BenchmarkTransfusionFSM_3k(b *testing.B) {
	rules := loadRulesForBench(b, "transfusion.default.json")
	rng := rand.New(rand.NewSource(20260708))
	events := benchChain(rng, 3000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f := NewTransfusionFSM(rules, "<P-EX-001>")
		for _, e := range events {
			_, _ = f.Accept(e)
		}
		f.Finalize()
	}
}

// TestTransfusionFSM_Performance3kUnder5s is a hard wall-clock assertion
// matching the depth-budget requirement (c) "≥ 3000 events ≤ 5s".
func TestTransfusionFSM_Performance3kUnder5s(t *testing.T) {
	if testing.Short() {
		t.Skip("skip in -short")
	}
	rules := loadDefaultRules(t)
	rng := rand.New(rand.NewSource(20260708))
	events := benchChain(rng, 3000)
	start := time.Now()
	f := NewTransfusionFSM(rules, "<P-EX-001>")
	for _, e := range events {
		_, _ = f.Accept(e)
	}
	f.Finalize()
	elapsed := time.Since(start)
	if elapsed > 5*time.Second {
		t.Errorf("3000 events took %v, want ≤ 5s", elapsed)
	}
	t.Logf("3000 events processed in %v (%.2f µs/event)", elapsed, float64(elapsed.Microseconds())/3000.0)
	vs := f.Violations()
	t.Logf("violations emitted: %d", len(vs))
}

// TestTransfusionFSM_Performance3kLargeBench (task #22) runs the
// multi-patient cross-domain synthesised stream through the
// TransfusionFSM, filtering to transfusion events only. The 3000-event
// stream contains ≥50 distinct patient placeholders and 4 kinds of
// violations (premature / missing / out_of_order / timestamp_drift),
// so the FSM exercises its full state-graph path — not just the
// happy chain. The wall-clock budget is still ≤ 5s (spec.md depth
// budget (c) "≥ 3000 events ≤ 5s").
func TestTransfusionFSM_Performance3kLargeBench(t *testing.T) {
	if testing.Short() {
		t.Skip("skip in -short")
	}
	rules := loadDefaultRules(t)
	stream := SynthesizeLargeBenchStream(defaultBenchLargeConfig())
	// Filter to transfusion events only — the cross-domain stream
	// emits both domains, but the per-FSM bench should measure
	// per-domain work.
	var tEvents []ingest.Event
	for _, e := range stream {
		if e.Domain == ingest.DomainTransfusion {
			tEvents = append(tEvents, e)
		}
	}
	t.Logf("filtered to %d transfusion events out of %d total", len(tEvents), len(stream))

	start := time.Now()
	// Run all events through a single FSM instance — this measures
	// the case where a single "patient" encounters every event
	// (worst-case path; the spec is about per-FSM throughput).
	f := NewTransfusionFSM(rules, "<P-EX-BENCH-001>")
	for _, e := range tEvents {
		_, _ = f.Accept(e)
	}
	f.Finalize()
	elapsed := time.Since(start)

	if elapsed > 5*time.Second {
		t.Errorf("%d transfusion events took %v, want ≤ 5s", len(tEvents), elapsed)
	}
	t.Logf("transfusion: %d events in %v (%.2f µs/event), violations=%d",
		len(tEvents), elapsed,
		float64(elapsed.Microseconds())/float64(len(tEvents)),
		len(f.Violations()))
}

func loadRulesForBench(b *testing.B, name string) *Rules {
	b.Helper()
	path := filepath.Join(repoRootForBench(b), "rules", name)
	r, err := LoadRules(path)
	if err != nil {
		b.Fatalf("load rules: %v", err)
	}
	return r
}

func repoRootForBench(b *testing.B) string {
	b.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	root, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))
	if err != nil {
		b.Fatalf("abs: %v", err)
	}
	return root
}
