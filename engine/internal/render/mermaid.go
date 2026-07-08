// Package render owns the static (no-Node) end of M5's "timeline
// visualization" requirement. The React Flow SPA is the primary
// timeline UI; this package is the *fallback* that produces a
// self-contained HTML page readable by anyone with a browser and no
// internet access — which is exactly the situation a flying-inspection
// nurse leader or hospital IT lead is likely to be in.
//
// We deliberately avoid pulling in any JS templating library: the
// Mermaid sequence diagram is hand-rolled as a string so the output is
// byte-deterministic, easy to grep, and easy to diff in PRs.
//
// The renderer takes the same (events, violations, rules_version)
// triple that the React Flow app consumes via dist/timeline.json. The
// two outputs are kept in lock-step by rendering off the same
// intermediate TimelineDocument struct.
package render

import (
	"fmt"
	"html"
	"sort"
	"strings"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// TimelineDocument is the shared contract between this package and
// the React Flow SPA. Both consumers read dist/timeline.json; both
// must tolerate the same field set. Adding a field here requires
// updating web/src/types.ts as well.
//
// The schema is deliberately additive (no enum-locked field) so the
// Go side and the TS side can evolve independently as long as both
// understand the same field names.
type TimelineDocument struct {
	// GeneratedAt is the wall-clock time at which the document was
	// produced. Echoed in the Mermaid header so audit-side grep is
	// unambiguous about which render produced the file.
	GeneratedAt time.Time `json:"generated_at"`

	// Source is the path of the JSONL file the document was rendered
	// from. Free-form: kept as-given.
	Source string `json:"source"`

	// RuleVersion and ProvinceID propagate from the rules JSON that
	// drove the FSM. They appear in the Mermaid header so the page
	// itself is self-describing.
	RuleVersion string `json:"rule_version"`
	ProvinceID  string `json:"province_id"`

	// Events is the timestamp-sorted list of source events. The
	// React Flow side renders one node per Event; the Mermaid side
	// groups events by domain and emits per-participant lifelines.
	Events []TimelineEvent `json:"events"`

	// Violations is the sorted list of FSM-attributed irregularities.
	// Sorted by (patient_placeholder, domain, event_index) so the
	// React Flow legend and the Mermaid note blocks line up.
	Violations []TimelineViolation `json:"violations"`

	// VisualSummary is the M3 (归因器) summary block consumed by
	// the M5 React Flow right-side bar chart. Optional (omitempty)
	// so older dist/timeline.json files written before task #24
	// still parse cleanly; the React Flow SPA falls back to
	// re-aggregating from the violations list when this is absent.
	// See engine/internal/violation/visual_summary.go for the
	// computation; mirror in web/src/types.ts and web/src/VisSummary.tsx.
	VisualSummary *violation.VisualSummary `json:"visual_summary,omitempty"`
}

// TimelineEvent mirrors the ingest.Event fields we surface in the
// timeline. We do not embed ingest.Event directly so the JSON schema
// stays narrow and the web SPA does not have to mirror the full
// ingest struct.
//
// HoverText (task #29) is the pre-formatted Chinese tooltip that
// appears when the React Flow node receives a mouseEnter event. For
// violation events it is the joined attribution chain's first
// sentence (the "what went wrong" line); for legal events it is a
// short one-liner stating the FSM state. Computed Go-side so every
// downstream consumer (web SPA, Mermaid fallback, JSON-LD evidence
// pack) gets the same string without re-running aggregation.
type TimelineEvent struct {
	Domain        string    `json:"domain"`
	PatientPH     string    `json:"patient_placeholder"`
	EventType     string    `json:"event_type"`
	Timestamp     time.Time `json:"timestamp"`
	OperatorPH    string    `json:"operator_id_placeholder,omitempty"`
	DevicePH      string    `json:"device_id_placeholder,omitempty"`
	EncounterID   string    `json:"encounter_id,omitempty"`
	LineNo        int       `json:"line_no"`
	HasViolation  bool      `json:"has_violation"`
	ViolationKind string    `json:"violation_kind,omitempty"`
	Severity      int       `json:"severity,omitempty"`
	HoverText     string    `json:"hover_text,omitempty"`
}

// TimelineViolation is the projection of violation.Violation that the
// timeline needs. We do not embed violation.Violation directly for
// the same reason TimelineEvent does not embed ingest.Event — keeps
// the JSON schema narrow.
type TimelineViolation struct {
	Kind        string    `json:"kind"`
	Severity    int       `json:"severity"`
	Domain      string    `json:"domain"`
	PatientPH   string    `json:"patient_placeholder"`
	EventIndex  int       `json:"event_index"`
	EventType   string    `json:"event_type"`
	CurrentState string   `json:"current_state"`
	Attribution string    `json:"attribution"`
	Chain       []string  `json:"chain"`
	Timestamp   time.Time `json:"timestamp"`
}

// BuildTimeline constructs a TimelineDocument from a source slice of
// ingest events plus the violation list produced by the FSM. The
// HasViolation / ViolationKind / Severity fields are populated by
// matching event indices against the violation list. Events with no
// matching violation are emitted as plain (HasViolation=false).
//
// The VisualSummary block is also populated (task #24) by fanning
// the violation list through violation.Summarize. Callers that want
// a custom (caller-controlled) GeneratedAt — e.g. the JSON-LD
// evidence pack which needs a deterministic timestamp for SM3 chain
// hashing — can use BuildTimelineAt instead.
func BuildTimeline(source string, events []ingest.Event, vs []violation.Violation, ruleVersion, provinceID string) *TimelineDocument {
	return BuildTimelineAt(source, events, vs, ruleVersion, provinceID, time.Now())
}

// BuildTimelineAt is the deterministic-timestamp variant of
// BuildTimeline (added in task #24 for testability + SM3 chain
// reproducibility). Callers that want to pin GeneratedAt to a known
// value (so the SM3 hash chain in the M6 evidence pack is byte-
// stable) use this entry point.
func BuildTimelineAt(source string, events []ingest.Event, vs []violation.Violation, ruleVersion, provinceID string, generatedAt time.Time) *TimelineDocument {
	// Index violations by (patient_placeholder, domain, event_index)
	// so we can do an O(N) merge instead of an O(N*V) scan.
	type vk struct {
		PatientPH  string
		Domain     string
		EventIndex int
	}
	byVK := map[vk]violation.Violation{}
	for _, v := range vs {
		if v.Kind == violation.KindUnknownEvent && v.EventIndex == -1 {
			// router-level rejection — no source line to tag
			continue
		}
		byVK[vk{v.PatientPH, v.Domain, v.EventIndex}] = v
	}

	doc := &TimelineDocument{
		GeneratedAt:  generatedAt,
		Source:       source,
		RuleVersion:  ruleVersion,
		ProvinceID:   provinceID,
		Events:       make([]TimelineEvent, 0, len(events)),
		Violations:   make([]TimelineViolation, 0, len(vs)),
	}

	for i, ev := range events {
		te := TimelineEvent{
			Domain:     ev.Domain,
			PatientPH:  ev.PatientPH,
			EventType:  ev.EventType,
			Timestamp:  ev.Timestamp,
			OperatorPH: ev.OperatorPH,
			DevicePH:   ev.DevicePH,
			EncounterID: ev.EncounterID,
			LineNo:     i + 1, // 1-based for human readability
		}
		if v, ok := byVK[vk{ev.PatientPH, ev.Domain, i + 1}]; ok {
			te.HasViolation = true
			te.ViolationKind = string(v.Kind)
			te.Severity = v.Severity
		}
		doc.Events = append(doc.Events, te)
	}

	for _, v := range vs {
		doc.Violations = append(doc.Violations, TimelineViolation{
			Kind:         string(v.Kind),
			Severity:     v.Severity,
			Domain:       v.Domain,
			PatientPH:    v.PatientPH,
			EventIndex:   v.EventIndex,
			EventType:    v.EventType,
			CurrentState: v.CurrentState,
			Attribution:  v.Attribution,
			Chain:        append([]string(nil), v.AttributionChain...),
			Timestamp:    v.Timestamp,
		})
	}

	// Stable sort: events by (patient_placeholder, domain, timestamp, line_no);
	// violations by (patient_placeholder, domain, event_index).
	sort.SliceStable(doc.Events, func(i, j int) bool {
		if doc.Events[i].PatientPH != doc.Events[j].PatientPH {
			return doc.Events[i].PatientPH < doc.Events[j].PatientPH
		}
		if doc.Events[i].Domain != doc.Events[j].Domain {
			return doc.Events[i].Domain < doc.Events[j].Domain
		}
		if !doc.Events[i].Timestamp.Equal(doc.Events[j].Timestamp) {
			return doc.Events[i].Timestamp.Before(doc.Events[j].Timestamp)
		}
		return doc.Events[i].LineNo < doc.Events[j].LineNo
	})
	sort.SliceStable(doc.Violations, func(i, j int) bool {
		if doc.Violations[i].PatientPH != doc.Violations[j].PatientPH {
			return doc.Violations[i].PatientPH < doc.Violations[j].PatientPH
		}
		if doc.Violations[i].Domain != doc.Violations[j].Domain {
			return doc.Violations[i].Domain < doc.Violations[j].Domain
		}
		return doc.Violations[i].EventIndex < doc.Violations[j].EventIndex
	})

	// Task #24: populate the VisualSummary block (kind counts,
	// severity counts, headline, top_kind). The summary is the M5
	// React Flow right-side bar chart's data source. Always populated
	// (even for an empty violation list) so the SPA never has to
	// special-case "no visual_summary key".
	summary := violation.Summarize(vs)
	doc.VisualSummary = &summary

	// Task #29: populate per-event HoverText. Done last so the
	// VisualSummary and Violations slice are already populated
	// (FillHoverText reads from doc.Violations). For violating
	// events we use the joined attribution chain's first sentence;
	// for legal events we emit a "流程位于 ..." line so the React
	// Flow tooltip is never empty for any event in the document.
	doc.FillHoverText()

	return doc
}

// severityColor returns the Mermaid classDef colour for a severity
// 0..3. We pick the colour names that are valid Mermaid classDef
// values without requiring a CSS extension.
func severityColor(s int) string {
	switch s {
	case 0:
		return "#9aa0a6" // hint — grey
	case 1:
		return "#fbbc04" // notice — amber
	case 2:
		return "#f57c00" // important — orange
	case 3:
		return "#d93025" // flying — red
	default:
		return "#1a73e8"
	}
}

// severityRGB returns the "R, G, B" triple used inside a Mermaid
// sequenceDiagram `rect rgb(...)` block to shade a violation message.
// Sequence diagrams do NOT support classDef/`:::` class hints (those
// are flowchart-only) — `rect rgb(...)` is the supported way to tint a
// message region, so violation arrows are wrapped in a coloured rect.
func severityRGB(s int) string {
	switch s {
	case 0:
		return "232, 234, 237" // hint — grey
	case 1:
		return "254, 247, 224" // notice — pale amber
	case 2:
		return "253, 236, 234" // important — pale orange/red
	case 3:
		return "252, 224, 222" // flying — pale red
	default:
		return "232, 240, 254"
	}
}

// severityTag returns the short tag prepended to a violation note.
// e.g. "[v3] out_of_order" reads as "severity-3 out_of_order".
func severityTag(kind string, severity int) string {
	return fmt.Sprintf("[s%d %s]", severity, kind)
}

// participantID returns a Mermaid-safe participant identifier. Mermaid
// participant ids must start with a letter and contain only letters,
// digits, and underscores — patient placeholders contain angle
// brackets and hyphens, so we strip and prefix them.
func participantID(patient string, domain string) string {
	var b strings.Builder
	b.WriteString("P_")
	b.WriteString(domain)
	b.WriteByte('_')
	for _, r := range patient {
		switch {
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// participantLabel returns the human-readable participant label that
// Mermaid displays alongside the participant id.
func participantLabel(patient string, domain string) string {
	return fmt.Sprintf("%s · %s", patient, domain)
}

// mermaidHeader renders the Mermaid sequenceDiagram preamble. Sequence
// diagrams support `autonumber` but NOT `classDef`/`:::` class hints
// (those are flowchart-only and make Mermaid throw "Syntax error in
// text"). Severity is instead conveyed by the `[sN kind]` tag inside
// each violation message and by wrapping violation arrows in a
// `rect rgb(...)` block (see mermaidBody).
func mermaidHeader() string {
	var b strings.Builder
	b.WriteString("sequenceDiagram\n")
	b.WriteString("    autonumber\n")
	return b.String()
}

// maxDiagramEvents bounds how many event arrows the Mermaid fallback
// renders in a single page. A sequence diagram with hundreds of arrows
// blows past Mermaid's default maxTextSize (50000 chars) — the runtime
// then refuses to draw anything and prints "Maximum text size in
// diagram exceeded", which is worse than a bounded view. Just as
// important: an 800-arrow lifeline is unreadable for the audit reader
// this page is meant for. The full event/violation *totals* are always
// shown in the page header and violation summary; the diagram itself
// renders a bounded, violation-first slice. When truncation happens it
// is announced explicitly (never a silent cap).
const maxDiagramEvents = 60

// eventKey identifies a timeline event by the tuple that also keys a
// violation (patient, domain, 1-based line number == violation
// EventIndex). Used to keep the footer's Note blocks aligned with the
// events actually drawn in the (possibly truncated) body.
type eventKey struct {
	patient string
	domain  string
	lineNo  int
}

// selectDiagramEvents returns the subset of events to draw in the
// Mermaid body, preferring violation-bearing events so the audit signal
// survives truncation, then back-filling with legal events for context.
// Original sort order is preserved among the selected events so the
// lifelines stay coherent. The bool reports whether truncation occurred.
func selectDiagramEvents(doc *TimelineDocument) ([]TimelineEvent, bool) {
	if len(doc.Events) <= maxDiagramEvents {
		return doc.Events, false
	}
	keep := make([]bool, len(doc.Events))
	n := 0
	// Pass 1: violation events first.
	for i, e := range doc.Events {
		if n >= maxDiagramEvents {
			break
		}
		if e.HasViolation {
			keep[i] = true
			n++
		}
	}
	// Pass 2: back-fill with legal events for context.
	for i, e := range doc.Events {
		if n >= maxDiagramEvents {
			break
		}
		if !e.HasViolation && !keep[i] {
			keep[i] = true
			n++
		}
	}
	sel := make([]TimelineEvent, 0, n)
	for i, e := range doc.Events {
		if keep[i] {
			sel = append(sel, e)
		}
	}
	return sel, true
}

// mermaidBody renders the participants and event arrows for the given
// (already-selected) event slice. We emit one participant per (patient,
// domain) pair so transfusion and ICU flows for the same patient sit on
// separate lifelines.
func mermaidBody(events []TimelineEvent) string {
	var b strings.Builder

	// Build ordered list of unique (patient, domain) pairs as they
	// appear in the events slice (preserves the timestamp ordering).
	type pkey struct {
		patient string
		domain  string
	}
	seen := map[pkey]bool{}
	order := []pkey{}
	for _, e := range events {
		k := pkey{e.PatientPH, e.Domain}
		if seen[k] {
			continue
		}
		seen[k] = true
		order = append(order, k)
	}

	// Render participant declarations.
	for _, p := range order {
		fmt.Fprintf(&b, "    participant %s as %s\n",
			participantID(p.patient, p.domain),
			html.EscapeString(participantLabel(p.patient, p.domain)),
		)
	}

	// Render event arrows. We use solid arrows for legal events and
	// dashed (-->>) for violation-tagged events, with the classDef
	// suffix `::: sN` to drive the colour.
	for _, e := range events {
		pid := participantID(e.PatientPH, e.Domain)
		label := fmt.Sprintf("%s @ %s · line %d",
			e.EventType,
			e.Timestamp.Format("01-02 15:04:05"),
			e.LineNo,
		)
		if e.HasViolation {
			fmt.Fprintf(&b, "    rect rgb(%s)\n", severityRGB(e.Severity))
			fmt.Fprintf(&b, "    %s-->>%s: %s %s\n",
				pid, pid,
				severityTag(e.ViolationKind, e.Severity),
				html.EscapeString(label),
			)
			b.WriteString("    end\n")
		} else {
			fmt.Fprintf(&b, "    %s->>%s: %s\n",
				pid, pid,
				html.EscapeString(label),
			)
		}
	}
	return b.String()
}

// mermaidFooter renders the violation summary block as Mermaid notes.
// We render one Note over each violating participant so the audit
// reader can scan the diagram top-to-bottom without losing context.
// Only violations attached to events actually drawn in the (possibly
// truncated) body are emitted, so the notes never dangle over a
// participant that has no lifeline on the page.
func mermaidFooter(doc *TimelineDocument, drawn map[eventKey]bool) string {
	var b strings.Builder
	for _, v := range doc.Violations {
		if drawn != nil {
			if !drawn[eventKey{v.PatientPH, v.Domain, v.EventIndex}] {
				continue
			}
		}
		pid := participantID(v.PatientPH, v.Domain)
		fmt.Fprintf(&b, "    Note over %s: %s — %s\n",
			pid,
			severityTag(v.Kind, v.Severity),
			html.EscapeString(v.Attribution),
		)
		// Emit the structured chain as sub-notes so each reasoning
		// step is independently auditable.
		for _, step := range v.Chain {
			fmt.Fprintf(&b, "    Note over %s: %s\n",
				pid,
				html.EscapeString(step),
			)
		}
	}
	return b.String()
}

// RenderMermaid returns the Mermaid source for the document. The
// output is meant to be embedded between `<div class="mermaid">…</div>`
// tags in the surrounding HTML. When the event count exceeds
// maxDiagramEvents the body is limited to a violation-first slice; the
// truncation is announced by the surrounding HTML banner (see
// RenderHTML) rather than inside the diagram, so the Mermaid source
// stays parse-clean (no undeclared-participant notes).
func RenderMermaid(doc *TimelineDocument) string {
	if doc == nil {
		return ""
	}
	sel, _ := selectDiagramEvents(doc)
	drawn := make(map[eventKey]bool, len(sel))
	for _, e := range sel {
		drawn[eventKey{e.PatientPH, e.Domain, e.LineNo}] = true
	}
	var b strings.Builder
	b.WriteString(mermaidHeader())
	b.WriteString(mermaidBody(sel))
	b.WriteString(mermaidFooter(doc, drawn))
	return b.String()
}

// violationSummary returns a small `<ul>` listing each violation
// kind with its severity, for the page header. Kept short because
// the Mermaid diagram itself carries the bulk of the audit detail.
func violationSummary(doc *TimelineDocument) string {
	var b strings.Builder
	b.WriteString("<ul class=\"violation-summary\">")
	// Group by kind for readability.
	counts := map[string]int{}
	maxSev := map[string]int{}
	for _, v := range doc.Violations {
		counts[v.Kind]++
		if v.Severity > maxSev[v.Kind] {
			maxSev[v.Kind] = v.Severity
		}
	}
	kinds := make([]string, 0, len(counts))
	for k := range counts {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		fmt.Fprintf(&b, "<li><span class=\"badge s%d\">s%d %s</span> × %d</li>",
			maxSev[k], maxSev[k], html.EscapeString(k), counts[k])
	}
	if len(kinds) == 0 {
		b.WriteString("<li class=\"clean\">无漏洞 · 事件流全部合法</li>")
	}
	b.WriteString("</ul>")
	return b.String()
}

// RenderHTML returns a self-contained HTML page embedding the Mermaid
// diagram and a violation summary. The Mermaid runtime is loaded
// from the official CDN; if the page is opened offline the diagram
// degrades gracefully (browsers display the raw source as a fallback).
//
// The page is intentionally dependency-light so it can be emailed as
// an attachment and opened on a hospital workstation with no
// Node, no Vite, no internet.
func RenderHTML(doc *TimelineDocument) string {
	if doc == nil {
		return "<!doctype html><meta charset=utf-8><title>empty</title>"
	}
	mermaid := RenderMermaid(doc)

	var b strings.Builder
	b.WriteString("<!doctype html>\n")
	b.WriteString("<html lang=\"zh-CN\">\n")
	b.WriteString("<head>\n")
	b.WriteString("<meta charset=\"utf-8\">\n")
	fmt.Fprintf(&b, "<title>fsm-warden 时序图 · %s</title>\n",
		html.EscapeString(doc.Source))
	b.WriteString("<style>\n")
	b.WriteString("body{font-family:system-ui,-apple-system,Segoe UI,sans-serif;margin:24px;color:#202124;background:#fafbfc;}\n")
	b.WriteString("h1{font-size:18px;margin:0 0 8px;}\n")
	b.WriteString(".meta{font-size:12px;color:#5f6368;margin-bottom:16px;}\n")
	b.WriteString(".violation-summary{display:flex;flex-wrap:wrap;gap:8px;padding:0;margin:0 0 16px;list-style:none;}\n")
	b.WriteString(".violation-summary li{font-size:12px;background:#fff;border:1px solid #dadce0;border-radius:4px;padding:4px 8px;}\n")
	b.WriteString(".violation-summary .clean{color:#188038;border-color:#188038;}\n")
	b.WriteString(".badge{display:inline-block;padding:0 6px;border-radius:3px;color:#fff;font-weight:600;margin-right:4px;}\n")
	b.WriteString(".badge.s0{background:#9aa0a6;}.badge.s1{background:#fbbc04;color:#202124;}.badge.s2{background:#f57c00;}.badge.s3{background:#d93025;}\n")
	b.WriteString(".mermaid{background:#fff;border:1px solid #dadce0;border-radius:4px;padding:16px;overflow-x:auto;}\n")
	b.WriteString(".truncate-note{font-size:12px;color:#8a5a00;background:#fff8e1;border:1px solid #fbbc04;border-radius:4px;padding:8px 12px;margin:0 0 12px;}\n")
	b.WriteString(".footer{margin-top:24px;font-size:11px;color:#5f6368;}\n")
	b.WriteString("</style>\n")
	b.WriteString("</head>\n")
	b.WriteString("<body>\n")
	fmt.Fprintf(&b, "<h1>fsm-warden 时序图</h1>\n")
	fmt.Fprintf(&b, "<div class=\"meta\">源 <code>%s</code> · 规则 <code>%s / %s</code> · 生成于 <code>%s</code> · 事件 %d 条 · 漏洞 %d 条</div>\n",
		html.EscapeString(doc.Source),
		html.EscapeString(doc.ProvinceID),
		html.EscapeString(doc.RuleVersion),
		doc.GeneratedAt.Format("2006-01-02 15:04:05 -0700"),
		len(doc.Events),
		len(doc.Violations),
	)
	b.WriteString(violationSummary(doc))
	if sel, truncated := selectDiagramEvents(doc); truncated {
		fmt.Fprintf(&b, "<div class=\"truncate-note\">⚠ 事件量较大：下图仅绘制 %d / %d 条事件（漏洞优先，保证可读与可渲染）；完整计数以上方汇总为准，全量数据见 <code>dist/timeline.json</code> 与 React Flow SPA。</div>\n",
			len(sel), len(doc.Events))
	}
	b.WriteString("<div class=\"mermaid\">\n")
	b.WriteString(mermaid)
	b.WriteString("\n</div>\n")
	b.WriteString("<div class=\"footer\">由 fsm-warden M5 时序图渲染器生成（Mermaid sequence diagram fallback）。主时序图为 React Flow SPA（web/dist/index.html）；本页不依赖 Node，可在离线/飞检现场打开。</div>\n")
	b.WriteString("<script src=\"https://cdn.jsdelivr.net/npm/mermaid@10/dist/mermaid.min.js\"></script>\n")
	b.WriteString("<script>mermaid.initialize({startOnLoad:true,securityLevel:'loose',theme:'default',maxTextSize:900000,maxEdges:5000});</script>\n")
	b.WriteString("</body>\n")
	b.WriteString("</html>\n")
	return b.String()
}

// SortEvents is exposed so the renderer entry point (cmd/fsm-warden
// render.go, task #13) can reuse it when merging pre-aggregation.
func SortEvents(events []TimelineEvent) {
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].PatientPH != events[j].PatientPH {
			return events[i].PatientPH < events[j].PatientPH
		}
		if events[i].Domain != events[j].Domain {
			return events[i].Domain < events[j].Domain
		}
		if !events[i].Timestamp.Equal(events[j].Timestamp) {
			return events[i].Timestamp.Before(events[j].Timestamp)
		}
		return events[i].LineNo < events[j].LineNo
	})
}