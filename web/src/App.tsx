/**
 * App.tsx — M5 时序图可视化主页面（React Flow SPA）。
 *
 * 架构要点（避免常见的 React Flow 误区）：
 *
 *  1. 节点按 (patient_placeholder, domain) 分组——输血 / ICU 同患者
 *     分两条 lifeline，避免画到同一列上导致边交叉。
 *  2. 节点颜色按 violation severity 0–3 分级（灰 / 黄 / 橙 / 红）。
 *  3. 节点悬浮显示归因链 tooltip（任务 #29: tooltip 文本来自
 *     engine/internal/render/hover_data.go 预渲染的 hover_text）；
 *     点击事件展开右侧 violation panel（ViolationPanel 组件）。
 *  4. 边按 (patient_placeholder, domain, event_index) 顺序连接前后
 *     事件，形成时序链；不试图画状态机迁移图（那是 spec M5 的
 *     扩展要求，task #9 仅完成"按时间排序的事件流"）。
 *
 * 该 SPA 不依赖外部网络——React Flow 与 mermaid fallback HTML 都是
 * 静态资源。开发模式下 Vite 把 ../dist/timeline.json 暴露为
 * /timeline.json，构建后该 JSON 被打包到 dist/index.html 同级目录。
 *
 * Task #29 重构：
 *   - TimelineNode 抽到 HoverAttribution.tsx
 *   - ViolationPanel 抽到 ViolationPanel.tsx
 *   - TimelineNodeData.hover_text 字段从 dist/timeline.json 读入
 *     并传到 React Flow 节点上
 */
import { useCallback, useEffect, useMemo, useState } from 'react';
import ReactFlow, {
  Background,
  Controls,
  MarkerType,
  type Edge,
  type Node,
  type NodeMouseHandler,
} from 'reactflow';
import 'reactflow/dist/style.css';

import { fetchTimeline, TimelineLoadError } from './api';
import {
  asSeverity,
  SEVERITY_COLOURS,
  SEVERITY_LABELS,
  type TimelineDocument,
  type TimelineEvent,
} from './types';
import VisSummary from './VisSummary';
import {
  nodeTypes,
  type TimelineNodeData,
} from './HoverAttribution';
import { ViolationPanel } from './ViolationPanel';

/**
 * 计算 (patient, domain) 列内事件在 X 轴上的间距。
 *
 * 横向按时间戳排序，纵向按事件顺序累计。每个 lifeline 自上而下，
 * X 轴偏移固定（避免 X 轴跨度爆炸）。
 */
function buildGraph(doc: TimelineDocument): {
  nodes: Node<TimelineNodeData>[];
  edges: Edge[];
} {
  const lanes = new Map<string, TimelineEvent[]>();
  const laneOrder: string[] = [];

  for (const ev of doc.events) {
    const key = `${ev.patient_placeholder}|${ev.domain}`;
    let arr = lanes.get(key);
    if (!arr) {
      arr = [];
      lanes.set(key, arr);
      laneOrder.push(key);
    }
    arr.push(ev);
  }

  // Lane order: keep insertion order from the document so the first
  // patient appears leftmost. Patients in the same encounter but
  // different domains sit on adjacent lanes.
  const xGap = 280;
  const yGap = 64;
  const xStart = 40;
  const yStart = 40;

  const nodes: Node<TimelineNodeData>[] = [];
  const edges: Edge[] = [];
  const lastIndexByLane = new Map<string, number>();

  laneOrder.forEach((key, laneIdx) => {
    const [patient, domain] = key.split('|');
    const arr = lanes.get(key)!;
    arr.forEach((ev, idx) => {
      const id = `${key}|${ev.line_no}`;
      const severity = ev.has_violation && ev.severity !== undefined ? ev.severity : 0;
      const node: Node<TimelineNodeData> = {
        id,
        type: 'timeline',
        position: { x: xStart + laneIdx * xGap, y: yStart + idx * yGap },
        data: {
          lineNo: ev.line_no,
          eventType: ev.event_type,
          timestamp: ev.timestamp,
          patientPlaceholder: patient,
          domain,
          hasViolation: ev.has_violation,
          violationKind: ev.violation_kind,
          severity,
          attribution: undefined,
          chain: undefined,
          hovered: false,
          // Task #29: pass hover_text through to the node so the
          // tooltip can use the Go-side pre-rendered Chinese text.
          // Falls back to undefined → node component uses its own
          // generic formatter.
          hoverText: ev.hover_text,
        },
      };
      nodes.push(node);

      // Connect to previous event on the same lane.
      if (idx > 0) {
        const prevId = `${key}|${arr[idx - 1].line_no}`;
        const isViolation = ev.has_violation;
        edges.push({
          id: `${prevId}->${id}`,
          source: prevId,
          target: id,
          type: 'smoothstep',
          animated: isViolation,
          style: {
            stroke: isViolation ? SEVERITY_COLOURS[asSeverity(severity)] : '#dadce0',
            strokeWidth: isViolation ? 2 : 1,
          },
          markerEnd: {
            type: MarkerType.ArrowClosed,
            color: isViolation ? SEVERITY_COLOURS[asSeverity(severity)] : '#5f6368',
          },
        });
      }
      lastIndexByLane.set(key, ev.line_no);
    });
  });

  return { nodes, edges };
}

/** 顶部状态栏。 */
function Header({ doc }: { doc: TimelineDocument }) {
  const sevCounts = useMemo(() => {
    const counts: Record<number, number> = { 0: 0, 1: 0, 2: 0, 3: 0 };
    for (const v of doc.violations) {
      const s = asSeverity(v.severity);
      counts[s] = (counts[s] ?? 0) + 1;
    }
    return counts;
  }, [doc]);

  return (
    <header
      style={{
        padding: '12px 20px',
        background: '#ffffff',
        borderBottom: '1px solid #dadce0',
        fontFamily:
          'system-ui, -apple-system, "PingFang SC", "Microsoft YaHei", sans-serif',
      }}
    >
      <div
        style={{
          display: 'flex',
          alignItems: 'baseline',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: 12,
        }}
      >
        <div>
          <strong style={{ fontSize: 16, color: '#202124' }}>
            fsm-warden · 时序图
          </strong>
          <div style={{ fontSize: 12, color: '#5f6368', marginTop: 2 }}>
            源{' '}
            <code style={{ background: '#f1f3f4', padding: '0 4px' }}>
              {doc.source}
            </code>{' '}
            · 规则{' '}
            <code style={{ background: '#f1f3f4', padding: '0 4px' }}>
              {doc.province_id} / {doc.rule_version}
            </code>{' '}
            · 生成于 {doc.generated_at} · 事件 {doc.events.length} 条 · 漏洞{' '}
            {doc.violations.length} 条
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
          {([0, 1, 2, 3] as const).map((s) => (
            <span
              key={s}
              style={{
                fontSize: 11,
                padding: '2px 8px',
                borderRadius: 3,
                background: SEVERITY_COLOURS[s],
                color: s >= 2 ? '#ffffff' : '#202124',
                fontWeight: 600,
              }}
              data-testid={`severity-count-s${s}`}
            >
              s{s} {SEVERITY_LABELS[s]} · {sevCounts[s]}
            </span>
          ))}
        </div>
      </div>
    </header>
  );
}

/** 主应用组件。 */
export default function App() {
  const [doc, setDoc] = useState<TimelineDocument | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [selectedViolation, setSelectedViolation] = useState<null | import('./types').TimelineViolation>(null);
  const [hoveredNodeId, setHoveredNodeId] = useState<string | null>(null);

  useEffect(() => {
    fetchTimeline()
      .then((d) => {
        setDoc(d);
        setError(null);
      })
      .catch((err: unknown) => {
        const msg =
          err instanceof TimelineLoadError ? err.message : (err as Error).message;
        setError(msg);
      });
  }, []);

  const { nodes: initialNodes, edges } = useMemo(
    () => (doc ? buildGraph(doc) : { nodes: [], edges: [] }),
    [doc],
  );

  const nodes = useMemo<Node<TimelineNodeData>[]>(() => {
    return initialNodes.map((n) => ({
      ...n,
      data: { ...n.data, hovered: n.id === hoveredNodeId },
    }));
  }, [initialNodes, hoveredNodeId]);

  const onNodeClick: NodeMouseHandler = useCallback(
    (_event, node) => {
      if (!doc) return;
      // Find the violation (if any) attached to this event.
      const ev = doc.events.find(
        (e) =>
          `${e.patient_placeholder}|${e.domain}|${e.line_no}` === node.id,
      );
      if (!ev || !ev.has_violation) {
        setSelectedViolation(null);
        return;
      }
      const v = doc.violations.find(
        (vv) =>
          vv.event_index === ev.line_no &&
          vv.patient_placeholder === ev.patient_placeholder &&
          vv.domain === ev.domain,
      );
      setSelectedViolation(v ?? null);
    },
    [doc],
  );

  const onNodeMouseEnter: NodeMouseHandler = useCallback((_event, node) => {
    setHoveredNodeId(node.id);
  }, []);

  const onNodeMouseLeave: NodeMouseHandler = useCallback(() => {
    setHoveredNodeId(null);
  }, []);

  if (error) {
    return (
      <div
        style={{
          padding: 24,
          fontFamily:
            'system-ui, -apple-system, "PingFang SC", "Microsoft YaHei", sans-serif',
          color: '#d93025',
        }}
      >
        <h2>加载 timeline.json 失败</h2>
        <pre
          style={{
            background: '#fce8e6',
            padding: 12,
            borderRadius: 4,
            fontSize: 12,
          }}
        >
          {error}
        </pre>
        <p style={{ fontSize: 13, color: '#5f6368' }}>
          请先在工程根目录运行 <code>make render</code> 或{' '}
          <code>
            fsm-warden render --in &lt;jsonl&gt; --domain transfusion --out
            dist/timeline.json
          </code>{' '}
          生成 dist/timeline.json。
        </p>
      </div>
    );
  }

  if (!doc) {
    return (
      <div
        style={{
          padding: 24,
          fontFamily: 'system-ui, sans-serif',
          color: '#5f6368',
        }}
      >
        加载 dist/timeline.json …
      </div>
    );
  }

  return (
    <div
      style={{
        display: 'flex',
        flexDirection: 'column',
        height: '100vh',
        fontFamily:
          'system-ui, -apple-system, "PingFang SC", "Microsoft YaHei", sans-serif',
      }}
    >
      <Header doc={doc} />
      <div style={{ display: 'flex', flex: 1, minHeight: 0 }}>
        <main style={{ flex: 1, minWidth: 0, position: 'relative' }}>
          <ReactFlow
            nodes={nodes}
            edges={edges}
            nodeTypes={nodeTypes}
            onNodeClick={onNodeClick}
            onNodeMouseEnter={onNodeMouseEnter}
            onNodeMouseLeave={onNodeMouseLeave}
            fitView
            minZoom={0.1}
            maxZoom={2}
            proOptions={{ hideAttribution: true }}
          >
            <Background gap={24} color="#e8eaed" />
            <Controls showInteractive={false} />
          </ReactFlow>
        </main>
        <aside
          style={{
            width: 320,
            flexShrink: 0,
            borderLeft: '1px solid #dadce0',
            overflowY: 'auto',
            background: '#ffffff',
          }}
        >
          <VisSummary doc={doc} />
          <ViolationPanel
            violation={selectedViolation}
            onClose={() => setSelectedViolation(null)}
          />
        </aside>
      </div>
    </div>
  );
}