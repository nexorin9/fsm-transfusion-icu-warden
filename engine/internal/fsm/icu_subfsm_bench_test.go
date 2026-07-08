package fsm

import (
	"math/rand"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// icuSubFSMBenchChain builds a stream of n events for a single patient
// that exercises the alert sub-FSM. Every ~50th event is an alert
// (AlertFlag=true) and every alert is followed by an ack / resolve pair
// (or a stacked-alert in the 4th of 5 alert cycles, to exercise the
// promoted-to-escalated path). A handful of events also have alerts
// that time out (~5% of alerts) to exercise the CheckTimeout path.
//
// We deliberately do NOT throw 5-min gaps into this stream because
// task #20 owns timestamp_drift detection. This benchmark focuses on
// the sub-FSM path; the goal is "sub-FSM in 1000 events ≤ 1s" so we
// can argue the sub-FSM did not add an unreasonable constant to the
// main FSM's per-event cost.
func icuSubFSMBenchChain(rng *rand.Rand, n int) []ingest.Event {
	evs := make([]ingest.Event, 0, n)
	patients := []string{"<P-EX-001>", "<P-EX-002>", "<P-EX-003>", "<P-EX-004>"}
	legal := []string{"admit", "baseline_set", "monitoring_loop", "sample_collected", "alert_evaluated", "discharge"}
	base := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	patient := patients[0]
	step := 0
	alertCounter := 0
	for i := 0; i < n; i++ {
		if i%200 == 0 && i > 0 {
			patient = patients[rng.Intn(len(patients))]
			step = 0
		}

		// Every 50th event: trigger an alert.
		if i > 0 && i%50 == 0 {
			alertCounter++
			ts := base.Add(time.Duration(i) * time.Second)
			evs = append(evs, mkICUAlertEvent("monitoring_loop", patient, "<OP-N1>", "<DEV-1>", ts, true))
			// 90% of the time, ack + resolve follow. 10% of the time
			// we time out (no resolve), to exercise CheckTimeout.
			if rng.Intn(10) < 9 {
				evs = append(evs, mkICUCycleEvent(ICUEventAlertSubAck, patient, "<OP-N1>",
					ts.Add(10*time.Second)))
				if alertCounter%5 == 0 {
					// Stacked-alert scenario: escalate directly.
					evs = append(evs, mkICUCycleEvent(ICUEventAlertSubEscalate, patient, "<OP-N2>",
						ts.Add(20*time.Second)))
					evs = append(evs, mkICUCycleEvent(ICUEventAlertSubResolve, patient, "<OP-N2>",
						ts.Add(30*time.Second)))
				} else {
					evs = append(evs, mkICUCycleEvent(ICUEventAlertSubResolve, patient, "<OP-N1>",
						ts.Add(20*time.Second)))
				}
			}
			continue
		}

		et := legal[step%len(legal)]
		evs = append(evs, ingest.Event{
			Domain:    ingest.DomainICU,
			PatientPH: patient,
			EventType: et,
			DevicePH:  "<DEV-001>",
			Timestamp: base.Add(time.Duration(i) * time.Second),
			ICU: &ingest.ICUPayload{
				SampleType: "vital_sign",
				VitalSign:  "hr",
				Value:      80,
				Unit:       "bpm",
			},
		})
		step++
	}
	return evs
}

// BenchmarkAlertSubFSM_1k runs 1000 events through the ICU FSM with
// the alert sub-FSM enabled. Spec target (task #19): ≤ 1s.
func BenchmarkAlertSubFSM_1k(b *testing.B) {
	rules := loadICUAlertRulesBench(b)
	rng := rand.New(rand.NewSource(20260708))
	events := icuSubFSMBenchChain(rng, 1000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f := NewICUFSM(rules, "<P-EX-001>")
		for _, e := range events {
			_, _ = f.Accept(e)
		}
		f.Finalize()
	}
}

// TestAlertSubFSM_Performance1kUnder1s is a hard wall-clock assertion
// matching the spec target: alert sub-FSM in 1000 events ≤ 1s. The
// spec.md depth budget is "FSM in 3000 events ≤ 5s" (task #22); the
// alert-enabled variant is allowed a tighter budget (1000 events ≤ 1s)
// because the alert sub-FSM is structurally simpler than the main FSM
// (5 states vs 6, fewer branches per event).
func TestAlertSubFSM_Performance1kUnder1s(t *testing.T) {
	if testing.Short() {
		t.Skip("skip in -short")
	}
	rules := loadICUAlertRulesBenchT(t)
	rng := rand.New(rand.NewSource(20260708))
	events := icuSubFSMBenchChain(rng, 1000)
	start := time.Now()
	f := NewICUFSM(rules, "<P-EX-001>")
	for _, e := range events {
		_, _ = f.Accept(e)
	}
	f.Finalize()
	elapsed := time.Since(start)
	if elapsed > 1*time.Second {
		t.Errorf("1000 events with alert sub-FSM took %v, want ≤ 1s", elapsed)
	}
	t.Logf("1000 events with alert sub-FSM processed in %v (%.2f µs/event)",
		elapsed, float64(elapsed.Microseconds())/1000.0)
	vs := f.Violations()
	t.Logf("violations emitted: %d (alert_count=%d, escalated_count=%d, missing_ack=%d, missing_escalate=%d, stuck=%d)",
		len(vs),
		f.SubAlertFSM().AlertCount(),
		f.SubAlertFSM().EscalatedCount(),
		f.SubAlertFSM().MissingAckCount(),
		f.SubAlertFSM().MissingEscalateCount(),
		f.SubAlertFSM().StuckMissingCount())
}

func loadICUAlertRulesBench(b *testing.B) *Rules {
	b.Helper()
	r, err := LoadRules(repoRootForBench(b) + "/rules/icu.alert.json")
	if err != nil {
		b.Fatalf("load icu alert rules: %v", err)
	}
	return r
}

func loadICUAlertRulesBenchT(t *testing.T) *Rules {
	t.Helper()
	r, err := LoadRules(repoRoot(t) + "/rules/icu.alert.json")
	if err != nil {
		t.Fatalf("load icu alert rules: %v", err)
	}
	return r
}
