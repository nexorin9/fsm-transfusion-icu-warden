/**
 * HoverAttribution.tsx — Task #29 M5 时序图自定义 React Flow 节点
 *
 * 把 App.tsx 中的 TimelineNode 抽出来作为独立组件，便于:
 *   1. 单元测试（vitest + @testing-library/react 直接渲染组件）
 *   2. 复用（如果未来 M7 / M9 增加 drill-down 模式）
 *
 * 与 App.tsx 原 TimelineNode 的区别:
 *   - HoverText 字段（task #29 新增）从 data.hover_text 读取
 *   - 暴露 data-testid="timeline-node" + data-testid="timeline-node-tooltip"
 *     给单元测试做断言
 *   - 鼠标悬浮时若 hover_text 为空，回退到 "事件类型 @ 时间戳" 拼接
 */
import { Handle, Position, type NodeProps } from 'reactflow';

import {
  SEVERITY_COLOURS,
  SEVERITY_LABELS,
  VIOLATION_LABELS,
  asSeverity,
  asViolationKind,
} from './types';

/** 节点数据 payload 类型（与 App.tsx 同步）。 */
export interface TimelineNodeData {
  lineNo: number;
  eventType: string;
  timestamp: string;
  patientPlaceholder: string;
  domain: string;
  hasViolation: boolean;
  /** 归因文本（完整链的 first sentence） */
  attribution?: string;
  /** 归因链（结构化） */
  chain?: string[];
  /** kind（字符串） */
  violationKind?: string;
  /** severity 0..3 */
  severity: number;
  /** 当前 hover 状态 */
  hovered: boolean;
  /** Task #29: Go-side 预渲染的中文 tooltip 文本 */
  hoverText?: string;
}

/**
 * 自定义 React Flow 节点组件。
 *
 * 不使用 React Flow 内置的 default 节点（默认样式不支持按
 * severity 分级颜色），所以内联样式 + Handle 实现"每条 lifeline
 * 是垂直链"的视觉布局。
 */
export function TimelineNode({ data }: NodeProps<TimelineNodeData>) {
  const sev = asSeverity(data.severity);
  const colour = SEVERITY_COLOURS[sev];
  const kind = data.violationKind ? asViolationKind(data.violationKind) : null;

  // Task #29: 优先用 Go-side 预渲染的 hover_text；为空时回退到
  // attribution 或时间戳拼接。tooltip 始终存在（HTML title 属性）
  // —— 不依赖 React 的 onMouseEnter 状态，确保屏幕阅读器也能读出。
  const tooltip =
    data.hoverText && data.hoverText.length > 0
      ? data.hoverText
      : data.hasViolation
        ? `[s${sev} ${kind ?? 'unknown'}] ${data.attribution ?? ''}`
        : `${data.eventType} @ ${data.timestamp}`;

  return (
    <div
      className={`timeline-node${data.hasViolation ? ' has-violation' : ''}${data.hovered ? ' hovered' : ''}`}
      style={{
        background: data.hasViolation ? colour : '#ffffff',
        color: data.hasViolation && sev >= 2 ? '#ffffff' : '#202124',
        border: `2px solid ${data.hasViolation ? colour : '#dadce0'}`,
        borderRadius: 6,
        padding: '6px 10px',
        minWidth: 220,
        fontFamily:
          'system-ui, -apple-system, "PingFang SC", "Microsoft YaHei", sans-serif',
        fontSize: 12,
        lineHeight: 1.4,
        boxShadow: data.hovered
          ? '0 4px 12px rgba(0,0,0,0.18)'
          : '0 1px 2px rgba(0,0,0,0.08)',
      }}
      data-testid="timeline-node"
      data-has-violation={data.hasViolation ? 'true' : 'false'}
      data-severity={sev}
      title={tooltip}
    >
      <Handle type="target" position={Position.Top} style={{ opacity: 0 }} />
      <div
        style={{
          display: 'flex',
          justifyContent: 'space-between',
          alignItems: 'baseline',
          gap: 8,
        }}
      >
        <strong style={{ fontSize: 13 }}>{data.eventType}</strong>
        <span style={{ fontSize: 11, opacity: 0.75 }}>#{data.lineNo}</span>
      </div>
      <div style={{ marginTop: 2, opacity: 0.85 }}>{data.timestamp}</div>
      {data.hasViolation && kind ? (
        <div style={{ marginTop: 4, fontWeight: 600 }} data-testid="timeline-node-tooltip">
          [{SEVERITY_LABELS[sev]} · {VIOLATION_LABELS[kind]}]
        </div>
      ) : null}
      <Handle type="source" position={Position.Bottom} style={{ opacity: 0 }} />
    </div>
  );
}

export const nodeTypes = { timeline: TimelineNode };

export default TimelineNode;