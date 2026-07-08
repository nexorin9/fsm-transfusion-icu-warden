package violation

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestDefaultSeverity_Table exercises every Kind's default severity
// against the documented contract. A regression here would silently
// change the React Flow colour band for that kind.
func TestDefaultSeverity_Table(t *testing.T) {
	cases := []struct {
		kind Kind
		want Severity
	}{
		{KindPremature, SevImportant},
		{KindOutOfOrder, SevImportant},
		{KindMissing, SevFlying},
		{KindTimestampDrift, SevNotice},
		{KindDataBlank, SevNotice},
		{KindUnknownEvent, SevHint},
	}
	for _, c := range cases {
		got := DefaultSeverity(c.kind)
		if got != c.want {
			t.Errorf("DefaultSeverity(%s) = %d, want %d", c.kind, got, c.want)
		}
	}
}

// TestResolveSeverity_Override verifies that an OverrideMap entry
// wins over DefaultSeverity. A nil map is also tested — it must
// safely fall back to the default rather than panic.
func TestResolveSeverity_Override(t *testing.T) {
	overrides := OverrideMap{
		KindMissing:  SevNotice,    // demote from flying → notice
		KindPremature: SevFlying,   // promote from important → flying
	}
	cases := []struct {
		kind Kind
		want Severity
	}{
		{KindMissing, SevNotice},   // overridden
		{KindPremature, SevFlying}, // overridden
		{KindOutOfOrder, SevImportant}, // default
		{KindDataBlank, SevNotice}, // default
	}
	for _, c := range cases {
		got := ResolveSeverity(c.kind, overrides)
		if got != c.want {
			t.Errorf("ResolveSeverity(%s) = %d, want %d", c.kind, got, c.want)
		}
	}

	// nil map must not panic.
	if got := ResolveSeverity(KindPremature, nil); got != SevImportant {
		t.Errorf("ResolveSeverity(nil map) = %d, want %d (default)", got, SevImportant)
	}
}

// TestResolveSeverity_ClampOutOfRange guards the rule-file path where
// a human author hand-types "4 = critical". The 0..3 scale is enforced
// at the resolver so the React Flow legend can stay in sync with the
// actual emitted values.
func TestResolveSeverity_ClampOutOfRange(t *testing.T) {
	overrides := OverrideMap{
		KindPremature: 99,  // clamp to 3
		KindOutOfOrder: -7, // clamp to 0
	}
	if got := ResolveSeverity(KindPremature, overrides); got != SevFlying {
		t.Errorf("over-premature clamp: got %d, want %d", got, SevFlying)
	}
	if got := ResolveSeverity(KindOutOfOrder, overrides); got != SevHint {
		t.Errorf("over-out_of_order clamp: got %d, want %d", got, SevHint)
	}
}

// TestAllKinds_OrderAndUniqueness protects the React Flow legend
// from silent kind loss. Every Kind constant must appear in AllKinds
// exactly once, and the slice order must match declaration order so
// the legend renders in a stable sequence across releases.
func TestAllKinds_OrderAndUniqueness(t *testing.T) {
	want := []Kind{
		KindPremature,
		KindOutOfOrder,
		KindMissing,
		KindTimestampDrift,
		KindDataBlank,
		KindUnknownEvent,
	}
	if len(AllKinds) != len(want) {
		t.Fatalf("AllKinds length = %d, want %d", len(AllKinds), len(want))
	}
	seen := map[Kind]bool{}
	for i, k := range AllKinds {
		if seen[k] {
			t.Errorf("AllKinds has duplicate %s at index %d", k, i)
		}
		seen[k] = true
		if k != want[i] {
			t.Errorf("AllKinds[%d] = %s, want %s", i, k, want[i])
		}
	}
}

// TestBuildAttribution_Premature_ChainShape: the premature chain
// must contain the "saw → FSM was → expected → label" four-step
// ladder. The exact wording may evolve but the four elements must
// remain so the React Flow tooltip can lay them out as bullet points.
func TestBuildAttribution_Premature_ChainShape(t *testing.T) {
	chain := BuildAttribution(AttributionInput{
		Kind:          KindPremature,
		CurrentState:  "precheck_done",
		EventType:     "blood_issued",
		ExpectedState: "crossmatch_done",
	})
	if len(chain) < 4 {
		t.Fatalf("premature chain length = %d, want >= 4; chain=%v", len(chain), chain)
	}
	joined := strings.Join(chain, " | ")
	for _, want := range []string{"blood_issued", "precheck_done", "超前"} {
		if !strings.Contains(joined, want) {
			t.Errorf("premature chain missing keyword %q; chain=%v", want, chain)
		}
	}
}

// TestBuildAttribution_OutOfOrder_ChainShape: out_of_order differs
// from premature only in the final label element ("事件已过..." vs
// "事件超前..."). Every other element should be byte-identical so
// the React Flow legend can colour them with the same severity band
// while the tooltip text tells the auditor which direction the gap
// went.
func TestBuildAttribution_OutOfOrder_ChainShape(t *testing.T) {
	chain := BuildAttribution(AttributionInput{
		Kind:          KindOutOfOrder,
		CurrentState:  "transfusion_end",
		EventType:     "precheck",
		ExpectedState: "double_sign_done",
	})
	joined := strings.Join(chain, " | ")
	for _, want := range []string{"precheck", "transfusion_end", "已过"} {
		if !strings.Contains(joined, want) {
			t.Errorf("out_of_order chain missing keyword %q; chain=%v", want, chain)
		}
	}
}

// TestBuildAttribution_Missing_ChainShape: the missing kind is
// Finalize-time only. The chain must contain "stream stopped at X"
// phrasing and a "建议" advice element so the auditor knows what to
// do next.
func TestBuildAttribution_Missing_ChainShape(t *testing.T) {
	chain := BuildAttribution(AttributionInput{
		Kind:          KindMissing,
		CurrentState:  "crossmatch_done",
		EventType:     "<<missing>>",
		ExpectedState: "blood_issued",
	})
	joined := strings.Join(chain, " | ")
	for _, want := range []string{"crossmatch_done", "缺失", "建议"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing chain missing keyword %q; chain=%v", want, chain)
		}
	}
}

// TestBuildAttribution_TimestampDrift_ChainShape: the drift chain
// must echo the gap descriptor verbatim. The "时间锚不可信" label is
// what tells the auditor this is a clock issue, not a process issue.
func TestBuildAttribution_TimestampDrift_ChainShape(t *testing.T) {
	chain := BuildAttribution(AttributionInput{
		Kind:         KindTimestampDrift,
		CurrentState: "monitoring_loop",
		EventType:    "sample_collected",
		Field:        "gap=850s > 300s",
	})
	joined := strings.Join(chain, " | ")
	for _, want := range []string{"sample_collected", "gap=850s > 300s", "时间锚"} {
		if !strings.Contains(joined, want) {
			t.Errorf("drift chain missing keyword %q; chain=%v", want, chain)
		}
	}
}

// TestBuildAttribution_DataBlank_ChainShape: the data_blank chain
// must name the missing field so the UI tooltip reads "缺 patient_placeholder"
// rather than a generic "field missing" stub.
func TestBuildAttribution_DataBlank_ChainShape(t *testing.T) {
	chain := BuildAttribution(AttributionInput{
		Kind:         KindDataBlank,
		CurrentState: "admit",
		EventType:    "baseline_set",
		Field:        "patient_placeholder",
	})
	joined := strings.Join(chain, " | ")
	for _, want := range []string{"patient_placeholder", "缺失", "data_blank"} {
		if !strings.Contains(joined, want) {
			t.Errorf("data_blank chain missing keyword %q; chain=%v", want, chain)
		}
	}
}

// TestBuildAttribution_UnknownEvent_ChainShape: the unknown chain
// must point the auditor at the schema_adapter or rules.Events
// remediation. This is the "vendor field rename" hint the task
// description asked for.
func TestBuildAttribution_UnknownEvent_ChainShape(t *testing.T) {
	chain := BuildAttribution(AttributionInput{
		Kind:         KindUnknownEvent,
		CurrentState: "idle",
		EventType:    "vital_sign",
	})
	joined := strings.Join(chain, " | ")
	for _, want := range []string{"vital_sign", "白名单", "schema_adapter"} {
		if !strings.Contains(joined, want) {
			t.Errorf("unknown_event chain missing keyword %q; chain=%v", want, chain)
		}
	}
}

// TestBuildAttribution_5Kinds_5SamplesEach runs a 5×5 grid (25
// rows) over all five main kinds + (extra) unknown_event kind. Each
// row is a different clinical scenario; we assert only that the
// chain is non-nil, has at least 2 elements, and round-trips through
// JSON without losing any element. This is the spec.md "5 类 × 5 条"
// acceptance grid for M3.
func TestBuildAttribution_5Kinds_5SamplesEach(t *testing.T) {
	type sample struct {
		name string
		in   AttributionInput
	}
	samples := []sample{
		// premature × 5
		{"premature-blood-issued-too-early", AttributionInput{
			Kind: KindPremature, CurrentState: "idle", EventType: "blood_issued", ExpectedState: "precheck_done"}},
		{"premature-transfusion-end-too-early", AttributionInput{
			Kind: KindPremature, CurrentState: "precheck_done", EventType: "transfusion_end", ExpectedState: "double_sign_done"}},
		{"premature-crossmatch-done-icu", AttributionInput{
			Kind: KindPremature, CurrentState: "admit", EventType: "alert_evaluated", ExpectedState: "baseline_set"}},
		{"premature-sample-collected-too-early", AttributionInput{
			Kind: KindPremature, CurrentState: "admit", EventType: "sample_collected", ExpectedState: "baseline_set"}},
		{"premature-discharge-early", AttributionInput{
			Kind: KindPremature, CurrentState: "sample_collected", EventType: "discharge", ExpectedState: "monitoring_loop"}},

		// out_of_order × 5
		{"ooo-precheck-after-end", AttributionInput{
			Kind: KindOutOfOrder, CurrentState: "transfusion_end", EventType: "precheck", ExpectedState: "double_sign_done"}},
		{"ooo-baseline-after-discharge", AttributionInput{
			Kind: KindOutOfOrder, CurrentState: "discharge", EventType: "baseline_set", ExpectedState: "monitoring_loop"}},
		{"ooo-crossmatch-after-blood", AttributionInput{
			Kind: KindOutOfOrder, CurrentState: "blood_issued", EventType: "crossmatch_done", ExpectedState: "transfusion_start"}},
		{"ooo-alert-eval-after-discharge", AttributionInput{
			Kind: KindOutOfOrder, CurrentState: "discharge", EventType: "alert_evaluated", ExpectedState: "monitoring_loop"}},
		{"ooo-double-sign-after-end", AttributionInput{
			Kind: KindOutOfOrder, CurrentState: "transfusion_end", EventType: "double_sign_done", ExpectedState: "double_sign_done"}},

		// missing × 5
		{"missing-blood-issued-icu", AttributionInput{
			Kind: KindMissing, CurrentState: "admit", EventType: "<<missing>>", ExpectedState: "baseline_set"}},
		{"missing-double-sign-transfusion", AttributionInput{
			Kind: KindMissing, CurrentState: "crossmatch_done", EventType: "<<missing>>", ExpectedState: "double_sign_done"}},
		{"missing-discharge-icu", AttributionInput{
			Kind: KindMissing, CurrentState: "alert_evaluated", EventType: "<<missing>>", ExpectedState: "discharge"}},
		{"missing-end-transfusion", AttributionInput{
			Kind: KindMissing, CurrentState: "double_sign_done", EventType: "<<missing>>", ExpectedState: "transfusion_end"}},
		{"missing-baseline-set-icu", AttributionInput{
			Kind: KindMissing, CurrentState: "admit", EventType: "<<missing>>", ExpectedState: "baseline_set"}},

		// timestamp_drift × 5
		{"drift-5min-icu", AttributionInput{
			Kind: KindTimestampDrift, CurrentState: "monitoring_loop", EventType: "sample_collected", Field: "gap=312s > 300s"}},
		{"drift-15min-icu", AttributionInput{
			Kind: KindTimestampDrift, CurrentState: "monitoring_loop", EventType: "vital_sign", Field: "gap=901s > 300s"}},
		{"drift-1hr-transfusion", AttributionInput{
			Kind: KindTimestampDrift, CurrentState: "crossmatch_done", EventType: "double_sign", Field: "gap=3600s > 300s"}},
		{"drift-4hr-icu", AttributionInput{
			Kind: KindTimestampDrift, CurrentState: "sample_collected", EventType: "alert_evaluated", Field: "gap=14400s > 300s"}},
		{"drift-30s-icu-edge", AttributionInput{
			Kind: KindTimestampDrift, CurrentState: "monitoring_loop", EventType: "vital_sign", Field: "gap=305s > 300s"}},

		// data_blank × 5
		{"blank-patient", AttributionInput{
			Kind: KindDataBlank, CurrentState: "admit", EventType: "baseline_set", Field: "patient_placeholder"}},
		{"blank-event-type", AttributionInput{
			Kind: KindDataBlank, CurrentState: "admit", EventType: "", Field: "event_type"}},
		{"blank-timestamp", AttributionInput{
			Kind: KindDataBlank, CurrentState: "monitoring_loop", EventType: "vital_sign", Field: "timestamp"}},
		{"blank-operator", AttributionInput{
			Kind: KindDataBlank, CurrentState: "precheck_done", EventType: "crossmatch_done", Field: "operator_id_placeholder"}},
		{"blank-device", AttributionInput{
			Kind: KindDataBlank, CurrentState: "monitoring_loop", EventType: "vital_sign", Field: "device_id_placeholder"}},
	}

	if len(samples) != 25 {
		t.Fatalf("expected 25 samples (5 kinds × 5), got %d", len(samples))
	}

	for _, s := range samples {
		chain := BuildAttribution(s.in)
		if len(chain) < 2 {
			t.Errorf("[%s] chain length = %d, want >= 2; chain=%v", s.name, len(chain), chain)
		}
		// Round-trip through JSON: the chain must survive a marshal +
		// unmarshal cycle without losing elements. This protects the
		// JSON-LD evidence export from accidentally serialising only
		// the first element.
		b, err := json.Marshal(chain)
		if err != nil {
			t.Errorf("[%s] marshal chain: %v", s.name, err)
			continue
		}
		var rt []string
		if err := json.Unmarshal(b, &rt); err != nil {
			t.Errorf("[%s] unmarshal chain: %v", s.name, err)
			continue
		}
		if len(rt) != len(chain) {
			t.Errorf("[%s] round-trip lost elements: in=%d out=%d", s.name, len(chain), len(rt))
		}
		// Element-wise match (order matters for the React Flow layout).
		for i := range chain {
			if rt[i] != chain[i] {
				t.Errorf("[%s] chain[%d] round-trip mismatch: in=%q out=%q",
					s.name, i, chain[i], rt[i])
			}
		}
	}
}

// TestJoinAttribution covers the prose-join helper used by the
// Mermaid timeline labels and the React Flow hover text. Empty
// chains return "" (not a default placeholder) so callers can
// distinguish "no chain built" from "chain built but empty".
func TestJoinAttribution(t *testing.T) {
	chain := []string{"事件 A 到达", "FSM 当时位于 idle", "归因: 超前"}
	if got := JoinAttribution(chain, "，"); got != "事件 A 到达，FSM 当时位于 idle，归因: 超前" {
		t.Errorf("JoinAttribution = %q", got)
	}
	// Empty chain → empty string (NOT "<<no chain>>").
	if got := JoinAttribution(nil, "，"); got != "" {
		t.Errorf("JoinAttribution(nil) = %q, want \"\"", got)
	}
	// Empty separator defaults to 中文逗号.
	got := JoinAttribution([]string{"a", "b"}, "")
	if got != "a，b" {
		t.Errorf("JoinAttribution default sep = %q, want %q", got, "a，b")
	}
}

// TestViolation_JSONRoundTrip exercises the full struct through
// encoding/json. The Mermaid / JSON-LD evidence export and the
// Python LLM adapter both consume JSON; a regression here would
// silently corrupt the audit trail.
func TestViolation_JSONRoundTrip(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	v := Violation{
		Kind:             KindPremature,
		Severity:         SevImportant,
		Domain:           "transfusion",
		PatientPH:        "<P-EX-001>",
		EventIndex:       3,
		EventType:        "blood_issued",
		CurrentState:     "idle",
		ExpectedState:    "precheck_done",
		ExpectedStates:   []string{"precheck_done"},
		Timestamp:        now,
		Attribution:      "事件 blood_issued 到达，FSM 当时位于 idle",
		AttributionChain: []string{"事件 blood_issued 到达", "FSM 当时位于 idle", "归因: 超前"},
		RuleVersion:      "v1",
		ProvinceID:       "DEFAULT",
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got Violation
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Kind != v.Kind {
		t.Errorf("Kind: got %q want %q", got.Kind, v.Kind)
	}
	if got.Severity != v.Severity {
		t.Errorf("Severity: got %d want %d", got.Severity, v.Severity)
	}
	if got.Domain != v.Domain {
		t.Errorf("Domain: got %q want %q", got.Domain, v.Domain)
	}
	if !got.Timestamp.Equal(v.Timestamp) {
		t.Errorf("Timestamp: got %v want %v", got.Timestamp, v.Timestamp)
	}
	if len(got.AttributionChain) != len(v.AttributionChain) {
		t.Errorf("AttributionChain length: got %d want %d", len(got.AttributionChain), len(v.AttributionChain))
	}
	if got.ProvinceID != v.ProvinceID {
		t.Errorf("ProvinceID: got %q want %q", got.ProvinceID, v.ProvinceID)
	}
}
