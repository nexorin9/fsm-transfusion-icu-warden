/**
 * types.ts — canonical TypeScript mirrors of the Go engine's
 * TimelineDocument contract (see engine/internal/render/mermaid.go).
 *
 * These types are the *only* place where field names from the Go side
 * should appear in the SPA. Keeping them in one file makes audit
 * cross-stack alignment tractable: any drift between Go and TS shows
 * up immediately as a TypeScript error.
 */

// TimelineDocument is the top-level shape served at dist/timeline.json.
export interface TimelineDocument {
  generated_at: string;
  source: string;
  rule_version: string;
  province_id: string;
  events: TimelineEvent[];
  violations: TimelineViolation[];
  /** M3 visual summary block (task #24) — optional for back-compat with older timeline.json files. */
  visual_summary?: VisualSummary;
}

// TimelineEvent mirrors engine/internal/render.TimelineEvent.
export interface TimelineEvent {
  domain: string;
  patient_placeholder: string;
  event_type: string;
  timestamp: string;
  operator_id_placeholder?: string;
  device_id_placeholder?: string;
  encounter_id?: string;
  line_no: number;
  has_violation: boolean;
  violation_kind?: string;
  severity?: number;
  /**
   * Pre-formatted Chinese tooltip text (task #29). Generated
   * Go-side by engine/internal/render/hover_data.go so every
   * downstream consumer (web SPA, Mermaid fallback, JSON-LD
   * evidence pack) gets the same string. For violating events:
   * "[sN kind] <first sentence of attribution chain>". For
   * legal events: "<event_type> · 流程位于 (未抵达) · <domain>".
   */
  hover_text?: string;
}

// TimelineViolation mirrors engine/internal/render.TimelineViolation.
export interface TimelineViolation {
  kind: ViolationKind;
  severity: Severity;
  domain: string;
  patient_placeholder: string;
  event_index: number;
  event_type: string;
  current_state: string;
  attribution: string;
  chain: string[];
  timestamp: string;
}

// ViolationKind is the five-class (plus unknown_event) taxonomy from
// engine/internal/violation.Kind. Adding a new kind on the Go side
// requires updating this union.
export type ViolationKind =
  | 'premature'
  | 'out_of_order'
  | 'missing'
  | 'timestamp_drift'
  | 'data_blank'
  | 'unknown_event';

// Severity is the 0..3 scale. Integer is preserved as a string union
// so the legend / colour helpers stay exhaustive.
export type Severity = 0 | 1 | 2 | 3;

/** Every severity bucket gets a fixed colour and CSS class. */
export const SEVERITY_COLOURS: Record<Severity, string> = {
  0: '#9aa0a6', // hint — grey
  1: '#fbbc04', // notice — amber
  2: '#f57c00', // important — orange
  3: '#d93025', // flying — red
};

/** Chinese label for each violation kind. */
export const VIOLATION_LABELS: Record<ViolationKind, string> = {
  premature: '超前',
  out_of_order: '错序',
  missing: '缺失',
  timestamp_drift: '时间漂移',
  data_blank: '数据空白',
  unknown_event: '未识别事件',
};

/** Chinese label for each severity bucket. */
export const SEVERITY_LABELS: Record<Severity, string> = {
  0: '提示',
  1: '注意',
  2: '重要',
  3: '飞检重点',
};

/**
 * Narrow a possibly-undefined string into a known ViolationKind.
 * Unknown kinds default to 'unknown_event' so the UI never has to
 * branch on a missing taxonomy entry.
 */
export function asViolationKind(s: string | undefined): ViolationKind {
  if (s === undefined) return 'unknown_event';
  const set: ReadonlySet<ViolationKind> = new Set<ViolationKind>([
    'premature',
    'out_of_order',
    'missing',
    'timestamp_drift',
    'data_blank',
    'unknown_event',
  ]);
  if (set.has(s as ViolationKind)) {
    return s as ViolationKind;
  }
  return 'unknown_event';
}

/**
 * Clamp an arbitrary number into the Severity union.
 * Anything outside 0..3 is rounded and clamped.
 */
export function asSeverity(n: number | undefined): Severity {
  if (n === undefined || Number.isNaN(n)) return 0;
  if (n <= 0) return 0;
  if (n >= 3) return 3;
  return Math.round(n) as Severity;
}

// ─────────────────────────────────────────────────────────────────────
// M3 Visual Summary (task #24)
// ─────────────────────────────────────────────────────────────────────

/**
 * Mirrors engine/internal/violation.VisualSummary. Field names are
 * pinned to the JSON wire contract; renaming any here requires a
 * matching change in engine/internal/violation/visual_summary.go.
 *
 * The summary block is computed Go-side and embedded in
 * dist/timeline.json. The React Flow right-side panel renders it
 * directly (pure SVG bar chart, no external chart library).
 */
export interface VisualSummary {
  total_violations: number;
  /** One entry per ViolationKind, zero-filled if absent. */
  kind_counts: Partial<Record<ViolationKind, number>>;
  /** Always four keys {0, 1, 2, 3}, zero-filled if absent. */
  severity_counts: Record<Severity, number>;
  /** transfusion / icu entries; absent for router-level rejections. */
  domain_counts: Record<string, number>;
  /** Pre-formatted Chinese one-liner. Empty-state: "无漏洞，事件流全部合法". */
  headline: string;
  /** Most-frequent ViolationKind, "" if no violations. */
  top_kind?: ViolationKind | '';
  top_kind_count: number;
}

/**
 * Defensive fallback: when an older dist/timeline.json lacks the
 * visual_summary block, re-aggregate from the violations list. This
 * keeps older artefacts (pre-task #24) usable in the new UI.
 */
export function computeVisualSummary(
  violations: TimelineViolation[],
): VisualSummary {
  const kind_counts: Partial<Record<ViolationKind, number>> = {
    premature: 0,
    out_of_order: 0,
    missing: 0,
    timestamp_drift: 0,
    data_blank: 0,
    unknown_event: 0,
  };
  const severity_counts: Record<Severity, number> = { 0: 0, 1: 0, 2: 0, 3: 0 };
  const domain_counts: Record<string, number> = {};

  let topKind: ViolationKind | '' = '';
  let topKindCount = 0;

  for (const v of violations) {
    const k = asViolationKind(v.kind);
    kind_counts[k] = (kind_counts[k] ?? 0) + 1;
    severity_counts[asSeverity(v.severity)] += 1;
    if (v.domain) domain_counts[v.domain] = (domain_counts[v.domain] ?? 0) + 1;

    const cur = kind_counts[k] ?? 0;
    if (cur > topKindCount) {
      topKind = k;
      topKindCount = cur;
    }
  }

  let headline: string;
  if (violations.length === 0) {
    headline = '无漏洞，事件流全部合法';
  } else {
    const flying = severity_counts[3];
    headline = `共 ${violations.length} 条漏洞：${kind_counts.premature ?? 0} 超前 / ${kind_counts.out_of_order ?? 0} 错序 / ${kind_counts.missing ?? 0} 缺失 / ${kind_counts.timestamp_drift ?? 0} 时间漂移 / ${kind_counts.data_blank ?? 0} 数据空白；飞检重点 ${flying} 条`;
  }

  return {
    total_violations: violations.length,
    kind_counts,
    severity_counts,
    domain_counts,
    headline,
    top_kind: topKind,
    top_kind_count: topKindCount,
  };
}

/**
 * Pick the visual_summary block to render: prefer the embedded one
 * (newer timeline.json), fall back to re-aggregation (older ones).
 */
export function getVisualSummary(doc: TimelineDocument): VisualSummary {
  if (doc.visual_summary) return doc.visual_summary;
  return computeVisualSummary(doc.violations);
}