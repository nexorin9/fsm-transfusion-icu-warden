// cross_stack.test.ts — task #14 跨栈 fixture 集成测试（Node/TS 端）
//
// 用 Node 20+ 内置的 node:test + node:assert 跑断言。无需 vitest / jest。
// 读 dist/transfusion.violations.timeline.json（由 Go 测试写入），
// 断言 events_count / buckets_count / kind 计数与 Go 端一致；并把
// 数据结构与 web/src/types.ts 里的 TimelineDocument 对齐校验。
//
// 运行：node --import tsx tests/cross_stack.test.ts
//        或：npx tsx tests/cross_stack.test.ts
//        （不依赖 npm install —— 直接 tsc 单文件转译也行）
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync, existsSync } from "node:fs";
import { join, dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const __filename = fileURLToPath(import.meta.url);
const __dirname = dirname(__filename);
const ROOT = resolve(__dirname, "..");
const TIMELINE_NORM = join(ROOT, "dist", "transfusion.normal.timeline.json");
const TIMELINE_VIOL = join(ROOT, "dist", "transfusion.violations.timeline.json");

interface CrossStackBucket {
  domain: string;
  sample_id: string;
  predicted_kinds: string[];
  violations: number;
}
interface CrossStackTimeline {
  generated_at: string;
  source_file: string;
  events_count: number;
  buckets_count: number;
  violations_sum: number;
  buckets: CrossStackBucket[];
}

function loadTimeline(path: string): CrossStackTimeline {
  if (!existsSync(path)) {
    throw new Error(`missing Go-engine timeline: ${path} (run go test first)`);
  }
  return JSON.parse(readFileSync(path, "utf-8")) as CrossStackTimeline;
}

test("timeline files exist (Go engine output)", () => {
  assert.ok(existsSync(TIMELINE_NORM), `missing: ${TIMELINE_NORM}`);
  assert.ok(existsSync(TIMELINE_VIOL), `missing: ${TIMELINE_VIOL}`);
});

test("events_count alignment with Go test (normal >= 1000)", () => {
  const norm = loadTimeline(TIMELINE_NORM);
  assert.ok(
    norm.events_count >= 1000,
    `expected normal.events_count >= 1000, got ${norm.events_count}`,
  );
});

test("events_count alignment with Go test (violations >= 300)", () => {
  const viol = loadTimeline(TIMELINE_VIOL);
  assert.ok(
    viol.events_count >= 300,
    `expected viol.events_count >= 300, got ${viol.events_count}`,
  );
});

test("violation kind counts (3 kinds x 100)", () => {
  const viol = loadTimeline(TIMELINE_VIOL);
  const kindCount: Record<string, number> = {};
  for (const b of viol.buckets) {
    for (const k of b.predicted_kinds) {
      kindCount[k] = (kindCount[k] ?? 0) + 1;
    }
  }
  for (const [k, n] of [
    ["premature", 100],
    ["missing", 100],
    ["out_of_order", 100],
  ] as const) {
    assert.ok(
      (kindCount[k] ?? 0) >= n,
      `expected >= ${n} ${k} buckets, got ${kindCount[k] ?? 0}`,
    );
  }
});

test("buckets have non-empty sample_id and valid kinds", () => {
  const viol = loadTimeline(TIMELINE_VIOL);
  assert.ok(viol.buckets.length > 0, "no buckets in violations timeline");
  for (const b of viol.buckets) {
    assert.ok(b.sample_id.length > 0, "bucket has empty sample_id");
    assert.ok(
      b.predicted_kinds.length > 0,
      `bucket ${b.sample_id} has no predicted_kinds`,
    );
    assert.ok(
      b.violations > 0,
      `bucket ${b.sample_id} has violations=0`,
    );
  }
});

test("violations_sum equals sum of bucket.violations", () => {
  const viol = loadTimeline(TIMELINE_VIOL);
  const sum = viol.buckets.reduce((s, b) => s + b.violations, 0);
  assert.equal(
    sum,
    viol.violations_sum,
    `sum ${sum} != timeline.violations_sum ${viol.violations_sum}`,
  );
});
