// e2e/fixture_violation_test.go — smoke test that the task #7
// fixture.violation.jsonl (25 hand-crafted scenarios spanning the 5
// violation kinds) actually flows through the engine + new
// violation package without error.
//
// The fixture is organised as scenarios: each row carries a
// `_scenario` field (e.g. "ooo-1") and a `_phase` field ("setup" or
// "trigger"). The test groups rows by `_scenario` and feeds the
// whole sequence (setup + trigger) through a single FSM. The
// expected kind comes from the `_expected` field. This lets us
// assert the exact kind per scenario even when the trigger event
// only makes sense in a non-initial FSM state (out_of_order and
// timestamp_drift both need warm-up events).
//
// What this test asserts:
//
//  1. The fixture file is well-formed JSONL with exactly 25 distinct
//     scenarios (5 kinds × 5 each).
//  2. Each scenario produces *at least one* violation record of the
//     expected kind when fed through the engine. A scenario that
//     fails this assertion means the fixture is mis-tagged.
//  3. The cumulative *kind* set across all 25 scenarios covers the
//     five main kinds (premature / out_of_order / missing /
//     timestamp_drift / data_blank).
//  4. Every produced violation has a non-empty AttributionChain
//     (length >= 2). This is the engineering proof that the new
//     violation package's BuildAttribution is wired into the FSM
//     build paths.
package e2e

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/fsm-warden/engine/internal/fsm"
	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// scenarioRow is one parsed row from the fixture, with the routing
// metadata fields the test cares about.
type scenarioRow struct {
	Event    ingest.Event
	Scenario string
	Phase    string
	Expected violation.Kind
}

func loadFixture(t *testing.T, path string) []scenarioRow {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var rows []scenarioRow
	rowIdx := 0
	for scanner.Scan() {
		rowIdx++
		line := scanner.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var ev ingest.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Errorf("row %d: unmarshal event: %v", rowIdx, err)
			continue
		}
		var raw map[string]interface{}
		_ = json.Unmarshal(line, &raw)
		scenario, _ := raw["_scenario"].(string)
		phase, _ := raw["_phase"].(string)
		expected, _ := raw["_expected"].(string)
		if scenario == "" {
			t.Errorf("row %d: missing _scenario", rowIdx)
			continue
		}
		rows = append(rows, scenarioRow{
			Event:    ev,
			Scenario: scenario,
			Phase:    phase,
			Expected: violation.Kind(expected),
		})
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan: %v", err)
	}
	return rows
}

// groupByScenario folds the flat row list into a per-scenario
// sequence, with the rows in their original order (which the fixture
// author chose so setup rows precede trigger rows).
func groupByScenario(rows []scenarioRow) map[string][]scenarioRow {
	out := map[string][]scenarioRow{}
	for _, r := range rows {
		out[r.Scenario] = append(out[r.Scenario], r)
	}
	return out
}

func TestE2E_FixtureViolation_5x5(t *testing.T) {
	_, thisFile, _, _ := runtime.Caller(0)
	projectRoot := filepath.Join(filepath.Dir(thisFile), "..", "..")
	fixturePath := filepath.Join(projectRoot, "e2e", "fixture.violation.jsonl")

	rows := loadFixture(t, fixturePath)
	groups := groupByScenario(rows)

	if len(groups) != 25 {
		t.Errorf("scenario count = %d, want 25 (5 kinds × 5)", len(groups))
	}

	tRules := fsm.MustLoadRules(filepath.Join(projectRoot, "rules", "transfusion.default.json"))
	iRules := fsm.MustLoadRules(filepath.Join(projectRoot, "rules", "icu.default.json"))

	tFSM := fsm.NewTransfusionFSM(tRules, "")
	iFSM := fsm.NewICUFSM(iRules, "")

	// Iterate scenarios in deterministic order so failure messages
	// are reproducible.
	scenarioNames := make([]string, 0, len(groups))
	for name := range groups {
		scenarioNames = append(scenarioNames, name)
	}
	sort.Strings(scenarioNames)

	kindCovered := map[violation.Kind]int{}
	scenariosWithExpectedHit := 0

	for _, name := range scenarioNames {
		seq := groups[name]
		if len(seq) == 0 {
			t.Errorf("scenario %s: empty sequence", name)
			continue
		}
		// Find the trigger row to learn the expected kind + driving
		// domain (transfusion or icu). All rows in a scenario share
		// domain by construction.
		var trigger *scenarioRow
		for i := range seq {
			if seq[i].Phase == "trigger" {
				trigger = &seq[i]
				break
			}
		}
		if trigger == nil {
			t.Errorf("scenario %s: no trigger row", name)
			continue
		}
		domain := trigger.Event.Domain
		expected := trigger.Expected

		// Reset the appropriate FSM for this scenario and feed
		// every row in order.
		var produced []fsm.Violation
		switch domain {
		case ingest.DomainTransfusion:
			tFSM.Reset(trigger.Event.PatientPH)
			for i, r := range seq {
				allowed, v := tFSM.Accept(r.Event)
				_ = allowed
				_ = i
				if v != nil {
					produced = append(produced, *v)
				}
			}
			// Drain the FSM's accumulated violation slice too: drift
			// is a side-channel check that does NOT cause Accept to
			// return a non-nil violation. Without this drain the test
			// would miss timestamp_drift entirely.
			produced = append(produced, tFSM.Violations()...)
			produced = append(produced, tFSM.Finalize()...)
		case ingest.DomainICU:
			iFSM.Reset(trigger.Event.PatientPH)
			for _, r := range seq {
				allowed, v := iFSM.Accept(r.Event)
				_ = allowed
				if v != nil {
					produced = append(produced, *v)
				}
			}
			// Side-channel drain (see transfusion branch above).
			produced = append(produced, iFSM.Violations()...)
			produced = append(produced, iFSM.Finalize()...)
		default:
			t.Errorf("scenario %s: unknown domain %q", name, domain)
			continue
		}

		// At least one produced violation must match the expected
		// kind. A scenario with no matching violation is a
		// mis-tagged fixture row and must fail loudly.
		found := false
		for _, v := range produced {
			if v.Kind == expected {
				found = true
				break
			}
		}
		if !found {
			kinds := []string{}
			for _, v := range produced {
				kinds = append(kinds, string(v.Kind))
			}
			t.Errorf("scenario %s: expected kind %s, got %v (produced %d violations)",
				name, expected, kinds, len(produced))
			// Print event_type sequence + per-violation details for debugging.
			evTypes := []string{}
			for _, r := range seq {
				evTypes = append(evTypes, r.Event.EventType)
			}
			t.Logf("  scenario %s events: %v", name, evTypes)
			for j, v := range produced {
				t.Logf("    viol[%d]: kind=%s current=%s event_type=%s attr=%q",
					j, v.Kind, v.CurrentState, v.EventType, v.Attribution)
			}
		} else {
			scenariosWithExpectedHit++
		}

		// Tally the cumulative kind coverage and assert every
		// produced violation has a populated AttributionChain.
		for _, v := range produced {
			kindCovered[v.Kind]++
			if len(v.AttributionChain) < 2 {
				t.Errorf("scenario %s: kind %s has chain length %d, want >= 2",
					name, v.Kind, len(v.AttributionChain))
			}
		}
	}

	if scenariosWithExpectedHit != 25 {
		t.Errorf("scenarios with at least one matching expected kind = %d, want 25",
			scenariosWithExpectedHit)
	}

	// The five main kinds must all be represented in the cumulative
	// kind set across the 25 scenarios.
	mainKinds := []violation.Kind{
		violation.KindPremature,
		violation.KindOutOfOrder,
		violation.KindMissing,
		violation.KindTimestampDrift,
		violation.KindDataBlank,
	}
	for _, k := range mainKinds {
		if kindCovered[k] == 0 {
			t.Errorf("cumulative kind coverage missing %s (none of the 25 scenarios produced it)", k)
		}
	}
	t.Logf("fixture coverage: premature=%d out_of_order=%d missing=%d timestamp_drift=%d data_blank=%d unknown_event=%d (scenarios with expected hit: %d/25)",
		kindCovered[violation.KindPremature],
		kindCovered[violation.KindOutOfOrder],
		kindCovered[violation.KindMissing],
		kindCovered[violation.KindTimestampDrift],
		kindCovered[violation.KindDataBlank],
		kindCovered[violation.KindUnknownEvent],
		scenariosWithExpectedHit,
	)
}
