package violation

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// mkViolation is a tiny constructor so the 5×5 test grid below
// stays readable. Each call sets Domain to "transfusion" by default;
// tests that exercise the icu domain override the field.
func mkViolation(k Kind, sev Severity, patient string, evIndex int, evType string) Violation {
	return Violation{
		Kind:        k,
		Severity:    sev,
		Domain:      "transfusion",
		PatientPH:   patient,
		EventIndex:  evIndex,
		EventType:   evType,
		CurrentState: "precheck_done",
		Timestamp:   time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC),
	}
}

// TestSummarize_EmptyInput verifies the empty-state summary. The
// headline must read "无漏洞，事件流全部合法" so the React Flow
// header doesn't have to special-case zero violations. All Kind
// keys must be zero-filled (legend stability).
func TestSummarize_EmptyInput(t *testing.T) {
	s := Summarize(nil)
	if s.TotalViolations != 0 {
		t.Errorf("TotalViolations = %d, want 0", s.TotalViolations)
	}
	if len(s.KindCounts) != len(AllKinds) {
		t.Errorf("KindCounts has %d entries, want %d (every AllKinds)",
			len(s.KindCounts), len(AllKinds))
	}
	for _, k := range AllKinds {
		if s.KindCounts[k] != 0 {
			t.Errorf("KindCounts[%s] = %d, want 0", k, s.KindCounts[k])
		}
	}
	if len(s.SeverityCounts) != 4 {
		t.Errorf("SeverityCounts has %d entries, want 4 (severity 0..3)",
			len(s.SeverityCounts))
	}
	for s, c := range s.SeverityCounts {
		if c != 0 {
			t.Errorf("SeverityCounts[%d] = %d, want 0", s, c)
		}
	}
	if s.Headline != "无漏洞，事件流全部合法" {
		t.Errorf("Headline = %q, want empty-state headline", s.Headline)
	}
	if s.TopKind != "" || s.TopKindCount != 0 {
		t.Errorf("TopKind = (%q,%d), want (\"\",0)", s.TopKind, s.TopKindCount)
	}
}

// TestSummarize_5Kinds_5SamplesEach is the spec.md "5 类 × 5 条"
// acceptance grid (task #24): build 25 violations (5 per Kind, one
// per severity preset), summarise, and assert each count matches the
// grid; then assert the totals reconcile (sum(KindCounts) ==
// TotalViolations == sum(SeverityCounts)).
func TestSummarize_5Kinds_5SamplesEach(t *testing.T) {
	// We use the five main kinds (excluding unknown_event which is a
	// hint-class that lives separately). For each kind we emit 5
	// violations with severity distribution that should produce a
	// known SeverityCounts vector.
	//
	// Severity distribution per kind (5 samples each):
	//   premature        → 1×s0, 1×s1, 2×s2, 1×s3  → {0:1,1:1,2:2,3:1}
	//   out_of_order     → 0×s0, 2×s1, 3×s2, 0×s3  → {0:0,1:2,2:3,3:0}
	//   missing          → 0×s0, 1×s1, 1×s2, 3×s3  → {0:0,1:1,2:1,3:3}
	//   timestamp_drift  → 0×s0, 5×s1, 0×s2, 0×s3  → {0:0,1:5,2:0,3:0}
	//   data_blank       → 0×s0, 4×s1, 1×s2, 0×s3  → {0:0,1:4,2:1,3:0}
	//
	// Combined SeverityCounts: {0:1, 1:13, 2:7, 3:4}  → 25 total
	wantSev := map[int]int{0: 1, 1: 13, 2: 7, 3: 4}
	wantKind := map[Kind]int{
		KindPremature:      5,
		KindOutOfOrder:     5,
		KindMissing:        5,
		KindTimestampDrift: 5,
		KindDataBlank:      5,
		KindUnknownEvent:   0, // not exercised in this grid
	}

	vs := []Violation{
		// premature × 5
		mkViolation(KindPremature, 0, "<P-EX-001>", 1, "blood_issued"),
		mkViolation(KindPremature, 1, "<P-EX-001>", 2, "blood_issued"),
		mkViolation(KindPremature, 2, "<P-EX-002>", 3, "blood_issued"),
		mkViolation(KindPremature, 2, "<P-EX-002>", 4, "blood_issued"),
		mkViolation(KindPremature, 3, "<P-EX-003>", 5, "blood_issued"),
		// out_of_order × 5
		mkViolation(KindOutOfOrder, 1, "<P-EX-001>", 1, "precheck"),
		mkViolation(KindOutOfOrder, 1, "<P-EX-002>", 2, "precheck"),
		mkViolation(KindOutOfOrder, 2, "<P-EX-001>", 3, "precheck"),
		mkViolation(KindOutOfOrder, 2, "<P-EX-002>", 4, "precheck"),
		mkViolation(KindOutOfOrder, 2, "<P-EX-003>", 5, "precheck"),
		// missing × 5
		mkViolation(KindMissing, 1, "<P-EX-001>", 1, "<<missing>>"),
		mkViolation(KindMissing, 2, "<P-EX-002>", 2, "<<missing>>"),
		mkViolation(KindMissing, 3, "<P-EX-003>", 3, "<<missing>>"),
		mkViolation(KindMissing, 3, "<P-EX-004>", 4, "<<missing>>"),
		mkViolation(KindMissing, 3, "<P-EX-005>", 5, "<<missing>>"),
		// timestamp_drift × 5
		mkViolation(KindTimestampDrift, 1, "<P-EX-001>", 1, "sample_collected"),
		mkViolation(KindTimestampDrift, 1, "<P-EX-002>", 2, "vital_sign"),
		mkViolation(KindTimestampDrift, 1, "<P-EX-003>", 3, "sample_collected"),
		mkViolation(KindTimestampDrift, 1, "<P-EX-004>", 4, "vital_sign"),
		mkViolation(KindTimestampDrift, 1, "<P-EX-005>", 5, "vital_sign"),
		// data_blank × 5
		mkViolation(KindDataBlank, 1, "<P-EX-001>", 1, "baseline_set"),
		mkViolation(KindDataBlank, 1, "<P-EX-002>", 2, "vital_sign"),
		mkViolation(KindDataBlank, 1, "<P-EX-003>", 3, "baseline_set"),
		mkViolation(KindDataBlank, 1, "<P-EX-004>", 4, "vital_sign"),
		mkViolation(KindDataBlank, 2, "<P-EX-005>", 5, "baseline_set"),
	}

	if len(vs) != 25 {
		t.Fatalf("expected 25 sample violations, got %d", len(vs))
	}

	s := Summarize(vs)

	if s.TotalViolations != 25 {
		t.Errorf("TotalViolations = %d, want 25", s.TotalViolations)
	}

	// KindCounts: every AllKinds key must be present (zero-filled or not).
	if len(s.KindCounts) != len(AllKinds) {
		t.Errorf("KindCounts has %d entries, want %d (every AllKinds)",
			len(s.KindCounts), len(AllKinds))
	}
	for _, k := range AllKinds {
		if got, want := s.KindCounts[k], wantKind[k]; got != want {
			t.Errorf("KindCounts[%s] = %d, want %d", k, got, want)
		}
	}

	// SeverityCounts: each bucket must match the spec grid.
	for sev, want := range wantSev {
		if got := s.SeverityCounts[sev]; got != want {
			t.Errorf("SeverityCounts[%d] = %d, want %d", sev, got, want)
		}
	}

	// Reconciliation: sum(KindCounts) == sum(SeverityCounts) == Total.
	sumK, sumS := 0, 0
	for _, c := range s.KindCounts {
		sumK += c
	}
	for _, c := range s.SeverityCounts {
		sumS += c
	}
	if sumK != s.TotalViolations || sumS != s.TotalViolations {
		t.Errorf("reconciliation: sum(KindCounts)=%d sum(SeverityCounts)=%d total=%d",
			sumK, sumS, s.TotalViolations)
	}

	// TopKind: missing has 5, premature has 5, others have 5 — all
	// tied. Per the contract, AllKinds declaration order wins ties;
	// premature (declared first) should be the TopKind.
	if s.TopKind != KindPremature {
		t.Errorf("TopKind = %q, want %q (premature wins declaration-order tie)",
			s.TopKind, KindPremature)
	}
	if s.TopKindCount != 5 {
		t.Errorf("TopKindCount = %d, want 5", s.TopKindCount)
	}
}

// TestSummarize_TopKindWinner exercises the tie-breaking rule with
// a non-tie input: 3 missing + 1 premature → TopKind should be
// missing (highest count).
func TestSummarize_TopKindWinner(t *testing.T) {
	vs := []Violation{
		mkViolation(KindMissing, 3, "<P-EX-001>", 1, "<<missing>>"),
		mkViolation(KindMissing, 3, "<P-EX-002>", 2, "<<missing>>"),
		mkViolation(KindMissing, 3, "<P-EX-003>", 3, "<<missing>>"),
		mkViolation(KindPremature, 2, "<P-EX-004>", 4, "blood_issued"),
	}
	s := Summarize(vs)
	if s.TopKind != KindMissing {
		t.Errorf("TopKind = %q, want %q", s.TopKind, KindMissing)
	}
	if s.TopKindCount != 3 {
		t.Errorf("TopKindCount = %d, want 3", s.TopKindCount)
	}
}

// TestSummarize_HeadlineFormat checks the Chinese headline format:
// "共 N 条漏洞：a 超前 / b 错序 / … ；飞检重点 F 条". Verifies the
// flying-inspection (severity 3) count is surfaced verbatim.
func TestSummarize_HeadlineFormat(t *testing.T) {
	vs := []Violation{
		mkViolation(KindPremature, 2, "<P-EX-001>", 1, "blood_issued"),
		mkViolation(KindMissing, 3, "<P-EX-001>", 2, "<<missing>>"),
		mkViolation(KindMissing, 3, "<P-EX-001>", 3, "<<missing>>"),
	}
	s := Summarize(vs)
	want := "共 3 条漏洞：1 超前 / 0 错序 / 2 缺失 / 0 时间漂移 / 0 数据空白；飞检重点 2 条"
	if s.Headline != want {
		t.Errorf("Headline = %q\n         want %q", s.Headline, want)
	}
	if !strings.Contains(s.Headline, "飞检重点 2 条") {
		t.Errorf("Headline should mention 飞检重点 count: %q", s.Headline)
	}
}

// TestSummarize_DomainCounts verifies the cross-domain counter
// surfaces both transfusion and icu entries (so the cross_stack
// integration test in task #38 can pin the breakdown).
func TestSummarize_DomainCounts(t *testing.T) {
	vs := []Violation{
		{Kind: KindPremature, Severity: 2, Domain: "transfusion", PatientPH: "<P-EX-001>"},
		{Kind: KindPremature, Severity: 2, Domain: "transfusion", PatientPH: "<P-EX-002>"},
		{Kind: KindOutOfOrder, Severity: 2, Domain: "icu", PatientPH: "<P-EX-001>"},
	}
	s := Summarize(vs)
	if s.DomainCounts["transfusion"] != 2 {
		t.Errorf("DomainCounts[transfusion] = %d, want 2",
			s.DomainCounts["transfusion"])
	}
	if s.DomainCounts["icu"] != 1 {
		t.Errorf("DomainCounts[icu] = %d, want 1", s.DomainCounts["icu"])
	}
}

// TestSummarize_JSONRoundTrip marshals the summary through encoding/json
// to defend against future field-name drift between Go and the
// TypeScript type mirror in web/src/types.ts.
func TestSummarize_JSONRoundTrip(t *testing.T) {
	vs := []Violation{
		mkViolation(KindPremature, 2, "<P-EX-001>", 1, "blood_issued"),
		mkViolation(KindMissing, 3, "<P-EX-002>", 2, "<<missing>>"),
	}
	s := Summarize(vs)
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Spot-check the field names that the React Flow TS type mirrors.
	// A field-name regression here would silently break the SPA's
	// "show severity counts" bar.
	wantFields := []string{
		"total_violations",
		"kind_counts",
		"severity_counts",
		"domain_counts",
		"headline",
		"top_kind",
		"top_kind_count",
	}
	bs := string(b)
	for _, f := range wantFields {
		if !strings.Contains(bs, f) {
			t.Errorf("marshalled summary missing field %q:\n%s", f, bs)
		}
	}

	// Unmarshal and compare key values.
	var rt VisualSummary
	if err := json.Unmarshal(b, &rt); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rt.TotalViolations != s.TotalViolations {
		t.Errorf("round-trip TotalViolations: got %d want %d",
			rt.TotalViolations, s.TotalViolations)
	}
	if rt.Headline != s.Headline {
		t.Errorf("round-trip Headline: got %q want %q",
			rt.Headline, s.Headline)
	}
	if rt.KindCounts[KindPremature] != s.KindCounts[KindPremature] {
		t.Errorf("round-trip KindCounts[premature]: got %d want %d",
			rt.KindCounts[KindPremature], s.KindCounts[KindPremature])
	}
	if rt.SeverityCounts[SevFlying] != s.SeverityCounts[SevFlying] {
		t.Errorf("round-trip SeverityCounts[3]: got %d want %d",
			rt.SeverityCounts[SevFlying], s.SeverityCounts[SevFlying])
	}
}

// TestChineseKindLabel covers every Kind in AllKinds so a label
// regression here would fail loudly instead of silently producing
// "未知" tooltips in the React Flow legend.
func TestChineseKindLabel(t *testing.T) {
	want := map[Kind]string{
		KindPremature:       "超前",
		KindOutOfOrder:      "错序",
		KindMissing:         "缺失",
		KindTimestampDrift:  "时间漂移",
		KindDataBlank:       "数据空白",
		KindUnknownEvent:    "未识别事件",
	}
	for k, expected := range want {
		if got := ChineseKindLabel(k); got != expected {
			t.Errorf("ChineseKindLabel(%s) = %q, want %q", k, got, expected)
		}
	}
	// Unknown kind round-trips through to its raw string.
	if got := ChineseKindLabel(Kind("not-a-real-kind")); got != "not-a-real-kind" {
		t.Errorf("ChineseKindLabel unknown = %q, want passthrough", got)
	}
}