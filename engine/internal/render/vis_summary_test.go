package render

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// mkIngestEvent is a tiny constructor so the visual-summary tests
// stay readable. Mirrors the test helper in mermaid_test.go.
func mkIngestEvent(domain, patient, evType string, ts time.Time) ingest.Event {
	return ingest.Event{
		Domain:    domain,
		PatientPH: patient,
		EventType: evType,
		Timestamp: ts,
	}
}

// TestBuildTimeline_PopulatesVisualSummary verifies the unified
// TimelineDocument now includes the visual_summary block at the
// top level. The block must include every field the React Flow SPA
// reads (kind_counts / severity_counts / domain_counts / headline /
// top_kind / top_kind_count).
func TestBuildTimeline_PopulatesVisualSummary(t *testing.T) {
	events := []ingest.Event{
		mkIngestEvent("transfusion", "<P-EX-001>", "precheck", time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)),
		mkIngestEvent("transfusion", "<P-EX-001>", "blood_issued", time.Date(2026, 7, 1, 8, 1, 0, 0, time.UTC)),
	}
	vs := []violation.Violation{
		{Kind: violation.KindPremature, Severity: 2, Domain: "transfusion", PatientPH: "<P-EX-001>", EventIndex: 2},
		{Kind: violation.KindMissing, Severity: 3, Domain: "transfusion", PatientPH: "<P-EX-001>", EventIndex: 3},
	}

	doc := BuildTimelineAt(
		"samples/transfusion.test.jsonl",
		events, vs, "v1", "DEFAULT",
		time.Date(2026, 7, 8, 18, 51, 22, 0, time.FixedZone("CST", 8*3600)),
	)
	if doc.VisualSummary == nil {
		t.Fatalf("BuildTimeline did not populate VisualSummary")
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	bs := string(b)

	// Required wire fields the React Flow SPA indexes against.
	for _, want := range []string{
		`"visual_summary"`,
		`"kind_counts"`,
		`"severity_counts"`,
		`"domain_counts"`,
		`"headline"`,
		`"top_kind"`,
		`"top_kind_count"`,
	} {
		if !strings.Contains(bs, want) {
			t.Errorf("wire JSON missing field %q:\n%s", want, bs)
		}
	}

	// Spot-check counts.
	if !strings.Contains(bs, `"premature":1`) {
		t.Errorf("kind_counts[premature] missing or wrong:\n%s", bs)
	}
	if !strings.Contains(bs, `"missing":1`) {
		t.Errorf("kind_counts[missing] missing or wrong:\n%s", bs)
	}
	if !strings.Contains(bs, `"transfusion":2`) {
		t.Errorf("domain_counts[transfusion] missing or wrong:\n%s", bs)
	}
	// Severity 3 (flying) should appear once.
	if !strings.Contains(bs, `"3":1`) {
		t.Errorf("severity_counts[3] missing or wrong:\n%s", bs)
	}
	// Headline must mention 飞检重点 1 条.
	if !strings.Contains(bs, "飞检重点 1 条") {
		t.Errorf("headline missing '飞检重点 1 条':\n%s", bs)
	}
}

// TestBuildTimeline_EmptyViolations verifies the empty-state shape:
// visual_summary block is present, counts are zero-filled, headline
// reads the empty-state string. This protects the React Flow bar
// chart from a "no visual_summary key" panic when an audit reader
// opens a clean event stream.
func TestBuildTimeline_EmptyViolations(t *testing.T) {
	doc := BuildTimelineAt(
		"samples/transfusion.clean.jsonl",
		nil, nil, "v1", "DEFAULT",
		time.Date(2026, 7, 8, 18, 51, 22, 0, time.UTC),
	)
	if doc.VisualSummary == nil {
		t.Fatalf("BuildTimeline must populate VisualSummary even when violations are empty")
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	bs := string(b)
	if !strings.Contains(bs, `"total_violations":0`) {
		t.Errorf("expected total_violations:0:\n%s", bs)
	}
	if !strings.Contains(bs, "无漏洞，事件流全部合法") {
		t.Errorf("expected empty-state headline:\n%s", bs)
	}
	// Every AllKinds entry should still be present (zero-filled).
	for _, k := range violation.AllKinds {
		needle := `"` + string(k) + `":0`
		if !strings.Contains(bs, needle) {
			t.Errorf("kind_counts missing zero entry for %s:\n%s", k, bs)
		}
	}
}

// TestBuildTimeline_25SampleGrid is the spec.md "5 类 × 5 条"
// acceptance grid for the render-side output. It calls BuildTimeline
// with the same 25-sample grid the violation package tests against
// (see visual_summary_test.go TestSummarize_5Kinds_5SamplesEach)
// and asserts the rendered JSON matches the expected reconciliation:
// kind_counts totals to 25, severity_counts {0:1, 1:13, 2:7, 3:4}
// sums to 25, headline is non-empty, top_kind is "premature"
// (declaration-order tie-break).
func TestBuildTimeline_25SampleGrid(t *testing.T) {
	vs := make([]violation.Violation, 0, 25)
	// 5 premature — distribution: 1×s0, 1×s1, 2×s2, 1×s3
	for i, sev := range []violation.Severity{0, 1, 2, 2, 3} {
		vs = append(vs, violation.Violation{
			Kind: violation.KindPremature, Severity: sev,
			Domain: "transfusion", PatientPH: "<P-EX-001>", EventIndex: i + 1,
		})
	}
	// 5 out_of_order — 0×s0, 2×s1, 3×s2, 0×s3
	for i, sev := range []violation.Severity{1, 1, 2, 2, 2} {
		vs = append(vs, violation.Violation{
			Kind: violation.KindOutOfOrder, Severity: sev,
			Domain: "transfusion", PatientPH: "<P-EX-002>", EventIndex: i + 1,
		})
	}
	// 5 missing — 0×s0, 1×s1, 1×s2, 3×s3
	for i, sev := range []violation.Severity{1, 2, 3, 3, 3} {
		vs = append(vs, violation.Violation{
			Kind: violation.KindMissing, Severity: sev,
			Domain: "transfusion", PatientPH: "<P-EX-003>", EventIndex: i + 1,
		})
	}
	// 5 timestamp_drift — all s1
	for i := 0; i < 5; i++ {
		vs = append(vs, violation.Violation{
			Kind: violation.KindTimestampDrift, Severity: 1,
			Domain: "icu", PatientPH: "<P-EX-004>", EventIndex: i + 1,
		})
	}
	// 5 data_blank — 4×s1, 1×s2
	for i, sev := range []violation.Severity{1, 1, 1, 1, 2} {
		vs = append(vs, violation.Violation{
			Kind: violation.KindDataBlank, Severity: sev,
			Domain: "icu", PatientPH: "<P-EX-005>", EventIndex: i + 1,
		})
	}

	doc := BuildTimelineAt(
		"samples/grid.jsonl", nil, vs, "v1", "DEFAULT",
		time.Date(2026, 7, 8, 18, 51, 22, 0, time.UTC),
	)
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	// Unmarshal back into a generic map and check counts directly.
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	vs2, ok := m["visual_summary"].(map[string]any)
	if !ok {
		t.Fatalf("visual_summary not present:\n%s", b)
	}
	if total, _ := vs2["total_violations"].(float64); int(total) != 25 {
		t.Errorf("total_violations = %v, want 25", total)
	}
	kc, _ := vs2["kind_counts"].(map[string]any)
	// 5 main kinds × 5 samples each = 25; unknown_event is 0 (zero-filled).
	mainKinds := []string{
		string(violation.KindPremature),
		string(violation.KindOutOfOrder),
		string(violation.KindMissing),
		string(violation.KindTimestampDrift),
		string(violation.KindDataBlank),
	}
	for _, k := range mainKinds {
		if v, ok := kc[k].(float64); !ok || int(v) != 5 {
			t.Errorf("kind_counts[%s] = %v, want 5", k, kc[k])
		}
	}
	sc, _ := vs2["severity_counts"].(map[string]any)
	wantSev := map[string]int{"0": 1, "1": 13, "2": 7, "3": 4}
	for k, want := range wantSev {
		got, ok := sc[k].(float64)
		if !ok {
			t.Errorf("severity_counts[%s] missing", k)
			continue
		}
		if int(got) != want {
			t.Errorf("severity_counts[%s] = %d, want %d", k, int(got), want)
		}
	}
	if topKind, _ := vs2["top_kind"].(string); topKind != string(violation.KindPremature) {
		t.Errorf("top_kind = %q, want %q", topKind, violation.KindPremature)
	}
	// Cross-domain counts must surface both transfusion and icu.
	dc, _ := vs2["domain_counts"].(map[string]any)
	if int(dc["transfusion"].(float64)) != 15 {
		t.Errorf("domain_counts[transfusion] = %v, want 15", dc["transfusion"])
	}
	if int(dc["icu"].(float64)) != 10 {
		t.Errorf("domain_counts[icu] = %v, want 10", dc["icu"])
	}
}

// TestVisualSummaryFromViolations exercises the render-package
// adapter to make sure it stays in lock-step with violation.Summarize.
// A drift here would silently break the cmd/fsm-warden render.go
// CLI path that uses the adapter.
func TestVisualSummaryFromViolations(t *testing.T) {
	vs := []violation.Violation{
		{Kind: violation.KindPremature, Severity: 2, Domain: "transfusion"},
	}
	got := VisualSummaryFromViolations(vs)
	if got.TotalViolations != 1 {
		t.Errorf("TotalViolations = %d, want 1", got.TotalViolations)
	}
	if got.KindCounts[violation.KindPremature] != 1 {
		t.Errorf("KindCounts[premature] = %d, want 1",
			got.KindCounts[violation.KindPremature])
	}
}