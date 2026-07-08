/**
 * api.ts — fetch the Go engine's dist/timeline.json into the SPA.
 *
 * The SPA has no backend of its own; it consumes the JSON file that
 * the Go engine's `fsm-warden render` subcommand produces. In dev
 * mode Vite serves whatever file the engine just wrote; in build
 * mode the same file is shipped alongside dist/index.html.
 *
 * Failure handling is intentionally explicit: any non-2xx response or
 * JSON-parse failure surfaces as `TimelineLoadError`, never as a
 * silently-empty timeline. The error message is preserved verbatim so
 * the React error boundary can show it without losing the original
 * HTTP status / parse reason.
 */
import type { TimelineDocument } from './types';

export class TimelineLoadError extends Error {
  readonly status?: number;
  override readonly cause?: unknown;
  constructor(message: string, opts: { status?: number; cause?: unknown } = {}) {
    super(message);
    this.name = 'TimelineLoadError';
    this.status = opts.status;
    this.cause = opts.cause;
  }
}

/**
 * Fetch the canonical timeline document.
 *
 * `url` defaults to `/timeline.json` (Vite serves the file from
 * publicDir which is set to ../dist in vite.config.ts). Tests can
 * override the URL to inject a fixture.
 */
export async function fetchTimeline(url = '/timeline.json'): Promise<TimelineDocument> {
  let response: Response;
  try {
    response = await fetch(url, { cache: 'no-cache' });
  } catch (err) {
    throw new TimelineLoadError(`无法请求 ${url}: ${(err as Error).message}`, {
      cause: err,
    });
  }
  if (!response.ok) {
    throw new TimelineLoadError(
      `请求 ${url} 返回 HTTP ${response.status} ${response.statusText}`,
      { status: response.status },
    );
  }
  const text = await response.text();
  if (!text.trim()) {
    throw new TimelineLoadError(`${url} 内容为空，请先运行 fsm-warden render`);
  }
  try {
    const doc = JSON.parse(text) as TimelineDocument;
    validateTimeline(doc);
    return doc;
  } catch (err) {
    if (err instanceof TimelineLoadError) throw err;
    throw new TimelineLoadError(`${url} 不是合法的 TimelineDocument: ${(err as Error).message}`, {
      cause: err,
    });
  }
}

/**
 * Lightweight runtime validation. We do not pull in zod / ajv for this
 * because the contract is tiny (5 top-level fields, 2 collection
 * types). The validation is defensive, not authoritative — the Go
 * side is the schema-of-record; this guards against future drift
 * showing up as opaque UI breakage.
 */
export function validateTimeline(doc: unknown): asserts doc is TimelineDocument {
  if (typeof doc !== 'object' || doc === null) {
    throw new TimelineLoadError('TimelineDocument 必须是对象');
  }
  const o = doc as Record<string, unknown>;
  for (const field of ['generated_at', 'source', 'rule_version', 'province_id']) {
    if (typeof o[field] !== 'string') {
      throw new TimelineLoadError(`TimelineDocument.${field} 必须是 string`);
    }
  }
  if (!Array.isArray(o.events)) {
    throw new TimelineLoadError('TimelineDocument.events 必须是数组');
  }
  if (!Array.isArray(o.violations)) {
    throw new TimelineLoadError('TimelineDocument.violations 必须是数组');
  }
  for (let i = 0; i < o.events.length; i++) {
    const ev = o.events[i] as Record<string, unknown>;
    for (const field of ['domain', 'patient_placeholder', 'event_type', 'timestamp', 'line_no', 'has_violation']) {
      if (!(field in ev)) {
        throw new TimelineLoadError(`events[${i}] 缺少字段 ${field}`);
      }
    }
    // hover_text is optional (task #29) — older timeline.json files
    // written before task #29 are still valid; the SPA renders a
    // plain timestamp fallback for those events.
    if (ev.hover_text !== undefined && typeof ev.hover_text !== 'string') {
      throw new TimelineLoadError(`events[${i}].hover_text 必须是 string 或省略`);
    }
  }
  for (let i = 0; i < o.violations.length; i++) {
    const v = o.violations[i] as Record<string, unknown>;
    for (const field of ['kind', 'severity', 'domain', 'patient_placeholder', 'event_index', 'attribution']) {
      if (!(field in v)) {
        throw new TimelineLoadError(`violations[${i}] 缺少字段 ${field}`);
      }
    }
  }
}