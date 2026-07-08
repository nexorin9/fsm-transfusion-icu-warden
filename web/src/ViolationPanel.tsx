/**
 * ViolationPanel.tsx — Task #29 M5 时序图右侧「漏洞详情」抽屉
 *
 * 把 App.tsx 中的内联 ViolationPanel 抽出来作为独立组件:
 *   - 便于单元测试（vitest 直接渲染组件并断言 fields）
 *   - 复用于未来 M7 省份 diff 报告 / M6 evidence 包详情页
 *
 * 当 violation 为 null 时显示空态提示「点击事件节点查看漏洞归因」。
 */
import {
  SEVERITY_COLOURS,
  SEVERITY_LABELS,
  VIOLATION_LABELS,
  asSeverity,
  asViolationKind,
  type TimelineViolation,
} from './types';

const panelStyle: React.CSSProperties = {
  padding: '16px 16px',
  fontFamily:
    'system-ui, -apple-system, "PingFang SC", "Microsoft YaHei", sans-serif',
};

const badgeStyle: React.CSSProperties = {
  display: 'inline-block',
  fontSize: 11,
  padding: '1px 6px',
  borderRadius: 3,
  color: '#ffffff',
  fontWeight: 600,
};

const dtStyle: React.CSSProperties = {
  color: '#5f6368',
  fontSize: 11,
  textTransform: 'uppercase',
  marginTop: 6,
};

const ddStyle: React.CSSProperties = {
  margin: 0,
  color: '#202124',
};

export interface ViolationPanelProps {
  /** 当前选中的漏洞；null = 空态 */
  violation: TimelineViolation | null;
  /** 关闭抽屉回调 */
  onClose: () => void;
}

/**
 * 右侧抽屉组件，展示选中 violation 的完整字段：severity / kind /
 * domain / current_state / event_type / timestamp / event_index /
 * attribution / structured chain。
 */
export function ViolationPanel({ violation, onClose }: ViolationPanelProps) {
  if (!violation) {
    return (
      <aside style={panelStyle} data-testid="violation-panel-empty">
        <div style={{ color: '#5f6368', fontSize: 13 }}>
          点击事件节点查看漏洞归因。悬浮节点可看到归因链 tooltip。
        </div>
      </aside>
    );
  }
  const kind = asViolationKind(violation.kind);
  const sev = asSeverity(violation.severity);

  return (
    <aside style={panelStyle} data-testid="violation-panel">
      <div
        style={{
          display: 'flex',
          justifyContent: 'space-between',
          alignItems: 'baseline',
        }}
      >
        <h3 style={{ margin: 0, fontSize: 14, color: '#202124' }}>
          漏洞详情
        </h3>
        <button
          type="button"
          onClick={onClose}
          style={{
            background: 'transparent',
            border: '1px solid #dadce0',
            borderRadius: 3,
            padding: '2px 8px',
            cursor: 'pointer',
            fontSize: 12,
          }}
          data-testid="violation-panel-close"
        >
          关闭
        </button>
      </div>
      <div style={{ marginTop: 8, display: 'flex', gap: 6, flexWrap: 'wrap' }}>
        <span
          style={{ ...badgeStyle, background: SEVERITY_COLOURS[sev] }}
          data-testid="violation-panel-severity"
        >
          s{sev} {SEVERITY_LABELS[sev]}
        </span>
        <span style={{ ...badgeStyle, background: '#1a73e8' }} data-testid="violation-panel-kind">
          {VIOLATION_LABELS[kind]}
        </span>
        <span style={{ ...badgeStyle, background: '#5f6368' }} data-testid="violation-panel-domain">
          {violation.domain}
        </span>
      </div>
      <dl style={{ marginTop: 12, fontSize: 12, lineHeight: 1.6 }}>
        <dt style={dtStyle}>当前状态</dt>
        <dd style={ddStyle}>{violation.current_state || '(未抵达)'}</dd>
        <dt style={dtStyle}>事件类型</dt>
        <dd style={ddStyle}>{violation.event_type}</dd>
        <dt style={dtStyle}>事件时间</dt>
        <dd style={ddStyle}>{violation.timestamp || '(无)'}</dd>
        <dt style={dtStyle}>事件行号</dt>
        <dd style={ddStyle}>#{violation.event_index}</dd>
        <dt style={dtStyle}>归因</dt>
        <dd style={ddStyle}>{violation.attribution}</dd>
        <dt style={dtStyle}>归因链</dt>
        <dd style={ddStyle}>
          {violation.chain.length === 0 ? (
            '(无)'
          ) : (
            <ol style={{ margin: 0, paddingLeft: 18 }} data-testid="violation-panel-chain">
              {violation.chain.map((step, i) => (
                <li key={i}>{step}</li>
              ))}
            </ol>
          )}
        </dd>
      </dl>
    </aside>
  );
}

export default ViolationPanel;