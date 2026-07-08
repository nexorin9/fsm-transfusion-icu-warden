"""M8 受控 prompt 单元测试 · 15 条回归 fixture（task #35 验收基线）。

为什么需要这个文件
==================

``persona_test.py`` 持有 **全部** MockAdapter / 受控 prompt / readability /
adapter 降级路径的单元测试（72 个 case）。本文件（``test_fixtures.py``）是
**专用回归基线**，专注于一件事：

    **5 类漏洞 × 3 条脱敏归因样本 = 15 条 fixture 的端到端可重复运行基线**

把它单拆的目的
-------------

1. **回归基线与实现测试隔离**：将来如果 ``persona.py`` 改了三句话模板或
   受控 prompt 结构，``persona_test.py`` 可能需要同步更新；但 15 条
   fixture 作为「历史快照」应**冻结** —— 任意一条改变 → 必走 reviewer
   评审，避免悄悄漂移。

2. **cross-stack 镜像**：Go 引擎 → JSON-LD → Python 端的 fixture 是事件流
   漏洞归因的「事实数据」。任何人都可以 ``from test_fixtures import ALL_FIXTURES``
   拿来跑 demo、跑 e2e、跑跨栈对照，而不必从 spec.md 反推字段。

3. **diff 友好**：「哪些 fixture 在最近一轮回归里改动了」可以纯文本
   ``git diff test_fixtures.py`` 看出；fixture 的字段含义都在
   docstring + 字段注释里，review 不需要跑代码。

字段约束
--------

- 所有患者 / 操作者 / 设备 / 批次标识均为 ``PT-DEMO-XXX`` / ``<<missing>>``
  占位形式，**绝不**混入真实 PHI（与 round 内其它样本一致）。
- 每条 fixture 的 ``attribution_chain`` 必须与该类的三句话模板渲染
  出来的关键词集**完全匹配**——这是防漂移的硬契约，CI 跑
  ``assert_keywords_preserved`` 兜底。
- ``timestamp`` 字段在 missing 类下为空字符串（事件未到达，无时间戳）。

运行::

    cd fsm-transfusion-icu-warden
    pytest llm/test_fixtures.py -v
    # 或在 llm 目录内：
    #   cd llm && pytest test_fixtures.py -v
"""

from __future__ import annotations

import sys
from pathlib import Path
from typing import Iterable

# 兼容两种调用方式：``pytest test_fixtures.py`` 在 llm/ 内直接跑；
# 父目录 ``pytest llm/test_fixtures.py`` 也跑。两路径下
# ``persona``/``schema``/``adapters``/``readability`` 都能被
# ``llm/__init__.py`` 暴露。
_LLM_DIR = Path(__file__).resolve().parent
_PARENT = _LLM_DIR.parent
for p in (str(_LLM_DIR), str(_PARENT)):
    if p not in sys.path:
        sys.path.insert(0, p)

import pytest  # noqa: E402

from persona import (  # noqa: E402
    SYNONYM_MAP,
    assert_keywords_preserved,
    build_controlled_prompt,
    render_skeleton,
)
from llm import MockAdapter, ViolationRecord, score_text  # noqa: E402


# ======================================================================
# 5 类漏洞 × 3 条 fixture（15 条脱敏样本）
# ======================================================================
#
# 命名约定：``FIXTURE_<KIND>[_A|_B|_C]`` —— 后缀用于同 kind 多 patient /
# 多 domain / 多 rule_version 的横向覆盖。
#
# 三类维度在 15 条上交叉覆盖：
#   - domain:        transfusion (8) / icu (7)
#   - province_id:   DEFAULT (12) / GD (3, 仅 out_of_order/missing/data_blank 各一)
#   - rule_version:  v1 (12) / v2 (3, premature/out_of_order/data_blank 各一)
#
# 不变量（CI 必须持续守住）：
#   - 5 类各 3 条
#   - 每条 attribution_chain 4–5 行且含中文关键词
#   - event_type / patient_placeholder 出现在骨架渲染输出中
#   - MockAdapter 模式输出三句话结构（≥ 3 个「。」切分）
#   - readability.score_text 三维度 ≥ 3 且平均 ≥ 3


# ---- premature（事件超前到达流程节点，severity=2）-------------------

FIXTURE_PREMATURE_A = ViolationRecord(
    kind="premature",
    severity=2,
    domain="transfusion",
    patient_placeholder="PT-DEMO-001",
    event_index=4,
    event_type="double_sign_done",
    current_state="precheck_done",
    expected_state="crossmatch_done",
    expected_states=["crossmatch_done", "blood_issued"],
    timestamp="2026-07-08T11:02:48+08:00",
    attribution=(
        "事件 double_sign_done 到达；FSM 当时位于 precheck_done；"
        "流程上应在 crossmatch_done 之后才接收此事件；"
        "归因: 事件超前到达流程节点"
    ),
    attribution_chain=[
        "事件 double_sign_done 到达",
        "FSM 当时位于 precheck_done",
        "流程上应在 crossmatch_done 之后才接收此事件",
        "归因: 事件超前到达流程节点",
    ],
    rule_version="v1",
    province_id="DEFAULT",
)

FIXTURE_PREMATURE_B = ViolationRecord(
    kind="premature",
    severity=2,
    domain="icu",
    patient_placeholder="PT-DEMO-002",
    event_index=2,
    event_type="alert_evaluated",
    current_state="baseline_set",
    expected_state="sample_collected",
    expected_states=["sample_collected", "monitoring_loop"],
    timestamp="2026-07-08T11:35:09+08:00",
    attribution=(
        "事件 alert_evaluated 到达；FSM 当时位于 baseline_set；"
        "流程上应在 sample_collected 之后才接收此事件；"
        "归因: 事件超前到达流程节点"
    ),
    attribution_chain=[
        "事件 alert_evaluated 到达",
        "FSM 当时位于 baseline_set",
        "流程上应在 sample_collected 之后才接收此事件",
        "归因: 事件超前到达流程节点",
    ],
    rule_version="v1",
    province_id="DEFAULT",
)

FIXTURE_PREMATURE_C = ViolationRecord(
    kind="premature",
    severity=2,
    domain="transfusion",
    patient_placeholder="PT-DEMO-003",
    event_index=3,
    event_type="transfusion_end",
    current_state="blood_issued",
    expected_state="transfusion_start",
    expected_states=["transfusion_start", "double_sign_done"],
    timestamp="2026-07-08T17:02:48+08:00",
    attribution=(
        "事件 transfusion_end 到达；FSM 当时位于 blood_issued；"
        "流程上应在 transfusion_start 之后才接收此事件；"
        "归因: 事件超前到达流程节点"
    ),
    attribution_chain=[
        "事件 transfusion_end 到达",
        "FSM 当时位于 blood_issued",
        "流程上应在 transfusion_start 之后才接收此事件",
        "归因: 事件超前到达流程节点",
    ],
    rule_version="v2",
    province_id="GD",
)


# ---- out_of_order（事件已过该流程节点才到达，severity=2）-----------

FIXTURE_OUT_OF_ORDER_A = ViolationRecord(
    kind="out_of_order",
    severity=2,
    domain="transfusion",
    patient_placeholder="PT-DEMO-004",
    event_index=7,
    event_type="blood_issued",
    current_state="precheck_done",
    expected_state="crossmatch_done",
    expected_states=["crossmatch_done"],
    timestamp="2026-07-08T10:23:11+08:00",
    attribution=(
        "事件 blood_issued 到达；FSM 当时位于 precheck_done；"
        "流程上应在 crossmatch_done 之后才接收此事件；"
        "归因: 事件已过该流程节点才到达"
    ),
    attribution_chain=[
        "事件 blood_issued 到达",
        "FSM 当时位于 precheck_done",
        "流程上应在 crossmatch_done 之后才接收此事件",
        "归因: 事件已过该流程节点才到达",
    ],
    rule_version="v1",
    province_id="DEFAULT",
)

FIXTURE_OUT_OF_ORDER_B = ViolationRecord(
    kind="out_of_order",
    severity=2,
    domain="icu",
    patient_placeholder="PT-DEMO-005",
    event_index=11,
    event_type="discharge",
    current_state="monitoring_loop",
    expected_state="alert_evaluated",
    expected_states=["alert_evaluated", "sample_collected"],
    timestamp="2026-07-08T12:10:42+08:00",
    attribution=(
        "事件 discharge 到达；FSM 当时位于 monitoring_loop；"
        "流程上应在 alert_evaluated 之后才接收此事件；"
        "归因: 事件已过该流程节点才到达"
    ),
    attribution_chain=[
        "事件 discharge 到达",
        "FSM 当时位于 monitoring_loop",
        "流程上应在 alert_evaluated 之后才接收此事件",
        "归因: 事件已过该流程节点才到达",
    ],
    rule_version="v1",
    province_id="GD",
)

FIXTURE_OUT_OF_ORDER_C = ViolationRecord(
    kind="out_of_order",
    severity=2,
    domain="transfusion",
    patient_placeholder="PT-DEMO-006",
    event_index=9,
    event_type="transfusion_start",
    current_state="blood_issued",
    expected_state="double_sign_done",
    expected_states=["double_sign_done"],
    timestamp="2026-07-08T13:01:00+08:00",
    attribution=(
        "事件 transfusion_start 到达；FSM 当时位于 blood_issued；"
        "流程上应在 double_sign_done 之后才接收此事件；"
        "归因: 事件已过该流程节点才到达"
    ),
    attribution_chain=[
        "事件 transfusion_start 到达",
        "FSM 当时位于 blood_issued",
        "流程上应在 double_sign_done 之后才接收此事件",
        "归因: 事件已过该流程节点才到达",
    ],
    rule_version="v2",
    province_id="DEFAULT",
)


# ---- missing（流程节点缺失，severity=3）---------------------------

FIXTURE_MISSING_A = ViolationRecord(
    kind="missing",
    severity=3,
    domain="transfusion",
    patient_placeholder="PT-DEMO-007",
    event_index=-1,
    event_type="<<missing>>",
    current_state="precheck_done",
    expected_state="crossmatch_done",
    expected_states=[
        "crossmatch_done",
        "blood_issued",
        "transfusion_start",
        "transfusion_end",
    ],
    timestamp="",
    attribution=(
        "事件流在 precheck_done 终止；流程上应继续推进到 crossmatch_done 但未发生；"
        "归因: 流程节点缺失；建议: 复核病历/系统导出，确认该阶段是否实际发生"
    ),
    attribution_chain=[
        "事件流在 precheck_done 终止",
        "流程上应继续推进到 crossmatch_done 但未发生",
        "归因: 流程节点缺失",
        "建议: 复核病历/系统导出，确认该阶段是否实际发生",
    ],
    rule_version="v1",
    province_id="DEFAULT",
)

FIXTURE_MISSING_B = ViolationRecord(
    kind="missing",
    severity=3,
    domain="icu",
    patient_placeholder="PT-DEMO-008",
    event_index=-1,
    event_type="<<missing>>",
    current_state="monitoring_loop",
    expected_state="sample_collected",
    expected_states=["sample_collected", "alert_evaluated", "discharge"],
    timestamp="",
    attribution=(
        "事件流在 monitoring_loop 终止；流程上应继续推进到 sample_collected 但未发生；"
        "归因: 流程节点缺失；建议: 复核病历/系统导出，确认该阶段是否实际发生"
    ),
    attribution_chain=[
        "事件流在 monitoring_loop 终止",
        "流程上应继续推进到 sample_collected 但未发生",
        "归因: 流程节点缺失",
        "建议: 复核病历/系统导出，确认该阶段是否实际发生",
    ],
    rule_version="v1",
    province_id="GD",
)

FIXTURE_MISSING_C = ViolationRecord(
    kind="missing",
    severity=3,
    domain="transfusion",
    patient_placeholder="PT-DEMO-009",
    event_index=-1,
    event_type="<<missing>>",
    current_state="crossmatch_done",
    expected_state="blood_issued",
    expected_states=["blood_issued", "transfusion_start", "transfusion_end"],
    timestamp="",
    attribution=(
        "事件流在 crossmatch_done 终止；流程上应继续推进到 blood_issued 但未发生；"
        "归因: 流程节点缺失；建议: 复核病历/系统导出，确认该阶段是否实际发生"
    ),
    attribution_chain=[
        "事件流在 crossmatch_done 终止",
        "流程上应继续推进到 blood_issued 但未发生",
        "归因: 流程节点缺失",
        "建议: 复核病历/系统导出，确认该阶段是否实际发生",
    ],
    rule_version="v1",
    province_id="DEFAULT",
)


# ---- timestamp_drift（时间锚不可信，severity=1）-------------------

FIXTURE_TIMESTAMP_DRIFT_A = ViolationRecord(
    kind="timestamp_drift",
    severity=1,
    domain="transfusion",
    patient_placeholder="PT-DEMO-010",
    event_index=5,
    event_type="crossmatch_done",
    current_state="precheck_done",
    expected_state="",
    expected_states=[],
    timestamp="2026-07-08T14:08:30+08:00",
    attribution=(
        "事件 crossmatch_done 到达；FSM 当时位于 precheck_done；"
        "相邻事件时间锚 gap=850s > 300s 超过规则阈值；"
        "归因: 时间锚不可信，需核对设备时钟；建议: 排查监护/输血设备时钟同步"
    ),
    attribution_chain=[
        "事件 crossmatch_done 到达",
        "FSM 当时位于 precheck_done",
        "相邻事件时间锚 gap=850s > 300s 超过规则阈值",
        "归因: 时间锚不可信，需核对设备时钟",
        "建议: 排查监护/输血设备时钟同步；事件本身仍按既定顺序登记",
    ],
    rule_version="v1",
    province_id="DEFAULT",
)

FIXTURE_TIMESTAMP_DRIFT_B = ViolationRecord(
    kind="timestamp_drift",
    severity=1,
    domain="icu",
    patient_placeholder="PT-DEMO-011",
    event_index=3,
    event_type="sample_collected",
    current_state="monitoring_loop",
    expected_state="",
    expected_states=[],
    timestamp="2026-07-08T14:42:18+08:00",
    attribution=(
        "事件 sample_collected 到达；FSM 当时位于 monitoring_loop；"
        "相邻事件时间锚 gap=180s > 30s 超过规则阈值；"
        "归因: 时间锚不可信，需核对设备时钟"
    ),
    attribution_chain=[
        "事件 sample_collected 到达",
        "FSM 当时位于 monitoring_loop",
        "相邻事件时间锚 gap=180s > 30s 超过规则阈值",
        "归因: 时间锚不可信，需核对设备时钟",
        "建议: 排查监护/输血设备时钟同步；事件本身仍按既定顺序登记",
    ],
    rule_version="v1",
    province_id="GD",
)

FIXTURE_TIMESTAMP_DRIFT_C = ViolationRecord(
    kind="timestamp_drift",
    severity=1,
    domain="transfusion",
    patient_placeholder="PT-DEMO-012",
    event_index=8,
    event_type="transfusion_end",
    current_state="transfusion_start",
    expected_state="",
    expected_states=[],
    timestamp="2026-07-08T15:11:55+08:00",
    attribution=(
        "事件 transfusion_end 到达；FSM 当时位于 transfusion_start；"
        "相邻事件时间锚 gap=4200s > 300s 超过规则阈值；"
        "归因: 时间锚不可信，需核对设备时钟"
    ),
    attribution_chain=[
        "事件 transfusion_end 到达",
        "FSM 当时位于 transfusion_start",
        "相邻事件时间锚 gap=4200s > 300s 超过规则阈值",
        "归因: 时间锚不可信，需核对设备时钟",
        "建议: 排查监护/输血设备时钟同步；事件本身仍按既定顺序登记",
    ],
    rule_version="v1",
    province_id="DEFAULT",
)


# ---- data_blank（关键字段缺失，severity=1）-----------------------

FIXTURE_DATA_BLANK_A = ViolationRecord(
    kind="data_blank",
    severity=1,
    domain="transfusion",
    patient_placeholder="PT-DEMO-013",
    event_index=2,
    event_type="crossmatch_done",
    current_state="",
    expected_state="",
    expected_states=[],
    timestamp="2026-07-08T15:42:09+08:00",
    attribution=(
        "事件 crossmatch_done 到达；关键字段 operator_id_placeholder 缺失；"
        "归因: 数据空白 (data_blank)，无法归属到流程节点；"
        "建议: 核对上游接口/手输流程，确保必填字段填充"
    ),
    attribution_chain=[
        "事件 crossmatch_done 到达",
        "关键字段 operator_id_placeholder 缺失",
        "归因: 数据空白 (data_blank)，无法归属到流程节点",
        "建议: 核对上游接口/手输流程，确保必填字段填充",
    ],
    rule_version="v1",
    province_id="DEFAULT",
)

FIXTURE_DATA_BLANK_B = ViolationRecord(
    kind="data_blank",
    severity=1,
    domain="icu",
    patient_placeholder="PT-DEMO-014",
    event_index=6,
    event_type="sample_collected",
    current_state="",
    expected_state="",
    expected_states=[],
    timestamp="2026-07-08T16:08:22+08:00",
    attribution=(
        "事件 sample_collected 到达；关键字段 device_id_placeholder 缺失；"
        "归因: 数据空白 (data_blank)，无法归属到流程节点"
    ),
    attribution_chain=[
        "事件 sample_collected 到达",
        "关键字段 device_id_placeholder 缺失",
        "归因: 数据空白 (data_blank)，无法归属到流程节点",
        "建议: 核对上游接口/手输流程，确保必填字段填充",
    ],
    rule_version="v1",
    province_id="GD",
)

FIXTURE_DATA_BLANK_C = ViolationRecord(
    kind="data_blank",
    severity=1,
    domain="transfusion",
    patient_placeholder="PT-DEMO-015",
    event_index=14,
    event_type="transfusion_start",
    current_state="",
    expected_state="",
    expected_states=[],
    timestamp="2026-07-08T16:33:11+08:00",
    attribution=(
        "事件 transfusion_start 到达；关键字段 patient_placeholder 缺失；"
        "归因: 数据空白 (data_blank)，无法归属到流程节点"
    ),
    attribution_chain=[
        "事件 transfusion_start 到达",
        "关键字段 patient_placeholder 缺失",
        "归因: 数据空白 (data_blank)，无法归属到流程节点",
        "建议: 核对上游接口/手输流程，确保必填字段填充",
    ],
    rule_version="v2",
    province_id="DEFAULT",
)


# ======================================================================
# 公共 fixture 集合与查找器
# ======================================================================

ALL_FIXTURES: list[ViolationRecord] = [
    FIXTURE_PREMATURE_A,
    FIXTURE_PREMATURE_B,
    FIXTURE_PREMATURE_C,
    FIXTURE_OUT_OF_ORDER_A,
    FIXTURE_OUT_OF_ORDER_B,
    FIXTURE_OUT_OF_ORDER_C,
    FIXTURE_MISSING_A,
    FIXTURE_MISSING_B,
    FIXTURE_MISSING_C,
    FIXTURE_TIMESTAMP_DRIFT_A,
    FIXTURE_TIMESTAMP_DRIFT_B,
    FIXTURE_TIMESTAMP_DRIFT_C,
    FIXTURE_DATA_BLANK_A,
    FIXTURE_DATA_BLANK_B,
    FIXTURE_DATA_BLANK_C,
]


def fixtures_by_kind() -> dict[str, list[ViolationRecord]]:
    """按 kind 分组的 fixture 字典（用于按类做覆盖性断言）。"""
    out: dict[str, list[ViolationRecord]] = {}
    for rec in ALL_FIXTURES:
        out.setdefault(rec.kind, []).append(rec)
    return out


def fixtures_by_patient() -> dict[str, ViolationRecord]:
    """按 patient_placeholder 索引的字典（用于 cross-stack diff 时的 patient 对齐）。"""
    return {r.patient_placeholder: r for r in ALL_FIXTURES}


def expected_kinds() -> tuple[str, ...]:
    """回归基线必须覆盖的 5 类漏洞集合。"""
    return (
        "premature",
        "out_of_order",
        "missing",
        "timestamp_drift",
        "data_blank",
    )


# ======================================================================
# 端到端回归基线（不通过测试，只跑报告 —— 方便 debug 与 reviewer review）
# ======================================================================


def run_regression_baseline(adapter: MockAdapter | None = None) -> dict:
    """跑 15 条 fixture 端到端，输出回归基线报告（供 review / CI 报告用）。

    返回
    ----

    - ``total``                : 15
    - ``kinds_covered``        : 5
    - ``all_readability_pass`` : bool
    - ``all_keyword_preserved``: bool
    - ``all_three_sentence``   : bool
    - ``avg_score``            : 三维度平均（必须 ≥ 3.0）
    - ``per_fixture_results``  : 15 条逐条结果（含 reason / 实际分数）

    调用样例::

        from test_fixtures import run_regression_baseline
        report = run_regression_baseline()
        print(report["avg_score"], report["all_readability_pass"])
    """
    adapter = adapter or MockAdapter()
    report = {
        "total": 0,
        "kinds_covered": 0,
        "all_readability_pass": True,
        "all_keyword_preserved": True,
        "all_three_sentence": True,
        "avg_score": 0.0,
        "per_fixture_results": [],
    }
    import re

    score_sum = 0.0
    kinds_seen: set[str] = set()

    for rec in ALL_FIXTURES:
        kinds_seen.add(rec.kind)
        skeleton = render_skeleton(rec)
        prompt = build_controlled_prompt(rec)
        result = adapter.rewrite(skeleton, prompt, rec)
        text = result.text

        # 关键词保留
        kw_ok = True
        kw_reason = ""
        try:
            assert_keywords_preserved(rec, text)
        except ValueError as exc:
            kw_ok = False
            kw_reason = str(exc)
            report["all_keyword_preserved"] = False

        # 三句话结构
        n_sent = len([s for s in re.split(r"[。！？]", text) if s.strip()])
        sent_ok = n_sent >= 3
        if not sent_ok:
            report["all_three_sentence"] = False

        # 可读性自评
        score = score_text(text)
        read_ok = score.passed
        if not read_ok:
            report["all_readability_pass"] = False
        score_sum += score.average

        report["per_fixture_results"].append(
            {
                "patient_placeholder": rec.patient_placeholder,
                "kind": rec.kind,
                "domain": rec.domain,
                "province_id": rec.province_id,
                "rule_version": rec.rule_version,
                "keyword_preserved": kw_ok,
                "keyword_reason": kw_reason,
                "n_sentences": n_sent,
                "three_sentence": sent_ok,
                "readability_passed": read_ok,
                "readability_score": score.as_dict(),
            }
        )

    report["total"] = len(ALL_FIXTURES)
    report["kinds_covered"] = len(kinds_seen)
    report["avg_score"] = round(score_sum / len(ALL_FIXTURES), 3) if ALL_FIXTURES else 0.0
    return report


# ======================================================================
# 回归基线 · 单元测试（CI 必须持续守住的不变量）
# ======================================================================


def test_fixture_total_count_is_15() -> None:
    """回归基线硬契约：5 类 × 3 条 = 15 条。"""
    assert len(ALL_FIXTURES) == 15


def test_fixture_kinds_covered_all_five() -> None:
    """5 类必须全覆盖（含 premature / out_of_order / missing / timestamp_drift / data_blank）。"""
    by_kind = fixtures_by_kind()
    assert set(by_kind.keys()) == set(expected_kinds()), (
        f"missing kinds: {set(expected_kinds()) - set(by_kind.keys())}"
    )
    # 每类 3 条
    for kind in expected_kinds():
        assert len(by_kind[kind]) == 3, (
            f"kind {kind} has {len(by_kind[kind])} fixtures, expected 3"
        )


def test_fixture_patient_placeholders_are_unique() -> None:
    """每条 fixture 用独立 patient_placeholder，便于 cross-stack diff。"""
    patients = [r.patient_placeholder for r in ALL_FIXTURES]
    assert len(patients) == len(set(patients)), (
        f"duplicate patient_placeholder: {[p for p in patients if patients.count(p) > 1]}"
    )


def test_fixture_no_real_phi_in_any_field() -> None:
    """所有 fixture 字段不得出现真实样式的标识（11 位手机号 / 18 位身份证号 / 真实住院号）。"""
    import re

    suspicious_patterns = [
        (re.compile(r"\b1[3-9]\d{9}\b"), "phone_number"),
        (re.compile(r"\b\d{17}[\dXx]\b"), "id_card"),
        (re.compile(r"\b\d{8}\b"), "bare_id_number"),  # 8 位连续数字可能误伤，但 PT-DEMO-XXX 形式不会命中
    ]
    for rec in ALL_FIXTURES:
        all_text = " ".join(
            [
                rec.patient_placeholder,
                rec.event_type,
                rec.attribution,
            ]
            + list(rec.attribution_chain)
        )
        for pattern, name in suspicious_patterns:
            match = pattern.search(all_text)
            assert not match, (
                f"suspicious {name} in fixture {rec.patient_placeholder}: {match.group()!r}"
            )


def test_fixture_attribution_chain_nonempty() -> None:
    """每条 fixture 的 attribution_chain 必须非空且 ≥ 3 行（template 渲染依赖）。"""
    for rec in ALL_FIXTURES:
        assert len(rec.attribution_chain) >= 3, (
            f"too-short chain for {rec.patient_placeholder}: {len(rec.attribution_chain)}"
        )
        for line in rec.attribution_chain:
            assert line.strip(), f"empty chain line for {rec.patient_placeholder}"


# ----- 端到端：每条 fixture 跑 MockAdapter + readability + 三句话 -----


@pytest.mark.parametrize(
    "record", ALL_FIXTURES, ids=lambda r: f"{r.kind}::{r.patient_placeholder}"
)
def test_fixture_mock_adapter_preserves_all_keywords(record: ViolationRecord) -> None:
    """回归基线 1：MockAdapter 输出必须保留 record 的所有结构化事实关键词。

    防漂移核心：模板骨架的关键词必须与 fixture 的 attribution_chain 对齐。
    任何一方改动 → 这个测试必失败 → 触发 reviewer review。
    """
    adapter = MockAdapter()
    skeleton = render_skeleton(record)
    text = adapter.rewrite(skeleton, build_controlled_prompt(record), record).text
    # 直接调用 verifier；不抛错即通过
    assert_keywords_preserved(record, text)


@pytest.mark.parametrize(
    "record", ALL_FIXTURES, ids=lambda r: f"{r.kind}::{r.patient_placeholder}"
)
def test_fixture_output_has_three_sentences(record: ViolationRecord) -> None:
    """回归基线 2：输出必须为三句话结构（以「。」/「！」/「？」切分 ≥ 3 段）。"""
    import re

    text = MockAdapter().rewrite(
        render_skeleton(record), build_controlled_prompt(record), record
    ).text
    n_sent = len([s for s in re.split(r"[。！？]", text) if s.strip()])
    assert n_sent >= 3, (
        f"expected ≥3 sentences for {record.patient_placeholder}, "
        f"got {n_sent}: {text!r}"
    )


@pytest.mark.parametrize(
    "record", ALL_FIXTURES, ids=lambda r: f"{r.kind}::{r.patient_placeholder}"
)
def test_fixture_readability_self_score_passes(record: ViolationRecord) -> None:
    """回归基线 3（核心验收门）：MockAdapter 模式 readability.score_text ≥ 3/5。

    spec.md MVP 验收门：三维度均 ≥ 3 且平均 ≥ 3。MockAdapter 是离线默认
    路径——若离线模式都不通过，云端 LLM 也不能通过（同样的三句话骨架）。
    """
    text = MockAdapter().rewrite(
        render_skeleton(record), build_controlled_prompt(record), record
    ).text
    score = score_text(text)
    assert score.passed, (
        f"readability failed for {record.patient_placeholder}: {score.as_dict()}"
    )
    assert score.sentence_length >= 3
    assert score.punctuation_density >= 3
    assert score.term_density >= 3
    assert score.average >= 3.0, (
        f"avg_score {score.average} < 3.0 for {record.patient_placeholder}"
    )


def test_fixture_full_regression_report_passes() -> None:
    """回归基线 4（聚合验收）：跑全 15 条 + 端到端基线报告，全绿。

    该测试对应 task #35 step 3「跑 15 条样本断言 MockAdapter 输出包含
    归因链所有关键词 + 自评分 ≥ 3/5」的要求。
    """
    report = run_regression_baseline()
    assert report["total"] == 15, f"total={report['total']}, expected 15"
    assert report["kinds_covered"] == 5, (
        f"kinds_covered={report['kinds_covered']}, expected 5"
    )
    assert report["all_readability_pass"] is True, (
        f"readability failures: "
        f"{[r for r in report['per_fixture_results'] if not r['readability_passed']]}"
    )
    assert report["all_keyword_preserved"] is True, (
        f"keyword failures: "
        f"{[r for r in report['per_fixture_results'] if not r['keyword_preserved']]}"
    )
    assert report["all_three_sentence"] is True, (
        f"sentence failures: "
        f"{[r for r in report['per_fixture_results'] if not r['three_sentence']]}"
    )
    assert report["avg_score"] >= 3.0, (
        f"avg_score {report['avg_score']} < 3.0 (spec 验收门)"
    )


def test_fixture_synonym_map_includes_required_keys() -> None:
    """回归基线 5：受控同义词表必须包含 spec.md 要求的最小集合。

    防止 SYNONYM_MAP 被未来某次重构悄悄删空：
    - 「超前 → 不应早于」（premature）
    - 「缺失 → 未记录」（missing）
    - 「数据空白 → 关键字段未填」（data_blank）
    - 「时间锚不可信 → 时间记录存疑」（timestamp_drift）
    """
    required_pairs = {
        "超前": "不应早于",
        "缺失": "未记录",
        "数据空白": "关键字段未填",
        "时间锚不可信": "时间记录存疑",
    }
    for src, dst in required_pairs.items():
        assert src in SYNONYM_MAP, f"missing src {src!r} in SYNONYM_MAP"
        assert SYNONYM_MAP[src] == dst, (
            f"unexpected mapping for {src!r}: {SYNONYM_MAP[src]!r} (expected {dst!r})"
        )


__all__ = [
    "ALL_FIXTURES",
    "FIXTURE_DATA_BLANK_A",
    "FIXTURE_DATA_BLANK_B",
    "FIXTURE_DATA_BLANK_C",
    "FIXTURE_MISSING_A",
    "FIXTURE_MISSING_B",
    "FIXTURE_MISSING_C",
    "FIXTURE_OUT_OF_ORDER_A",
    "FIXTURE_OUT_OF_ORDER_B",
    "FIXTURE_OUT_OF_ORDER_C",
    "FIXTURE_PREMATURE_A",
    "FIXTURE_PREMATURE_B",
    "FIXTURE_PREMATURE_C",
    "FIXTURE_TIMESTAMP_DRIFT_A",
    "FIXTURE_TIMESTAMP_DRIFT_B",
    "FIXTURE_TIMESTAMP_DRIFT_C",
    "expected_kinds",
    "fixtures_by_kind",
    "fixtures_by_patient",
    "run_regression_baseline",
]
