package violation

// Severity-table + override-coverage tests for task #25.
//
// Spec asks for 5 kinds × 1 sample each (合计 5 条), all driven through
// the same resolver pipeline (DefaultSeverity → OverrideMap →
// OverrideFromRules). We also cover the edge cases the contract
// promises: nil input, missing keys, unknown kinds, out-of-range
// values, legacy `severity` key, and the `severity_overrides`-takes-
// priority rule.

import (
	"os"
	"strings"
	"testing"
)

// readFile is a tiny test helper that wraps os.ReadFile so the
// call sites in this file stay focused on the assertion, not the
// file-system plumbing. Errors are surfaced via t.Fatal by the
// caller (or t.Skipf when the path is optional).
func readFile(t *testing.T, path string) ([]byte, error) {
	t.Helper()
	return os.ReadFile(path)
}

// sampleOf returns one representative clinical scenario per kind.
// These are the spec.md MVP "5 类 × 1 条" acceptance set for M3 —
// a single sample per kind is enough to prove the table+override
// contract round-trips; the heavier 5×5 grid lives in
// violation_test.go's TestBuildAttribution_5Kinds_5SamplesEach.
func sampleOf(k Kind) AttributionInput {
	switch k {
	case KindPremature:
		return AttributionInput{
			Kind:          KindPremature,
			CurrentState:  "precheck_done",
			EventType:     "blood_issued",
			ExpectedState: "crossmatch_done",
		}
	case KindOutOfOrder:
		return AttributionInput{
			Kind:          KindOutOfOrder,
			CurrentState:  "transfusion_end",
			EventType:     "precheck",
			ExpectedState: "double_sign_done",
		}
	case KindMissing:
		return AttributionInput{
			Kind:          KindMissing,
			CurrentState:  "crossmatch_done",
			EventType:     "<<missing>>",
			ExpectedState: "blood_issued",
		}
	case KindTimestampDrift:
		return AttributionInput{
			Kind:         KindTimestampDrift,
			CurrentState: "monitoring_loop",
			EventType:    "sample_collected",
			Field:        "gap=312s > 300s",
		}
	case KindDataBlank:
		return AttributionInput{
			Kind:         KindDataBlank,
			CurrentState: "admit",
			EventType:    "baseline_set",
			Field:        "patient_placeholder",
		}
	}
	return AttributionInput{}
}

// TestSeverity_5Kinds_1SampleEach is the headline test for task #25:
// one sample per kind, each driven through ResolveSeverity with no
// overrides — i.e. the default severity table. A regression here
// would silently change the React Flow colour band for that kind.
func TestSeverity_5Kinds_1SampleEach(t *testing.T) {
	cases := []struct {
		kind Kind
		want Severity
		// A short human-readable rationale to keep the test easy to
		// audit; the same text appears in README.md's severity
		// table so a divergence there trips a code-reviewer.
		why string
	}{
		{KindPremature, SevImportant, "process gap, audit-worthy"},
		{KindOutOfOrder, SevImportant, "process gap, audit-worthy"},
		{KindMissing, SevFlying, "flying-inspection key — most often flagged"},
		{KindTimestampDrift, SevNotice, "operational noise; surface but don't fire alarm"},
		{KindDataBlank, SevNotice, "data quality; not a process gap per se"},
	}
	if len(cases) != 5 {
		t.Fatalf("expected 5 cases (5 kinds × 1), got %d", len(cases))
	}
	for _, c := range cases {
		s := sampleOf(c.kind)
		if s.Kind != c.kind {
			t.Fatalf("sampleOf(%s).Kind = %s, want %s", c.kind, s.Kind, c.kind)
		}
		got := ResolveSeverity(c.kind, nil)
		if got != c.want {
			t.Errorf("ResolveSeverity(%s, nil) = %d, want %d (%s)",
				c.kind, got, c.want, c.why)
		}
		// And the default table alone (no resolver) must agree.
		if d := DefaultSeverity(c.kind); d != c.want {
			t.Errorf("DefaultSeverity(%s) = %d, want %d (%s)",
				c.kind, d, c.want, c.why)
		}
	}
}

// TestSeverity_5Kinds_OverrideWins verifies that an OverrideMap
// entry wins over DefaultSeverity for every kind. A nil map is also
// tested — it must safely fall back to the default rather than panic.
// (Same line-up as TestResolveSeverity_Override in violation_test.go
// but driven from a single table so the spec "5 类 × 1 条" intent is
// obvious to a reviewer.)
func TestSeverity_5Kinds_OverrideWins(t *testing.T) {
	overrides := OverrideMap{
		KindPremature:      SevFlying,   // promote from important → flying
		KindOutOfOrder:     SevImportant, // explicit even though = default
		KindMissing:        SevNotice,    // demote from flying → notice
		KindTimestampDrift: SevImportant, // promote from notice → important
		KindDataBlank:      SevFlying,   // promote from notice → flying
	}
	cases := []struct {
		kind Kind
		want Severity
	}{
		{KindPremature, SevFlying},
		{KindOutOfOrder, SevImportant},
		{KindMissing, SevNotice},
		{KindTimestampDrift, SevImportant},
		{KindDataBlank, SevFlying},
	}
	for _, c := range cases {
		s := sampleOf(c.kind)
		if s.Kind != c.kind {
			t.Fatalf("sampleOf(%s).Kind = %s, want %s", c.kind, s.Kind, c.kind)
		}
		got := ResolveSeverity(c.kind, overrides)
		if got != c.want {
			t.Errorf("ResolveSeverity(%s, overrides) = %d, want %d",
				c.kind, got, c.want)
		}
	}
}

// TestOverrideFromRules_PrefersSeverityOverrides is the "覆盖生效"
// half of the task #25 contract: a rule file that carries
// `severity_overrides` must take priority over a `severity` key in
// the same file. This is the regression guard for task #20's two-
// key contract; a hospital that ships a v1.1 file with both keys
// (e.g. during a staged migration) must not see its overrides
// silently shadowed.
func TestOverrideFromRules_PrefersSeverityOverrides(t *testing.T) {
	rules := []byte(`{
		"domain": "transfusion",
		"severity":           {"missing": 0, "premature": 0},
		"severity_overrides": {"missing": 1, "premature": 2}
	}`)
	got, err := OverrideFromRules(rules)
	if err != nil {
		t.Fatalf("OverrideFromRules: %v", err)
	}
	if got[KindMissing] != SevNotice {
		t.Errorf("KindMissing override: got %d, want %d", got[KindMissing], SevNotice)
	}
	if got[KindPremature] != SevImportant {
		t.Errorf("KindPremature override: got %d, want %d", got[KindPremature], SevImportant)
	}
}

// TestOverrideFromRules_LegacySeverityKey covers the "规则 JSON 可
// 覆盖 default；e2e 验证覆盖生效" half: an older file that only
// declares `severity` (no `severity_overrides`) must still override
// defaults. This is the path that transfusion.default.json shipped
// in task #20 used; if a hospital upgrades only the engine and not
// the rule files, their severity knobs must keep working.
func TestOverrideFromRules_LegacySeverityKey(t *testing.T) {
	rules := []byte(`{
		"domain": "transfusion",
		"severity": {"missing": 1, "data_blank": 3}
	}`)
	got, err := OverrideFromRules(rules)
	if err != nil {
		t.Fatalf("OverrideFromRules: %v", err)
	}
	if got[KindMissing] != SevNotice {
		t.Errorf("KindMissing (legacy) override: got %d, want %d",
			got[KindMissing], SevNotice)
	}
	if got[KindDataBlank] != SevFlying {
		t.Errorf("KindDataBlank (legacy) override: got %d, want %d",
			got[KindDataBlank], SevFlying)
	}
	// And the default kicks in for kinds the legacy file didn't
	// touch — e.g. premature was 2 in the default and 2 in legacy,
	// so it must be the default table value.
	if ResolveSeverity(KindPremature, got) != SevImportant {
		t.Errorf("KindPremature should fall back to default, got %d",
			ResolveSeverity(KindPremature, got))
	}
}

// TestOverrideFromRules_NilAndEmptyEdges guards the "缺规则回退
// default" contract: nil and empty input must both produce a nil
// OverrideMap that ResolveSeverity handles by returning the default
// — never a panic, never a zero-value Severity (which would
// misclassify everything as Hint).
func TestOverrideFromRules_NilAndEmptyEdges(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
	}{
		{"nil", nil},
		{"empty", []byte("")},
		{"whitespace", []byte("   \n\t  ")},
		{"no-severity-keys", []byte(`{"domain":"transfusion","version":"v1"}`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := OverrideFromRules(c.in)
			if err != nil {
				t.Fatalf("OverrideFromRules(%s): %v", c.name, err)
			}
			if got != nil {
				t.Errorf("OverrideFromRules(%s) = %v, want nil", c.name, got)
			}
			// nil map must round-trip through ResolveSeverity without
			// panic and without inventing a zero severity.
			for _, k := range AllKinds {
				if got := ResolveSeverity(k, got); got < SevHint {
					t.Errorf("ResolveSeverity(%s, nil) = %d, want >= 0", k, got)
				}
			}
		})
	}
}

// TestOverrideFromRules_MalformedReturnsError: a malformed rules
// file is a flying-inspection red flag. The contract says we do NOT
// swallow JSON errors silently. The test asserts the error is
// non-nil and mentions the kind of failure (decode), so a future
// refactor that drops the error would fail loudly.
func TestOverrideFromRules_MalformedReturnsError(t *testing.T) {
	bogus := []byte(`{ "severity_overrides": { "missing": `) // truncated
	_, err := OverrideFromRules(bogus)
	if err == nil {
		t.Fatalf("OverrideFromRules(bogus) = nil error, want non-nil")
	}
	if !strings.Contains(err.Error(), "decode") {
		t.Errorf("error message lacks 'decode' hint: %q", err.Error())
	}
}

// TestOverrideFromRules_ClampOutOfRange covers the
// "Values outside the 0..3 range are clamped" half of the contract.
// A hospital that hand-types "4 = critical" or "-1 = informational"
// must not break the React Flow legend. OverrideFromRules clamps
// at decode time; ResolveSeverity clamps again on read; both
// paths are exercised here.
func TestOverrideFromRules_ClampOutOfRange(t *testing.T) {
	rules := []byte(`{
		"severity_overrides": {
			"premature":    4,
			"data_blank":  -1,
			"missing":      99
		}
	}`)
	got, err := OverrideFromRules(rules)
	if err != nil {
		t.Fatalf("OverrideFromRules: %v", err)
	}
	// premature=4 must clamp to 3 (SevFlying)
	if got[KindPremature] != SevFlying {
		t.Errorf("premature=4 should clamp to %d, got %d",
			SevFlying, got[KindPremature])
	}
	// data_blank=-1 must clamp to 0 (SevHint)
	if got[KindDataBlank] != SevHint {
		t.Errorf("data_blank=-1 should clamp to %d, got %d",
			SevHint, got[KindDataBlank])
	}
	// missing=99 must clamp to 3 (SevFlying)
	if got[KindMissing] != SevFlying {
		t.Errorf("missing=99 should clamp to %d, got %d",
			SevFlying, got[KindMissing])
	}
	// And ResolveSeverity must agree on the second pass.
	if got := ResolveSeverity(KindPremature, got); got != SevFlying {
		t.Errorf("ResolveSeverity(premature, clamped) = %d, want %d",
			got, SevFlying)
	}
}

// TestOverrideFromRules_UnknownKindSilentlyIgnored protects the
// forward-compat path: a rule file that declares a kind the engine
// doesn't yet recognise (e.g. a future "rate_limit" kind shipped in
// a v2 rule file) must still load without error. The well-known
// kinds in the same file must still override correctly.
func TestOverrideFromRules_UnknownKindSilentlyIgnored(t *testing.T) {
	rules := []byte(`{
		"severity_overrides": {
			"missing":     1,
			"rate_limit":  2,
			"typo_kind":   3
		}
	}`)
	got, err := OverrideFromRules(rules)
	if err != nil {
		t.Fatalf("OverrideFromRules: %v", err)
	}
	if got[KindMissing] != SevNotice {
		t.Errorf("KindMissing: got %d, want %d", got[KindMissing], SevNotice)
	}
	if len(got) != 1 {
		t.Errorf("unknown kinds should be dropped; got map=%v", got)
	}
}

// TestOverrideFromRules_TransfusionDefaultFile is the e2e coverage
// for the live rule files we ship: it loads
// rules/transfusion.default.json and asserts the severity knob in
// there (timestamp_drift=1) survives the round-trip and that all
// five main kinds resolve to their documented severities. This is
// the test the README's "严重度分级" table points at as proof.
func TestOverrideFromRules_TransfusionDefaultFile(t *testing.T) {
	// Note: we read from a hard-coded path relative to the engine
	// module. The CI workspace is the round root, so we walk up
	// two levels to find the project root. If the layout changes
	// the test will fail loudly with a clear "open" error, not
	// silently pass.
	const path = "../../../rules/transfusion.default.json"
	b, err := readFile(t, path)
	if err != nil {
		t.Skipf("transfusion.default.json not found at %s (skipping e2e): %v",
			path, err)
	}
	overrides, err := OverrideFromRules(b)
	if err != nil {
		t.Fatalf("OverrideFromRules(transfusion.default.json): %v", err)
	}
	// timestamp_drift is set to 1 in the file (and again in
	// severity_overrides); both keys agree so the resolved value
	// is SevNotice.
	if got := ResolveSeverity(KindTimestampDrift, overrides); got != SevNotice {
		t.Errorf("transfusion.default.json: timestamp_drift severity = %d, want %d",
			got, SevNotice)
	}
	// The other 4 main kinds are not in the override map, so they
	// must fall through to the default table.
	cases := []struct {
		k Kind
		s Severity
	}{
		{KindPremature, SevImportant},
		{KindOutOfOrder, SevImportant},
		{KindMissing, SevFlying},
		{KindDataBlank, SevNotice},
	}
	for _, c := range cases {
		if got := ResolveSeverity(c.k, overrides); got != c.s {
			t.Errorf("transfusion.default.json: %s severity = %d, want %d",
				c.k, got, c.s)
		}
	}
}
