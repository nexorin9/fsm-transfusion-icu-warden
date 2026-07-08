/**
 * VisSummary.tsx — M5 时序图右侧「严重度分布 + 漏洞分类」面板
 * (task #24: M3 归因链视觉对齐 + 严重度分布统计).
 *
 * 纯 SVG 自绘条形图 + 中文标签 — 不依赖 echarts / recharts /
 * d3,避免给医院 IT 部署增加打包体积;同时保证在离线/内网
 * 环境(飞检现场常见)可直接打开 web/dist/index.html。
 *
 * 数据来源:优先用 Go 引擎写入 dist/timeline.json.visual_summary;
 * 若旧版 timeline.json 缺该字段则由 getVisualSummary() 在前端
 * 重算 (defence in depth,见 types.ts computeVisualSummary)。
 *
 * 设计原则:
 *  - 严重度条形图: 4 条固定条(0 提示 / 1 注意 / 2 重要 / 3 飞检重点),
 *    颜色与 App.tsx Header 中的 SEVERITY_COLOURS 保持一致。
 *  - 漏洞分类列表: 5 主类(premature / out_of_order / missing /
 *    timestamp_drift / data_blank)+ 1 提示类(unknown_event);
 *    计数从 summary.kind_counts 取,数值 0 也照常显示,便于审计
 *    读者一眼看到「无 missing 类」的事实。
 *  - 总览(headline): 一行中文,直接渲染 summary.headline 字段。
 *  - 主问题(top_kind): 单行 badge,显示 "主要问题: 缺失 (5)"。
 */
import { useMemo } from 'react';

import {
  SEVERITY_COLOURS,
  SEVERITY_LABELS,
  VIOLATION_LABELS,
  asSeverity,
  asViolationKind,
  type Severity,
  type TimelineDocument,
  type ViolationKind,
  type VisualSummary,
  getVisualSummary,
} from './types';

/**
 * SVG 几何常量。固定值便于在不同屏幕宽度下保持可读性。
 * 4 条严重度条 + 5+1 行漏洞分类 + 顶部 headline —— 总高约 320px。
 */
const BAR_HEIGHT = 22;
const BAR_GAP = 10;
const BAR_LABEL_WIDTH = 76;
const BAR_COUNT_WIDTH = 44;
const BAR_TRACK_WIDTH = 160;
const BAR_TRACK_HEIGHT = 14;

const SEVERITY_ORDER: Severity[] = [0, 1, 2, 3];

/**
 * 取整数字符串,负数或 NaN 视为 0。
 * 防止 dist/timeline.json 中被外部工具改坏后让条形图变 NaN 宽度。
 */
function safeCount(n: number | undefined): number {
  if (n === undefined || Number.isNaN(n)) return 0;
  if (n < 0) return 0;
  return Math.floor(n);
}

/**
 * 严重度 0..3 条形图。
 *
 * 每个 bucket 一条横向条:左侧中文标签 + 中间色条(长度 ∝ count)
 * + 右侧整数计数。条长 = (count / maxCount) * BAR_TRACK_WIDTH,
 * 当所有 bucket 都是 0 时退化为 4 条等长细线(空态友好)。
 */
function SeverityBars({ summary }: { summary: VisualSummary }) {
  const counts = SEVERITY_ORDER.map((s) => safeCount(summary.severity_counts[s]));
  const max = Math.max(1, ...counts); // 避免除零

  return (
    <svg
      width={BAR_LABEL_WIDTH + BAR_TRACK_WIDTH + BAR_COUNT_WIDTH}
      height={(BAR_HEIGHT + BAR_GAP) * SEVERITY_ORDER.length}
      role="img"
      aria-label="漏洞严重度分布柱状图"
    >
      <title>严重度 0–3 分布</title>
      {SEVERITY_ORDER.map((s, i) => {
        const y = i * (BAR_HEIGHT + BAR_GAP);
        const count = counts[i];
        const fillWidth = Math.max(2, (count / max) * BAR_TRACK_WIDTH);
        const colour = SEVERITY_COLOURS[s];
        return (
          <g key={s} transform={`translate(0, ${y})`}>
            <text
              x={0}
              y={BAR_HEIGHT - 8}
              fontSize={12}
              fill="#202124"
              fontFamily="system-ui, -apple-system, 'PingFang SC', 'Microsoft YaHei', sans-serif"
            >
              s{s} {SEVERITY_LABELS[s]}
            </text>
            <rect
              x={BAR_LABEL_WIDTH}
              y={(BAR_HEIGHT - BAR_TRACK_HEIGHT) / 2}
              width={BAR_TRACK_WIDTH}
              height={BAR_TRACK_HEIGHT}
              fill="#f1f3f4"
              stroke="#dadce0"
              strokeWidth={1}
              rx={2}
            />
            <rect
              x={BAR_LABEL_WIDTH}
              y={(BAR_HEIGHT - BAR_TRACK_HEIGHT) / 2}
              width={fillWidth}
              height={BAR_TRACK_HEIGHT}
              fill={colour}
              rx={2}
              data-testid={`severity-bar-s${s}`}
            />
            <text
              x={BAR_LABEL_WIDTH + BAR_TRACK_WIDTH + 6}
              y={BAR_HEIGHT - 8}
              fontSize={12}
              fill="#202124"
              fontWeight={600}
              fontFamily="system-ui, -apple-system, 'PingFang SC', 'Microsoft YaHei', sans-serif"
            >
              {count}
            </text>
          </g>
        );
      })}
    </svg>
  );
}

/**
 * 5 主类 + 1 提示类漏洞计数列表。
 *
 * 每行一种 kind + 中文标签 + 整数 count。颜色编码: severity 2+
 * 的 kind 整行加粗(missing / premature / out_of_order 是飞检重
 * 点);severity 1 的细体;severity 0 (unknown_event) 灰色斜体。
 */
function KindList({ summary }: { summary: VisualSummary }) {
  const order: ViolationKind[] = [
    'premature',
    'out_of_order',
    'missing',
    'timestamp_drift',
    'data_blank',
    'unknown_event',
  ];
  // Default severity used only for the row's visual weight — the
  // summary.severity_counts field gives the precise distribution.
  const defaultSeverity: Record<ViolationKind, Severity> = {
    premature: 2,
    out_of_order: 2,
    missing: 3,
    timestamp_drift: 1,
    data_blank: 1,
    unknown_event: 0,
  };

  return (
    <div
      style={{
        display: 'flex',
        flexDirection: 'column',
        gap: 2,
        fontFamily: "system-ui, -apple-system, 'PingFang SC', 'Microsoft YaHei', sans-serif",
        fontSize: 12,
      }}
    >
      {order.map((k) => {
        const count = safeCount(summary.kind_counts[k]);
        const sev = defaultSeverity[k];
        const isHeavy = sev >= 2 && count > 0;
        const isHint = sev === 0;
        return (
          <div
            key={k}
            style={{
              display: 'flex',
              justifyContent: 'space-between',
              alignItems: 'baseline',
              padding: '4px 6px',
              borderRadius: 3,
              background: count > 0 ? '#ffffff' : 'transparent',
              border: count > 0 ? '1px solid #f1f3f4' : '1px solid transparent',
            }}
            data-testid={`kind-row-${k}`}
          >
            <span
              style={{
                color: isHint ? '#5f6368' : '#202124',
                fontWeight: isHeavy ? 600 : 400,
                fontStyle: isHint ? 'italic' : 'normal',
              }}
            >
              <span
                style={{
                  display: 'inline-block',
                  width: 10,
                  height: 10,
                  borderRadius: 2,
                  background: SEVERITY_COLOURS[asSeverity(sev)],
                  marginRight: 6,
                  verticalAlign: 'middle',
                }}
                aria-hidden="true"
              />
              {VIOLATION_LABELS[asViolationKind(k)]}
            </span>
            <span
              style={{
                color: count === 0 ? '#9aa0a6' : '#202124',
                fontWeight: count > 0 ? 600 : 400,
                fontVariantNumeric: 'tabular-nums',
              }}
            >
              {count}
            </span>
          </div>
        );
      })}
    </div>
  );
}

/**
 * 主组件:VisSummary panel。结构:
 *   1. 顶部 headline(总览) —— 大字 + 灰底
 *   2. top_kind badge(主要问题) —— 单行
 *   3. 严重度 0–3 条形图 —— 4 条
 *   4. 5 类漏洞分类计数 —— 列表
 *   5. 跨域计数 —— 单行(transfusion N / icu M)
 *
 * 宽度 320px 与 App.tsx 中 ViolationPanel 一致,便于右侧栏一致
 * 布局;如未来调整 ViolationPanel 宽度,这里也跟着改。
 */
export function VisSummary({ doc }: { doc: TimelineDocument }) {
  const summary = useMemo(() => getVisualSummary(doc), [doc]);

  return (
    <section
      style={{
        padding: '12px 16px',
        borderBottom: '1px solid #dadce0',
        background: '#fafbfc',
        fontFamily: "system-ui, -apple-system, 'PingFang SC', 'Microsoft YaHei', sans-serif",
      }}
      data-testid="vis-summary-panel"
    >
      <h3
        style={{
          margin: '0 0 8px',
          fontSize: 13,
          color: '#202124',
          letterSpacing: 0.2,
        }}
      >
        漏洞汇总
      </h3>

      {/* 1. 总览 (headline) */}
      <div
        style={{
          padding: '8px 10px',
          background: '#ffffff',
          border: '1px solid #dadce0',
          borderRadius: 4,
          fontSize: 12,
          color: summary.total_violations === 0 ? '#188038' : '#202124',
          lineHeight: 1.5,
        }}
        data-testid="vis-summary-headline"
      >
        {summary.headline}
      </div>

      {/* 2. 主要问题 (top_kind) */}
      {summary.top_kind ? (
        <div
          style={{
            marginTop: 8,
            display: 'flex',
            alignItems: 'center',
            gap: 6,
            fontSize: 12,
          }}
          data-testid="vis-summary-top-kind"
        >
          <span style={{ color: '#5f6368' }}>主要问题:</span>
          <span
            style={{
              padding: '2px 8px',
              borderRadius: 3,
              background: SEVERITY_COLOURS[asSeverity(3)],
              color: '#ffffff',
              fontWeight: 600,
            }}
          >
            {VIOLATION_LABELS[asViolationKind(summary.top_kind)]}
          </span>
          <span style={{ color: '#202124', fontWeight: 600 }}>× {summary.top_kind_count}</span>
        </div>
      ) : null}

      {/* 3. 严重度 0–3 条形图 */}
      <div style={{ marginTop: 12 }}>
        <div
          style={{
            fontSize: 11,
            color: '#5f6368',
            marginBottom: 4,
            textTransform: 'uppercase',
            letterSpacing: 0.5,
          }}
        >
          严重度分布
        </div>
        <SeverityBars summary={summary} />
      </div>

      {/* 4. 5 类漏洞分类计数 */}
      <div style={{ marginTop: 12 }}>
        <div
          style={{
            fontSize: 11,
            color: '#5f6368',
            marginBottom: 4,
            textTransform: 'uppercase',
            letterSpacing: 0.5,
          }}
        >
          漏洞分类
        </div>
        <KindList summary={summary} />
      </div>

      {/* 5. 跨域计数 */}
      {Object.keys(summary.domain_counts).length > 0 ? (
        <div
          style={{
            marginTop: 12,
            fontSize: 11,
            color: '#5f6368',
            display: 'flex',
            gap: 8,
            flexWrap: 'wrap',
          }}
          data-testid="vis-summary-domain-counts"
        >
          {Object.entries(summary.domain_counts).map(([domain, n]) => (
            <span
              key={domain}
              style={{
                padding: '2px 8px',
                background: '#ffffff',
                border: '1px solid #dadce0',
                borderRadius: 3,
                fontWeight: 600,
                color: '#202124',
              }}
            >
              {domain} × {safeCount(n)}
            </span>
          ))}
        </div>
      ) : null}
    </section>
  );
}

export default VisSummary;