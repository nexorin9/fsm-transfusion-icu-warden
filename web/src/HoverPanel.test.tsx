/**
 * HoverPanel.test.tsx — Task #29 单元测试
 *
 * 覆盖 React Flow 自定义节点的 hover_text 渲染 + ViolationPanel
 * 抽屉的 click 行为，确保:
 *   1. 漏洞节点的 title 属性等于 Go-side 预渲染的 hover_text
 *   2. 合法节点在 hover_text 为空时回退到通用 tooltip
 *   3. ViolationPanel 在 violation=null 时显示空态
 *   4. ViolationPanel 收到 violation 后渲染完整字段（含 chain）
 *
 * 用 vitest + @testing-library/react + jsdom，不需要启动 Vite
 * 服务。ReactFlow 的 Handle/Position 组件在 jsdom 下能渲染为空 div，
 * 但不会参与断言。
 */
import { describe, expect, it } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { useState } from 'react';
import { ReactFlowProvider } from 'reactflow';

import { TimelineNode, type TimelineNodeData } from './HoverAttribution';
import { ViolationPanel } from './ViolationPanel';
import type { TimelineViolation } from './types';

/**
 * ReactFlow 的 Handle / Position 组件依赖 zustand provider（位于
 * ReactFlowProvider 内部）。我们只测 TimelineNode 渲染，但 Handle
 * 仍会被实例化，所以必须在外面包一层 Provider，否则会触发
 * "Seems like you have not used zustand provider as an ancestor"。
 */
function renderWithProvider(ui: React.ReactElement) {
  return render(<ReactFlowProvider>{ui}</ReactFlowProvider>);
}

/** 构造一个 React Flow NodeProps 等价的简化对象。 */
function makeNodeProps(data: TimelineNodeData) {
  return {
    id: 'test-node',
    type: 'timeline',
    data,
    position: { x: 0, y: 0 },
    // React Flow 的 NodeProps 字段；jsx 不会访问到 zIndex / dragHandle
    zIndex: 0,
    isConnectable: false,
    selected: false,
    dragging: false,
    xPos: 0,
    yPos: 0,
  } as unknown as Parameters<typeof TimelineNode>[0];
}

describe('HoverAttribution (TimelineNode) — task #29 hover_text 渲染', () => {
  it('violating 节点：title 属性使用 hover_text 字段（task #29）', () => {
    const data: TimelineNodeData = {
      lineNo: 7,
      eventType: 'blood_issued',
      timestamp: '2026-07-08T08:05:00Z',
      patientPlaceholder: '<P-EX-001>',
      domain: 'transfusion',
      hasViolation: true,
      violationKind: 'premature',
      severity: 2,
      attribution: '事件 blood_issued 不应早于到达',
      chain: ['事件 blood_issued 到达。', 'FSM 当时位于 precheck_done。'],
      hovered: false,
      // Task #29: Go-side 预渲染的中文 tooltip
      hoverText: '[s2 premature] 事件 blood_issued 到达',
    };
    renderWithProvider(<TimelineNode {...makeNodeProps(data)} />);
    const node = screen.getByTestId('timeline-node');
    expect(node).toBeInTheDocument();
    expect(node.getAttribute('title')).toBe('[s2 premature] 事件 blood_issued 到达');
    expect(node.getAttribute('data-has-violation')).toBe('true');
    expect(node.getAttribute('data-severity')).toBe('2');
  });

  it('legal 节点：hover_text 为空时回退到「事件类型 @ 时间戳」通用 tooltip', () => {
    const data: TimelineNodeData = {
      lineNo: 1,
      eventType: 'precheck',
      timestamp: '2026-07-08T08:00:00Z',
      patientPlaceholder: '<P-EX-001>',
      domain: 'transfusion',
      hasViolation: false,
      severity: 0,
      hovered: false,
      // hover_text 缺失（旧版 timeline.json 或 合成 fixture）
      hoverText: undefined,
    };
    renderWithProvider(<TimelineNode {...makeNodeProps(data)} />);
    const node = screen.getByTestId('timeline-node');
    expect(node.getAttribute('title')).toBe('precheck @ 2026-07-08T08:00:00Z');
    expect(node.getAttribute('data-has-violation')).toBe('false');
  });

  it('violating 节点：hover_text 缺失时回退到 attribution 字段', () => {
    const data: TimelineNodeData = {
      lineNo: 7,
      eventType: 'blood_issued',
      timestamp: '2026-07-08T08:05:00Z',
      patientPlaceholder: '<P-EX-001>',
      domain: 'transfusion',
      hasViolation: true,
      violationKind: 'out_of_order',
      severity: 2,
      attribution: '事件 blood_issued 错序',
      chain: ['a', 'b'],
      hovered: false,
      hoverText: undefined,
    };
    renderWithProvider(<TimelineNode {...makeNodeProps(data)} />);
    const node = screen.getByTestId('timeline-node');
    expect(node.getAttribute('title')).toBe('[s2 out_of_order] 事件 blood_issued 错序');
    // [严重度 · 类别] 标签也会渲染
    expect(screen.getByTestId('timeline-node-tooltip')).toHaveTextContent(/重要/);
  });

  it('hovered=true 时 box-shadow 升级（视觉反馈，不阻断行为）', () => {
    const data: TimelineNodeData = {
      lineNo: 1,
      eventType: 'precheck',
      timestamp: '2026-07-08T08:00:00Z',
      patientPlaceholder: '<P-EX-001>',
      domain: 'transfusion',
      hasViolation: false,
      severity: 0,
      hovered: true,
    };
    renderWithProvider(<TimelineNode {...makeNodeProps(data)} />);
    const node = screen.getByTestId('timeline-node');
    expect(node.className).toContain('hovered');
  });
});

describe('ViolationPanel — task #29 click 抽屉', () => {
  const sampleViolation: TimelineViolation = {
    kind: 'premature',
    severity: 2,
    domain: 'transfusion',
    patient_placeholder: '<P-EX-001>',
    event_index: 7,
    event_type: 'blood_issued',
    current_state: 'precheck_done',
    attribution: '事件 blood_issued 不应早于到达',
    chain: [
      '事件 blood_issued 到达。',
      'FSM 当时位于 precheck_done。',
      '流程上应在 crossmatch_done 之后。',
      '归因：超前（超前类）',
    ],
    timestamp: '2026-07-08T08:05:00Z',
  };

  it('violation=null 时显示空态提示', () => {
    render(<ViolationPanel violation={null} onClose={() => {}} />);
    const empty = screen.getByTestId('violation-panel-empty');
    expect(empty).toBeInTheDocument();
    expect(empty).toHaveTextContent(/点击事件节点查看漏洞归因/);
  });

  it('收到 violation 后渲染所有字段 + 关闭按钮', () => {
    render(<ViolationPanel violation={sampleViolation} onClose={() => {}} />);
    const panel = screen.getByTestId('violation-panel');
    expect(panel).toBeInTheDocument();
    expect(screen.getByTestId('violation-panel-severity')).toHaveTextContent(/s2/);
    expect(screen.getByTestId('violation-panel-kind')).toHaveTextContent(/超前/);
    expect(screen.getByTestId('violation-panel-domain')).toHaveTextContent('transfusion');
    // chain 列表 4 条
    const chainList = screen.getByTestId('violation-panel-chain');
    expect(chainList.querySelectorAll('li').length).toBe(4);
    // 字段值
    expect(panel).toHaveTextContent('precheck_done');
    expect(panel).toHaveTextContent('blood_issued');
    expect(panel).toHaveTextContent('#7');
  });

  it('点击「关闭」按钮触发 onClose 回调', () => {
    let closed = false;
    render(<ViolationPanel violation={sampleViolation} onClose={() => { closed = true; }} />);
    const btn = screen.getByTestId('violation-panel-close');
    fireEvent.click(btn);
    expect(closed).toBe(true);
  });

  it('chain 为空时不渲染 ol 列表', () => {
    const empty: TimelineViolation = { ...sampleViolation, chain: [] };
    render(<ViolationPanel violation={empty} onClose={() => {}} />);
    expect(screen.queryByTestId('violation-panel-chain')).toBeNull();
    expect(screen.getByTestId('violation-panel')).toHaveTextContent(/\(无\)/);
  });
});

describe('App.tsx integration — 选中节点 → ViolationPanel', () => {
  const integrationViolation: TimelineViolation = {
    kind: 'premature',
    severity: 2,
    domain: 'transfusion',
    patient_placeholder: '<P-EX-001>',
    event_index: 7,
    event_type: 'blood_issued',
    current_state: 'precheck_done',
    attribution: '事件 blood_issued 不应早于到达',
    chain: ['事件 blood_issued 到达。', 'FSM 当时位于 precheck_done。'],
    timestamp: '2026-07-08T08:05:00Z',
  };

  // 我们不在这里测整个 App.tsx（要 mock fetchTimeline + ReactFlow
  // 内部 layout，单元成本高）；只测「点击节点 → setState → drawer
  // 渲染 violation」这个最小闭环。
  it('父组件持有 selectedViolation state，click 子节点后 drawer 渲染', () => {
    function MiniApp() {
      const [v, setV] = useState<TimelineViolation | null>(null);
      return (
        <div>
          <button
            type="button"
            onClick={() => setV(integrationViolation)}
            data-testid="simulate-click"
          >
            simulate-click
          </button>
          <ViolationPanel violation={v} onClose={() => setV(null)} />
        </div>
      );
    }
    render(<MiniApp />);
    expect(screen.getByTestId('violation-panel-empty')).toBeInTheDocument();
    fireEvent.click(screen.getByTestId('simulate-click'));
    expect(screen.getByTestId('violation-panel')).toBeInTheDocument();
    expect(screen.getByTestId('violation-panel-severity')).toHaveTextContent(/s2/);
  });
});
