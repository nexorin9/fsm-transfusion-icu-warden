package fsm

import (
	"math/rand"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// icuBenchChain builds a stream of n events for a single patient. The
// chain follows the legal ICU loop (admit → baseline_set → monitoring_loop
// → sample_collected/alert_evaluated ↔ … → discharge) repeatedly, with
// ~every 47th event deliberately injected as an out-of-order event so the
// FSM has real work to do (vs. just happy-path). New patient every 200
// events to exercise the per-patient state separation path.
func icuBenchChain(rng *rand.Rand, n int) []ingest.Event {
	evs := make([]ingest.Event, 0, n)
	patients := []string{"<P-EX-001>", "<P-EX-002>", "<P-EX-003>", "<P-EX-004>"}
	legal := []string{"admit", "baseline_set", "monitoring_loop", "sample_collected", "alert_evaluated", "discharge"}
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	patient := patients[0]
	step := 0
	for i := 0; i < n; i++ {
		if i%200 == 0 && i > 0 {
			patient = patients[rng.Intn(len(patients))]
			step = 0
		}
		et := legal[step%len(legal)]
		if i%47 == 0 && step > 0 {
			// Go back one stage → illegal "out_of_order" or "premature".
			et = legal[(step-1+len(legal))%len(legal)]
		}
		evs = append(evs, ingest.Event{
			Domain:    ingest.DomainICU,
			PatientPH: patient,
			EventType: et,
			DevicePH:  "<DEV-001>",
			Timestamp: base.Add(time.Duration(i) * time.Second),
		})
		step++
	}
	return evs
}

// BenchmarkICUFSM_3k runs 3000 events through the ICU FSM. Spec.md
// performance budget: ≤ 5s.
func BenchmarkICUFSM_3k(b *testing.B) {
	rules := loadICURulesBench(b)
	rng := rand.New(rand.NewSource(20260708))
	events := icuBenchChain(rng, 3000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f := NewICUFSM(rules, "<P-EX-001>")
		for _, e := range events {
			_, _ = f.Accept(e)
		}
		f.Finalize()
	}
}

// TestICUFSM_Performance3kUnder5s is a hard wall-clock assertion matching
// the depth-budget requirement (c) "≥ 3000 events ≤ 5s".
func TestICUFSM_Performance3kUnder5s(t *testing.T) {
	if testing.Short() {
		t.Skip("skip in -short")
	}
	rules := loadICURulesBenchT(t)
	rng := rand.New(rand.NewSource(20260708))
	events := icuBenchChain(rng, 3000)
	start := time.Now()
	f := NewICUFSM(rules, "<P-EX-001>")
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

// TestICUFSM_Performance3kLargeBench (task #22) is the ICU-domain
// counterpart to the transfusion multi-patient bench.  The same
// 3000-event cross-domain stream is filtered to ICU events and
// driven through a single ICUFSM instance.  The 5-second wall-clock
// budget is the spec.md depth-budget (c) requirement, and ICU has
// more checks per event (drift + sub-FSM + 5 violation kinds), so
// this is the more aggressive half of the benchmark.
func TestICUFSM_Performance3kLargeBench(t *testing.T) {
	if testing.Short() {
		t.Skip("skip in -short")
	}
	rules := loadICURulesBenchT(t)
	stream := SynthesizeLargeBenchStream(defaultBenchLargeConfig())
	var iEvents []ingest.Event
	for _, e := range stream {
		if e.Domain == ingest.DomainICU {
			iEvents = append(iEvents, e)
		}
	}
	t.Logf("filtered to %d ICU events out of %d total", len(iEvents), len(stream))

	start := time.Now()
	f := NewICUFSM(rules, "<P-EX-BENCH-001>")
	for _, e := range iEvents {
		_, _ = f.Accept(e)
	}
	f.Finalize()
	elapsed := time.Since(start)

	if elapsed > 5*time.Second {
		t.Errorf("%d ICU events took %v, want ≤ 5s", len(iEvents), elapsed)
	}
	t.Logf("icu: %d events in %v (%.2f µs/event), violations=%d",
		len(iEvents), elapsed,
		float64(elapsed.Microseconds())/float64(len(iEvents)),
		len(f.Violations()))
}

func loadICURulesBench(b *testing.B) *Rules {
	b.Helper()
	r, err := LoadRules(repoRootForBench(b) + "/rules/icu.default.json")
	if err != nil {
		b.Fatalf("load icu rules: %v", err)
	}
	return r
}

func loadICURulesBenchT(t *testing.T) *Rules {
	t.Helper()
	r, err := LoadRules(repoRoot(t) + "/rules/icu.default.json")
	if err != nil {
		t.Fatalf("load icu rules: %v", err)
	}
	return r
}