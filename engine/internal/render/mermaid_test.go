// Package render — mermaid_test.go covers the deterministic pieces
// of the Mermaid sequence-diagram fallback. We do not test Mermaid's
// own renderer (that's a CDN-side concern); we test that our
// generator produces byte-stable, structurally valid output for
// canonical inputs.
package render

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

func mkEvent(domain, patient, evType, ts string) ingest.Event {
	t, _ := time.Parse(time.RFC3339, ts)
	return ingest.Event{
		Domain:    domain,
		PatientPH: patient,
		EventType: evType,
		Timestamp: t,
	}
}

func TestBuildTimelineTagsViolationByIndex(t *testing.T) {
	events := []ingest.Event{
		mkEvent("transfusion", "<P-EX-001>", "precheck", "2026-07-01T08:00:00+08:00"),
		mkEvent("transfusion", "<P-EX-001>", "blood_issued", "2026-07-01T08:01:00+08:00"), // line 2 — premature
		mkEvent("transfusion", "<P-EX-001>", "crossmatch_done", "2026-07-01T08:02:00+08:00"),
	}
	vs := []violation.Violation{
		{
			Kind:        violation.KindPremature,
			Severity:    2,
			Domain:      "transfusion",
			PatientPH:   "<P-EX-001>",
			EventIndex:  2, // 1-based line 2 in events slice
			EventType:   "blood_issued",
			Attribution: "事件 blood_issued 早于 crossmatch_done",
		},
	}
	doc := BuildTimeline("samples/transfusion.normal.jsonl", events, vs, "v1", "DEFAULT")
	if len(doc.Events) != 3 {
		t.Fatalf("want 3 events, got %d", len(doc.Events))
	}
	if !doc.Events[1].HasViolation {
		t.Fatalf("event 2 (blood_issued) should be tagged with violation")
	}
	if doc.Events[1].ViolationKind != string(violation.KindPremature) {
		t.Fatalf("event 2 violation kind = %q, want %q", doc.Events[1].ViolationKind, violation.KindPremature)
	}
	if doc.Events[0].HasViolation || doc.Events[2].HasViolation {
		t.Fatalf("only event 2 should be tagged")
	}
	if doc.RuleVersion != "v1" || doc.ProvinceID != "DEFAULT" {
		t.Fatalf("rule_version/province_id not propagated: %q/%q", doc.RuleVersion, doc.ProvinceID)
	}
	if len(doc.Violations) != 1 {
		t.Fatalf("violations not propagated")
	}
}

func TestBuildTimelineSkipsRouterLevelRejections(t *testing.T) {
	// Router-level rejections have EventIndex=-1 and must not be
	// attached to any source line — otherwise we'd see HasViolation
	// on the first legal event.
	events := []ingest.Event{
		mkEvent("transfusion", "<P-EX-002>", "precheck", "2026-07-01T08:00:00+08:00"),
	}
	vs := []violation.Violation{
		{
			Kind:       violation.KindUnknownEvent,
			Severity:   0,
			Domain:     "",
			PatientPH:  "",
			EventIndex: -1,
			EventType:  "<<no_routing_key>>",
		},
	}
	doc := BuildTimeline("in.jsonl", events, vs, "v1", "DEFAULT")
	if doc.Events[0].HasViolation {
		t.Fatalf("router-level rejection should not tag the first event")
	}
	if len(doc.Violations) != 1 {
		t.Fatalf("router-level violation should still appear in violations list")
	}
}

func TestBuildTimelineStableOrderAcrossRuns(t *testing.T) {
	events := []ingest.Event{
		mkEvent("transfusion", "<P-EX-002>", "precheck", "2026-07-01T09:00:00+08:00"),
		mkEvent("transfusion", "<P-EX-001>", "precheck", "2026-07-01T08:00:00+08:00"),
		mkEvent("icu", "<P-EX-001>", "admit", "2026-07-01T07:00:00+08:00"),
	}
	a := BuildTimeline("x", events, nil, "v1", "DEFAULT")
	b := BuildTimeline("x", events, nil, "v1", "DEFAULT")
	aj, _ := json.Marshal(a.Events)
	bj, _ := json.Marshal(b.Events)
	if string(aj) != string(bj) {
		t.Fatalf("BuildTimeline must be deterministic across runs:\n%s\nvs\n%s", aj, bj)
	}
	// Order should be: icu/<P-EX-001> (07:00) → transfusion/<P-EX-001> (08:00) → transfusion/<P-EX-002> (09:00)
	if a.Events[0].PatientPH != "<P-EX-001>" || a.Events[0].Domain != "icu" {
		t.Fatalf("event 0 should be icu/<P-EX-001>, got %s/%s", a.Events[0].Domain, a.Events[0].PatientPH)
	}
	if a.Events[2].PatientPH != "<P-EX-002>" {
		t.Fatalf("event 2 should be <P-EX-002>, got %s", a.Events[2].PatientPH)
	}
}

func TestRenderMermaidIsValidSequenceSyntax(t *testing.T) {
	events := []ingest.Event{
		mkEvent("transfusion", "<P-EX-001>", "precheck", "2026-07-01T08:00:00+08:00"),
		mkEvent("transfusion", "<P-EX-001>", "blood_issued", "2026-07-01T08:01:00+08:00"),
	}
	vs := []violation.Violation{
		{Kind: violation.KindPremature, Severity: 2, Domain: "transfusion", PatientPH: "<P-EX-001>", EventIndex: 2, EventType: "blood_issued", Attribution: "应晚于 crossmatch_done"},
	}
	doc := BuildTimeline("x", events, vs, "v1", "DEFAULT")
	src := RenderMermaid(doc)
	if !strings.HasPrefix(src, "sequenceDiagram") {
		t.Fatalf("missing sequenceDiagram header:\n%s", src)
	}
	// classDef / `:::` class hints are flowchart-only — they make
	// Mermaid throw "Syntax error in text" inside a sequenceDiagram.
	// The renderer must NOT emit them.
	if strings.Contains(src, "classDef") {
		t.Fatalf("sequenceDiagram must not contain classDef (flowchart-only):\n%s", src)
	}
	if strings.Contains(src, ":::") {
		t.Fatalf("sequenceDiagram must not contain ::: class hints (flowchart-only):\n%s", src)
	}
	if !strings.Contains(src, "participant P_transfusion__P_EX_001") {
		t.Fatalf("participant id not sanitised:\n%s", src)
	}
	// Severity is now conveyed by the [sN kind] message tag ...
	if !strings.Contains(src, "[s2 premature]") {
		t.Fatalf("violation message missing severity tag:\n%s", src)
	}
	// ... and by a rect rgb(...) shading block around the violation arrow.
	if !strings.Contains(src, "rect rgb(") || !strings.Contains(src, "\n    end\n") {
		t.Fatalf("violation arrow missing rect rgb shading block:\n%s", src)
	}
	if !strings.Contains(src, "Note over") {
		t.Fatalf("expected Note over block for violation:\n%s", src)
	}
}

func TestRenderHTMLIsSelfContained(t *testing.T) {
	events := []ingest.Event{
		mkEvent("transfusion", "<P-EX-001>", "precheck", "2026-07-01T08:00:00+08:00"),
	}
	doc := BuildTimeline("samples/transfusion.normal.jsonl", events, nil, "v1", "DEFAULT")
	html := RenderHTML(doc)
	if !strings.Contains(html, "<!doctype html>") {
		t.Fatalf("missing doctype")
	}
	if !strings.Contains(html, "samples/transfusion.normal.jsonl") {
		t.Fatalf("missing source path in header")
	}
	if !strings.Contains(html, "v1") || !strings.Contains(html, "DEFAULT") {
		t.Fatalf("missing rule_version / province_id in header")
	}
	if !strings.Contains(html, "无漏洞") {
		t.Fatalf("clean summary should mention 无漏洞")
	}
	if !strings.Contains(html, "cdn.jsdelivr.net") {
		t.Fatalf("Mermaid CDN reference missing (offline fallback still works without it)")
	}
}

func TestParticipantIDSanitisesBrackets(t *testing.T) {
	got := participantID("<P-EX-001>", "icu")
	if strings.ContainsAny(got, "<>-") {
		t.Fatalf("participant id should not contain angle brackets or hyphens: %q", got)
	}
	if !strings.HasPrefix(got, "P_icu_") {
		t.Fatalf("participant id should start with domain prefix: %q", got)
	}
}

func TestSeverityColorStable(t *testing.T) {
	// Smoke test that severityColor returns something non-empty for
	// every documented severity bucket. Drift here would silently
	// change the rendered Mermaid diagram.
	want := map[int]bool{0: true, 1: true, 2: true, 3: true}
	for s := range want {
		c := severityColor(s)
		if c == "" {
			t.Fatalf("severity %d has empty colour", s)
		}
	}
}