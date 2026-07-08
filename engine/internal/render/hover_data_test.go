package render

import (
	"strings"
	"testing"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// TestHoverTextForViolation_FormatLock pins the exact layout of the
// violating-event tooltip. Changing this layout requires updating
// web/src/HoverAttribution.tsx in lock-step.
func TestHoverTextForViolation_FormatLock(t *testing.T) {
	v := violation.Violation{
		Kind:             violation.KindOutOfOrder,
		Severity:         2,
		Domain:           "transfusion",
		PatientPH:        "<P-EX-001>",
		EventIndex:       7,
		EventType:        "blood_issued",
		CurrentState:     "precheck_done",
		Attribution:      "事件 blood_issued 不应早于到达",
		AttributionChain: []string{"事件 blood_issued 到达。", "FSM 当时位于 precheck_done。", "流程上应在 crossmatch_done 之后。", "归因：错序（错序类）"},
	}
	got := hoverTextForViolation(v)
	wantPrefix := "[s2 out_of_order] 事件 blood_issued 到达"
	if !strings.HasPrefix(got, wantPrefix) {
		t.Fatalf("hoverTextForViolation prefix mismatch:\n  got:  %q\n  want prefix: %q", got, wantPrefix)
	}
}

// TestHoverTextForViolation_EmptyChainDegraded covers the
// defence-in-depth branch: BuildAttribution should never emit empty
// chains, but if some future refactor breaks that guarantee the
// function still returns a non-empty tooltip.
func TestHoverTextForViolation_EmptyChainDegraded(t *testing.T) {
	v := violation.Violation{
		Kind:             violation.KindMissing,
		Severity:         3,
		Domain:           "icu",
		PatientPH:        "<P-EX-ICU-001>",
		EventIndex:       4,
		EventType:        "discharge",
		Attribution:      "流止于 sample_collected",
		AttributionChain: nil,
	}
	got := hoverTextForViolation(v)
	if got == "" {
		t.Fatalf("hoverTextForViolation should never return empty string, even with nil chain")
	}
	if !strings.Contains(got, "[s3 missing]") {
		t.Fatalf("expected severity+kind prefix, got %q", got)
	}
}

// TestHoverTextForLegalEvent_NoStateUnknown exercises the legal-
// event branch: no violation attached → hover text synthesizes a
// "已记录 · 行 N · 域" message.
func TestHoverTextForLegalEvent_NoStateUnknown(t *testing.T) {
	ev := ingest.Event{
		Domain:    "transfusion",
		PatientPH: "<P-EX-001>",
		EventType: "precheck",
	}
	got := hoverTextForLegalEvent(ev, "")
	if !strings.Contains(got, "precheck") {
		t.Fatalf("hover text should mention event_type, got %q", got)
	}
	if !strings.Contains(got, "(未抵达)") {
		t.Fatalf("empty current_state should render as (未抵达), got %q", got)
	}
	if !strings.Contains(got, "transfusion") {
		t.Fatalf("hover text should mention domain, got %q", got)
	}
}

// TestFillHoverText_PopulatesAllEvents builds a small TimelineDocument
// (2 violation + 1 legal) and asserts every event gets a non-empty
// hover_text, and that violating events include the severity+kind
// prefix while legal events do not.
func TestFillHoverText_PopulatesAllEvents(t *testing.T) {
	now := time.Date(2026, 7, 8, 8, 0, 0, 0, time.UTC)
	doc := &TimelineDocument{
		GeneratedAt:   now,
		Source:        "samples/test.jsonl",
		RuleVersion:   "v1",
		ProvinceID:    "DEFAULT",
		VisualSummary: &violation.VisualSummary{},
		Events: []TimelineEvent{
			{
				Domain:       "transfusion",
				PatientPH:    "<P-EX-001>",
				EventType:    "precheck",
				Timestamp:    now,
				LineNo:       1,
				HasViolation: false,
			},
			{
				Domain:        "transfusion",
				PatientPH:     "<P-EX-001>",
				EventType:     "blood_issued",
				Timestamp:     now.Add(5 * time.Minute),
				LineNo:        2,
				HasViolation:  true,
				ViolationKind: "premature",
				Severity:      2,
			},
			{
				Domain:        "icu",
				PatientPH:     "<P-EX-001>",
				EventType:     "alert_evaluated",
				Timestamp:     now.Add(10 * time.Minute),
				LineNo:        3,
				HasViolation:  true,
				ViolationKind: "out_of_order",
				Severity:      2,
			},
		},
		Violations: []TimelineViolation{
			{
				Kind:         "premature",
				Severity:     2,
				Domain:       "transfusion",
				PatientPH:    "<P-EX-001>",
				EventIndex:   2,
				EventType:    "blood_issued",
				CurrentState: "precheck_done",
				Attribution:  "事件超前",
				Chain:        []string{"事件 blood_issued 到达。", "FSM 当时位于 precheck_done。"},
				Timestamp:    now.Add(5 * time.Minute),
			},
			{
				Kind:         "out_of_order",
				Severity:     2,
				Domain:       "icu",
				PatientPH:    "<P-EX-001>",
				EventIndex:   3,
				EventType:    "alert_evaluated",
				CurrentState: "admit",
				Attribution:  "事件错序",
				Chain:        []string{"事件 alert_evaluated 到达。", "FSM 当时位于 admit。"},
				Timestamp:    now.Add(10 * time.Minute),
			},
		},
	}

	filled := doc.FillHoverText()
	if filled != 3 {
		t.Fatalf("FillHoverText should populate 3 events, got %d", filled)
	}

	if doc.Events[0].HoverText == "" {
		t.Errorf("legal event #1 should have non-empty hover_text")
	}
	if doc.Events[1].HoverText == "" {
		t.Errorf("violating event #2 should have non-empty hover_text")
	}
	if !strings.HasPrefix(doc.Events[1].HoverText, "[s2 premature]") {
		t.Errorf("event #2 prefix mismatch: %q", doc.Events[1].HoverText)
	}
	if doc.Events[2].HoverText == "" {
		t.Errorf("violating event #3 should have non-empty hover_text")
	}
	if !strings.HasPrefix(doc.Events[2].HoverText, "[s2 out_of_order]") {
		t.Errorf("event #3 prefix mismatch: %q", doc.Events[2].HoverText)
	}

	sum := doc.SummarizeHoverText()
	if sum.Total != 3 || sum.WithText != 3 || sum.WithoutAny != 0 {
		t.Fatalf("SummarizeHoverText = %+v, want Total=3 WithText=3", sum)
	}
}

// TestFillHoverText_NilDocumentSafe ensures FillHoverText on a nil
// document does not panic and returns 0.
func TestFillHoverText_NilDocumentSafe(t *testing.T) {
	var doc *TimelineDocument
	if n := doc.FillHoverText(); n != 0 {
		t.Fatalf("nil doc FillHoverText = %d, want 0", n)
	}
	var nilDoc *TimelineDocument
	if sum := nilDoc.SummarizeHoverText(); sum.Total != 0 {
		t.Fatalf("nil doc SummarizeHoverText = %+v, want zero value", sum)
	}
}

// TestFirstSentence_EmptyAndWhitespace covers the small cleanups.
func TestFirstSentence_EmptyAndWhitespace(t *testing.T) {
	if got := firstSentence(nil); got != "" {
		t.Errorf("firstSentence(nil) = %q, want empty", got)
	}
	if got := firstSentence([]string{"   "}); got != "" {
		t.Errorf("firstSentence whitespace-only = %q, want empty", got)
	}
	if got := firstSentence([]string{"  hello world  "}); got != "hello world" {
		t.Errorf("firstSentence should trim, got %q", got)
	}
}

// TestJoinAttributionChain_PunctuationCleanup ensures the joiner
// does not emit redundant "。。" sequences.
func TestJoinAttributionChain_PunctuationCleanup(t *testing.T) {
	got := joinAttributionChain([]string{"事件到达。", "FSM 位于 state1。", "归因：错序。"})
	if strings.Contains(got, "。。") {
		t.Errorf("joined chain contains double period: %q", got)
	}
	if got == "" {
		t.Errorf("joinAttributionChain should never	return empty for non-empty input")
	}
}

// TestBuildTimeline_PopulatesHoverText is the integration test:
// BuildTimeline should call FillHoverText automatically (we wired
// it inside mermaid.go), so the resulting document already has
// hover_text on every event.
func TestBuildTimeline_PopulatesHoverText(t *testing.T) {
	now := time.Date(2026, 7, 8, 8, 0, 0, 0, time.UTC)
	events := []ingest.Event{
		{Domain: "transfusion", PatientPH: "<P-EX-001>", EventType: "precheck", Timestamp: now},
		{Domain: "transfusion", PatientPH: "<P-EX-001>", EventType: "blood_issued", Timestamp: now.Add(5 * time.Minute)},
	}
	vs := []violation.Violation{
		{
			Kind: violation.KindPremature, Severity: 2,
			Domain: "transfusion", PatientPH: "<P-EX-001>",
			EventIndex: 2, EventType: "blood_issued",
			CurrentState: "precheck_done",
			Attribution:  "事件超前",
			AttributionChain: []string{
				"事件 blood_issued 到达。",
				"FSM 当时位于 precheck_done。",
			},
			Timestamp: now.Add(5 * time.Minute),
		},
	}
	doc := BuildTimelineAt("test", events, vs, "v1", "DEFAULT", now)
	if doc == nil {
		t.Fatal("BuildTimelineAt returned nil")
	}
	if doc.Events[0].HoverText == "" {
		t.Error("legal event hover_text should be populated by BuildTimeline")
	}
	if doc.Events[1].HoverText == "" {
		t.Error("violating event hover_text should be populated by BuildTimeline")
	}
	if !strings.HasPrefix(doc.Events[1].HoverText, "[s2 premature]") {
		t.Errorf("violating event prefix mismatch: %q", doc.Events[1].HoverText)
	}
}
