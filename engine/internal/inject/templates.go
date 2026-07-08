package inject

import (
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// defaultTemplatesFor returns the pool of base "normal" event sequences
// the injector perturbs. We hand-author a small, deterministic set of
// 4 templates per domain (8 total) so the unit tests can pin down the
// exact injected bytes without depending on external sample files.
//
// The templates are *normal* (no injected violations). The injector
// perturbs them at run time using one of the three strategies.
//
// For the transfusion domain the canonical FSM rule (rules/transfusion
// .default.json) is `idle → precheck_done → crossmatch_done →
// blood_issued → transfusion_start → double_sign_done →
// transfusion_end`. Every template below walks that chain in order so
// the perturbation has a known starting state.
//
// All identifiers are placeholders — `<P-EX-XXX>` patients,
// `<OP-XXX>` operators, `<DEV-XXX>` devices, `<EXAMPLE_LOT-XXX>`
// lots. There is no real PHI; the templates are safe to commit.
func defaultTemplatesFor(domain string) [][]ingest.Event {
	switch domain {
	case ingest.DomainICU:
		return defaultICUTemplates()
	default:
		return defaultTransfusionTemplates()
	}
}

// defaultTransfusionTemplates returns 4 complete transfusion event
// sequences. Each sequence is a single patient's full path from
// precheck through transfusion_end. They vary in operator and lot
// placeholders so the perturbed samples are not byte-identical.
func defaultTransfusionTemplates() [][]ingest.Event {
	t0, _ := time.Parse(time.RFC3339, "2026-07-01T08:00:00+08:00")

	ab := &ingest.TransfusionPayload{ABO: "A", RH: "+", LotID: "<EXAMPLE_LOT-A1>"}
	o := &ingest.TransfusionPayload{ABO: "O", RH: "-", LotID: "<EXAMPLE_LOT-O2>"}
	abPlus := &ingest.TransfusionPayload{ABO: "AB", RH: "+", LotID: "<EXAMPLE_LOT-AB1>"}
	bneg := &ingest.TransfusionPayload{ABO: "B", RH: "-", LotID: "<EXAMPLE_LOT-B1>"}

	return [][]ingest.Event{
		// Template 1: 6-event canonical path, A+ lot, single operator arc.
		mkTransfusion("P-EX-TPL-001", "OP-TPL-1", "DEV-TPL-1", ab, t0, 6),
		// Template 2: 6-event canonical path, O- lot, two-operator arc.
		mkTransfusion("P-EX-TPL-002", "OP-TPL-2", "DEV-TPL-2", o, t0.Add(1*time.Hour), 6),
		// Template 3: 6-event canonical path, AB+ lot, three-operator arc.
		mkTransfusion("P-EX-TPL-003", "OP-TPL-3", "DEV-TPL-3", abPlus, t0.Add(2*time.Hour), 6),
		// Template 4: 6-event canonical path, B- lot, two-operator arc.
		mkTransfusion("P-EX-TPL-004", "OP-TPL-4", "DEV-TPL-4", bneg, t0.Add(3*time.Hour), 6),
	}
}

// mkTransfusion synthesises a single patient's transfusion stream of
// length n (clamped to [6, 8] to keep the FSM chain meaningful). The
// same lot/operator/device is used across the whole stream for audit
// readability; timestamps are spaced 10 minutes apart.
func mkTransfusion(patient, op, dev string, lot *ingest.TransfusionPayload, t0 time.Time, n int) []ingest.Event {
	if n < 6 {
		n = 6
	}
	if n > 8 {
		n = 8
	}
	// The 6-stage chain in default rule. We add 0..2 self-loop events
	// at the blood_issued / transfusion_start stages (which are legal
	// self-loops in the rule) to make the sequence length variable.
	chain := []string{
		"precheck",
		"crossmatch_done",
		"blood_issued",
		"transfusion_start",
		"double_sign_done",
		"transfusion_end",
	}
	ev := make([]ingest.Event, 0, n)
	for i, et := range chain {
		ev = append(ev, ingest.Event{
			Domain:        ingest.DomainTransfusion,
			PatientPH:     "<" + patient + ">",
			EventType:     et,
			Timestamp:     t0.Add(time.Duration(i*10) * time.Minute),
			OperatorPH:    "<" + op + ">",
			DevicePH:      "<" + dev + ">",
			EncounterID:   "ENCD-EX-TPL-" + patient,
			Transfusion:   lot,
		})
	}
	// Optional self-loops: add up to (n-6) extra blood_issued /
	// transfusion_start events right after their first occurrence.
	extras := n - 6
	for j := 0; j < extras; j++ {
		// alternate the two self-loop stages for variety
		et := "transfusion_start"
		if j%2 == 0 {
			et = "blood_issued"
		}
		ev = append(ev, ingest.Event{
			Domain:        ingest.DomainTransfusion,
			PatientPH:     "<" + patient + ">",
			EventType:     et,
			Timestamp:     t0.Add(time.Duration((6+j)*10) * time.Minute),
			OperatorPH:    "<" + op + ">",
			DevicePH:      "<" + dev + ">",
			EncounterID:   "ENCD-EX-TPL-" + patient,
			Transfusion:   lot,
		})
	}
	return ev
}

// defaultICUTemplates returns 4 ICU event sequences. The canonical
// default-rule chain is `admit → baseline_set → monitoring_loop →
// sample_collected → alert_evaluated → discharge`. ICU events are
// more "loopy" than transfusion so we include 8-9 events per
// template to give the perturbation strategies enough material.
func defaultICUTemplates() [][]ingest.Event {
	t0, _ := time.Parse(time.RFC3339, "2026-07-01T08:00:00+08:00")
	return [][]ingest.Event{
		mkICU("P-EX-ICU-TPL-001", "DEV-ICU-TPL-1", t0, 8),
		mkICU("P-EX-ICU-TPL-002", "DEV-ICU-TPL-2", t0.Add(1*time.Hour), 9),
		mkICU("P-EX-ICU-TPL-003", "DEV-ICU-TPL-3", t0.Add(2*time.Hour), 8),
		mkICU("P-EX-ICU-TPL-004", "DEV-ICU-TPL-4", t0.Add(3*time.Hour), 9),
	}
}

// mkICU synthesises a single patient's ICU event stream. The chain
// visits every state at least once and adds monitoring_loop /
// sample_collected / alert_evaluated self-loops to reach the
// requested length.
func mkICU(patient, dev string, t0 time.Time, n int) []ingest.Event {
	if n < 6 {
		n = 6
	}
	// The 6-stage chain. We pad with self-loops on monitoring_loop /
	// sample_collected / alert_evaluated.
	chain := []ingest.Event{
		mkICUEvent(patient, dev, "admit", t0, nil),
		mkICUEvent(patient, dev, "baseline_set", t0.Add(1*time.Minute), nil),
	}
	// Pad to n: alternate between sample_collected and monitoring_loop
	// before the final sample_collected → alert_evaluated → discharge.
	for i := 2; i < n-3; i++ {
		var et string
		switch (i - 2) % 3 {
		case 0:
			et = "monitoring_loop"
		case 1:
			et = "sample_collected"
		default:
			et = "monitoring_loop"
		}
		chain = append(chain, mkICUEvent(patient, dev, et, t0.Add(time.Duration(i)*time.Minute), nil))
	}
	chain = append(chain,
		mkICUEvent(patient, dev, "alert_evaluated", t0.Add(time.Duration(n-2)*time.Minute), nil),
		mkICUEvent(patient, dev, "discharge", t0.Add(time.Duration(n-1)*time.Minute), nil),
	)
	return chain
}

// mkICUEvent is a small constructor that fills the shared spine and
// (optionally) a sample payload.
func mkICUEvent(patient, dev, et string, t time.Time, payload *ingest.ICUPayload) ingest.Event {
	ev := ingest.Event{
		Domain:      ingest.DomainICU,
		PatientPH:   "<" + patient + ">",
		EventType:   et,
		Timestamp:   t,
		DevicePH:    "<" + dev + ">",
		EncounterID: "ENCD-EX-ICU-TPL-" + patient,
	}
	if payload != nil {
		ev.ICU = payload
	} else if et == "sample_collected" {
		ev.ICU = &ingest.ICUPayload{
			SampleType: "lab_sample",
			Value:      98.6,
			Unit:       "F",
		}
	}
	return ev
}
