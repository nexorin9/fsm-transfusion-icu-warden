"""Pydantic 数据契约：与 Go 引擎 ``engine/internal/violation/violation.go``
的 ``Violation`` 结构字节级对齐（JSON-LD 友好）。

设计原则
========

- **JSON 字段名与 Go 一致**（snake_case），便于 Go 端 ``encoding/json``
  直接 unmarshal / marshal。
- **kind / severity 字段用枚举+整数**，与 Go 端 ``Kind`` 字符串 + ``Severity``
  整数完全对应。
- **attribution_chain 必填且非空**（template 渲染依赖它）；attribution
  自由文本可与 chain 重复（保留给 React Flow hover）。
- **template_context()** 暴露 jinja2 渲染所需的扁平字段；新增字段请
  同步在 ``engine/internal/violation/attribution.go`` 的归因链构造处
  写入，否则模板会因 StrictUndefined 报错。
"""

from __future__ import annotations

from typing import Any

from pydantic import BaseModel, ConfigDict, Field, field_validator


# ----------------------------------------------------------------------
# 枚举（与 Go 端 string 枚举一一对应）
# ----------------------------------------------------------------------

#: 5 类 + 1 类 hint（unknown_event），与 Go ``AllKinds`` 顺序一致
KIND_VALUES: tuple[str, ...] = (
    "premature",
    "out_of_order",
    "missing",
    "timestamp_drift",
    "data_blank",
    "unknown_event",
)

#: severity 0..3 整数（与 Go ``Severity`` 常量一致）
SEVERITY_VALUES: tuple[int, ...] = (0, 1, 2, 3)

#: domain 字符串（与 Go 端 ingest.Domain* 对齐）
DOMAIN_VALUES: tuple[str, ...] = ("transfusion", "icu")


# ----------------------------------------------------------------------
# 数据模型
# ----------------------------------------------------------------------


class ViolationRecord(BaseModel):
    """单条漏洞归因的 JSON-friendly 表达。

    字段命名严格与 Go ``violation.Violation`` 对齐；任何命名差异都会
    在 Go→JSON→Python round-trip 阶段被 React Flow 或 PDF 渲染层静默
    吃掉，因此改字段名必须三栈同步。
    """

    model_config = ConfigDict(
        extra="forbid",        # 拒绝未知字段：早失败比晚失败好
        str_strip_whitespace=True,
        validate_assignment=True,
    )

    kind: str = Field(..., description="五类+1 类枚举值")
    severity: int = Field(..., ge=0, le=3, description="0=提示 / 1=注意 / 2=重要 / 3=飞检重点")
    domain: str = Field(..., description="transfusion | icu")
    patient_placeholder: str = Field(..., description="脱敏占位 token，如 PT-DEMO-001")
    event_index: int = Field(..., description="1-based 事件索引；router-level 拒绝用 -1")
    event_type: str = Field(..., description="事件类型字面量；Finalize-time 缺失用 <<missing>>")
    current_state: str = Field(default="", description="FSM 当时状态；可空（如 data_blank 无状态）")
    expected_state: str = Field(default="", description="单期望状态；多期望见 expected_states")
    expected_states: list[str] = Field(
        default_factory=list, description="多期望状态集合（monitoring_loop 等）"
    )
    timestamp: str = Field(default="", description="事件 wall-clock；ISO8601 字符串")
    attribution: str = Field(..., min_length=1, description="自由文本归因（已 join chain）")
    attribution_chain: list[str] = Field(
        ..., min_length=1, description="结构化归因链；模板渲染的唯一真源"
    )
    rule_version: str = Field(..., description="规则文件 version 字段")
    province_id: str = Field(..., description="规则文件 province_id，如 DEFAULT / GD")

    @field_validator("kind")
    @classmethod
    def _check_kind(cls, v: str) -> str:
        if v not in KIND_VALUES:
            raise ValueError(f"kind must be one of {KIND_VALUES}, got {v!r}")
        return v

    @field_validator("domain")
    @classmethod
    def _check_domain(cls, v: str) -> str:
        if v not in DOMAIN_VALUES:
            raise ValueError(f"domain must be one of {DOMAIN_VALUES}, got {v!r}")
        return v

    @field_validator("attribution_chain")
    @classmethod
    def _check_chain_nonempty(cls, v: list[str]) -> list[str]:
        if not v:
            raise ValueError("attribution_chain must be a non-empty list")
        for i, line in enumerate(v):
            if not line or not line.strip():
                raise ValueError(f"attribution_chain[{i}] is empty")
        return v

    # ------------------------------------------------------------------
    # 给 jinja2 用的扁平字段
    # ------------------------------------------------------------------

    def template_context(self) -> dict[str, Any]:
        """模板渲染上下文。

        字段集合与 ``persona._TEMPLATES`` 保持一致；缺字段会被 jinja2
        StrictUndefined 报错，提示「模板与 record 不一致」。
        """
        return {
            "kind": self.kind,
            "domain": self.domain,
            "patient_placeholder": self.patient_placeholder,
            "event_index": self.event_index,
            "event_type": self.event_type,
            "current_state": self.current_state,
            "expected_state": self.expected_state,
            "expected_states": list(self.expected_states),
            "field": _derive_field(self),
            "rule_version": self.rule_version,
            "province_id": self.province_id,
        }


# ----------------------------------------------------------------------
# helpers
# ----------------------------------------------------------------------


def _derive_field(record: ViolationRecord) -> str:
    """从 violation 派生"关键字段名"占位。

    - data_blank：从 attribution_chain 末段提取"关键字段 X 缺失"中的 X
    - timestamp_drift：从 attribution_chain 末段提取"gap=Xs > Ys"中的 X
    - 其他 kind：返回空串（模板按需短路）
    """
    if record.kind == "data_blank":
        for line in record.attribution_chain:
            if "关键字段" in line and "缺失" in line:
                # 形如 "关键字段 operator_id_placeholder 缺失"
                parts = line.split("关键字段", 1)[-1].split("缺失", 1)[0].strip()
                if parts:
                    return parts
        return record.expected_state or "未指定字段"
    if record.kind == "timestamp_drift":
        for line in record.attribution_chain:
            if "gap=" in line or "时间锚" in line:
                # 形如 "相邻事件时间锚 gap=850s > 300s 超过规则阈值"
                anchor = line.split("时间锚", 1)[-1].split("超过", 1)[0].strip()
                if anchor:
                    return anchor
        return "gap=?s"
    return ""


__all__ = [
    "DOMAIN_VALUES",
    "KIND_VALUES",
    "SEVERITY_VALUES",
    "ViolationRecord",
]
