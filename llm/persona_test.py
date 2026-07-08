"""M8 临床翻译层单元测试（task #12 + #35 验收基线）。

覆盖范围
========

- 5 类漏洞 × 3 条脱敏样本 = 15 条 fixture（``test_fixtures.py`` 风格）
- 每条样本跑 ``render_skeleton`` + ``MockAdapter().rewrite`` 端到端
- 断言：
    1. MockAdapter 输出**保留 attribution_chain 所有关键词**（防事实丢失）
    2. 输出**三句话结构**（以中文「。」切分后 ≥ 3 段）
    3. ``readability.score_text`` **三维度均 ≥ 3 且平均 ≥ 3**（spec 验收门）
    4. ``build_controlled_prompt`` 包含所有硬约束关键词

运行::

    cd fsm-transfusion-icu-warden
    pytest llm/persona_test.py -v
    # 或在 llm 目录内：
    #   cd llm && pytest persona_test.py -v
"""

from __future__ import annotations

import sys
from pathlib import Path

# 允许 ``pytest persona_test.py`` 在 llm/ 内直接跑（无需 pip install -e）
# pytest 默认会把 rootdir 加到 sys.path；当本文件位于 llm/ 时，rootdir
# 取决于 invocation；保险做法是显式把"父目录"加到 sys.path，使 ``llm``
# 作为可导入的包出现。
_LLM_DIR = Path(__file__).resolve().parent
_PARENT = _LLM_DIR.parent
for p in (str(_LLM_DIR), str(_PARENT)):
    if p not in sys.path:
        sys.path.insert(0, p)

import pytest  # noqa: E402

from persona import (  # noqa: E402
    assert_keywords_preserved,
    build_controlled_prompt,
    extract_keywords,
    render_skeleton,
)
from llm import (  # noqa: E402
    MockAdapter,
    ViolationRecord,
    apply_synonyms,
    score_text,
)


# ----------------------------------------------------------------------
# 15 条 fixture：5 类 × 3 条脱敏样例
# ----------------------------------------------------------------------
#
# 字段命名严格与 Go ``violation.Violation`` 对齐；
# attribution_chain 是模板渲染的唯一真源，必须与模板关键词契合。

PREAMBLE_OUT_OF_ORDER = ViolationRecord(
    kind="out_of_order",
    severity=2,
    domain="transfusion",
    patient_placeholder="PT-DEMO-001",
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

PREAMBLE_PREMATURE = ViolationRecord(
    kind="premature",
    severity=2,
    domain="transfusion",
    patient_placeholder="PT-DEMO-002",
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

PREAMBLE_PREMATURE_B = ViolationRecord(
    kind="premature",
    severity=2,
    domain="icu",
    patient_placeholder="PT-DEMO-003",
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

PREAMBLE_OUT_OF_ORDER_B = ViolationRecord(
    kind="out_of_order",
    severity=2,
    domain="icu",
    patient_placeholder="PT-DEMO-004",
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

PREAMBLE_OUT_OF_ORDER_C = ViolationRecord(
    kind="out_of_order",
    severity=2,
    domain="transfusion",
    patient_placeholder="PT-DEMO-005",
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

PREAMBLE_MISSING = ViolationRecord(
    kind="missing",
    severity=3,
    domain="transfusion",
    patient_placeholder="PT-DEMO-006",
    event_index=-1,
    event_type="<<missing>>",
    current_state="precheck_done",
    expected_state="crossmatch_done",
    expected_states=["crossmatch_done", "blood_issued", "transfusion_start", "transfusion_end"],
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

PREAMBLE_MISSING_B = ViolationRecord(
    kind="missing",
    severity=3,
    domain="icu",
    patient_placeholder="PT-DEMO-007",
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

PREAMBLE_MISSING_C = ViolationRecord(
    kind="missing",
    severity=3,
    domain="transfusion",
    patient_placeholder="PT-DEMO-008",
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

PREAMBLE_DRIFT = ViolationRecord(
    kind="timestamp_drift",
    severity=1,
    domain="transfusion",
    patient_placeholder="PT-DEMO-009",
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

PREAMBLE_DRIFT_B = ViolationRecord(
    kind="timestamp_drift",
    severity=1,
    domain="icu",
    patient_placeholder="PT-DEMO-010",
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

PREAMBLE_DRIFT_C = ViolationRecord(
    kind="timestamp_drift",
    severity=1,
    domain="transfusion",
    patient_placeholder="PT-DEMO-011",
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

PREAMBLE_BLANK = ViolationRecord(
    kind="data_blank",
    severity=1,
    domain="transfusion",
    patient_placeholder="PT-DEMO-012",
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

PREAMBLE_BLANK_B = ViolationRecord(
    kind="data_blank",
    severity=1,
    domain="icu",
    patient_placeholder="PT-DEMO-013",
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

PREAMBLE_BLANK_C = ViolationRecord(
    kind="data_blank",
    severity=1,
    domain="transfusion",
    patient_placeholder="PT-DEMO-014",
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

PREAMBLE_PREMATURE_C = ViolationRecord(
    kind="premature",
    severity=2,
    domain="transfusion",
    patient_placeholder="PT-DEMO-015",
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


# 5 类各 3 条 = 15 条
ALL_FIXTURES = [
    PREAMBLE_PREMATURE,
    PREAMBLE_PREMATURE_B,
    PREAMBLE_PREMATURE_C,
    PREAMBLE_OUT_OF_ORDER,
    PREAMBLE_OUT_OF_ORDER_B,
    PREAMBLE_OUT_OF_ORDER_C,
    PREAMBLE_MISSING,
    PREAMBLE_MISSING_B,
    PREAMBLE_MISSING_C,
    PREAMBLE_DRIFT,
    PREAMBLE_DRIFT_B,
    PREAMBLE_DRIFT_C,
    PREAMBLE_BLANK,
    PREAMBLE_BLANK_B,
    PREAMBLE_BLANK_C,
]


# ----------------------------------------------------------------------
# 基础健全性
# ----------------------------------------------------------------------


def test_fixture_count_is_15() -> None:
    """5 类 × 3 条 = 15 条基线。"""
    assert len(ALL_FIXTURES) == 15
    by_kind: dict[str, int] = {}
    for rec in ALL_FIXTURES:
        by_kind[rec.kind] = by_kind.get(rec.kind, 0) + 1
    assert by_kind == {
        "premature": 3,
        "out_of_order": 3,
        "missing": 3,
        "timestamp_drift": 3,
        "data_blank": 3,
    }


def test_fixture_attribution_chain_nonempty() -> None:
    """每条 fixture 的 attribution_chain 必须非空（template 渲染依赖）。"""
    for rec in ALL_FIXTURES:
        assert rec.attribution_chain, f"empty chain for {rec.patient_placeholder}"
        assert rec.attribution, f"empty attribution for {rec.patient_placeholder}"


def test_violation_record_rejects_unknown_kind() -> None:
    """非法 kind 必须在 pydantic 阶段被拒。"""
    with pytest.raises(ValueError):
        ViolationRecord(
            kind="nonsense_kind",
            severity=1,
            domain="transfusion",
            patient_placeholder="PT-X",
            event_index=0,
            event_type="x",
            attribution="x",
            attribution_chain=["x"],
            rule_version="v1",
            province_id="DEFAULT",
        )


def test_violation_record_rejects_bad_severity() -> None:
    """severity 越界（>3 / <0）必须被拒。"""
    with pytest.raises(ValueError):
        ViolationRecord(
            kind="out_of_order",
            severity=5,
            domain="transfusion",
            patient_placeholder="PT-X",
            event_index=0,
            event_type="x",
            attribution="x",
            attribution_chain=["x"],
            rule_version="v1",
            province_id="DEFAULT",
        )


# ----------------------------------------------------------------------
# 骨架渲染 + MockAdapter 端到端
# ----------------------------------------------------------------------


@pytest.mark.parametrize("record", ALL_FIXTURES, ids=lambda r: f"{r.kind}::{r.patient_placeholder}")
def test_render_skeleton_contains_event_type_and_patient(record: ViolationRecord) -> None:
    """骨架必须显式提到 patient_placeholder；event_type 仅在非 missing 类下出现。

    missing 类的 event_type = "<<missing>>" 是合成占位（无对应真实事件），
    模板故意不渲染——护士沟通层只看"流程上推到哪"而不是"哪个事件丢了"。
    """
    skeleton = render_skeleton(record)
    assert record.patient_placeholder in skeleton
    if record.kind != "missing":
        assert record.event_type in skeleton


@pytest.mark.parametrize("record", ALL_FIXTURES, ids=lambda r: f"{r.kind}::{r.patient_placeholder}")
def test_mock_adapter_preserves_keywords(record: ViolationRecord) -> None:
    """MockAdapter 输出必须保留 attribution_chain 的所有关键词（防事实丢失）。"""
    adapter = MockAdapter()
    skeleton = render_skeleton(record)
    result = adapter.rewrite(skeleton, build_controlled_prompt(record), record)
    # 输出不能为空
    assert result.text.strip()
    # 不应记录降级（MockAdapter 是离线默认，必须自洽）
    assert result.degrade_reason == "", (
        f"MockAdapter degraded: {result.degrade_reason}"
    )
    # 关键词保留（直接调用 verifier，输出期望不抛错）
    assert_keywords_preserved(record, result.text)


@pytest.mark.parametrize("record", ALL_FIXTURES, ids=lambda r: f"{r.kind}::{r.patient_placeholder}")
def test_three_sentence_structure(record: ViolationRecord) -> None:
    """输出必须是三句话结构（≥ 3 段，以中文「。」/「！」「？」切分）。"""
    import re

    adapter = MockAdapter()
    text = adapter.rewrite(
        render_skeleton(record), build_controlled_prompt(record), record
    ).text
    sentences = [s for s in re.split(r"[。！？]", text) if s.strip()]
    assert len(sentences) >= 3, (
        f"expected ≥3 sentences, got {len(sentences)} for {record.patient_placeholder}: {text!r}"
    )


@pytest.mark.parametrize("record", ALL_FIXTURES, ids=lambda r: f"{r.kind}::{r.patient_placeholder}")
def test_readability_passes_for_every_kind(record: ViolationRecord) -> None:
    """MockAdapter 模式可读性自评必须通过：三维 ≥ 3 且平均 ≥ 3（spec 验收门）。"""
    adapter = MockAdapter()
    text = adapter.rewrite(
        render_skeleton(record), build_controlled_prompt(record), record
    ).text
    score = score_text(text)
    assert score.passed, (
        f"readability failed for {record.patient_placeholder}: {score.as_dict()}"
    )
    assert score.sentence_length >= 3
    assert score.punctuation_density >= 3
    assert score.term_density >= 3
    assert score.average >= 3.0


# ----------------------------------------------------------------------
# 受控 prompt 构造
# ----------------------------------------------------------------------


def test_controlled_prompt_embeds_attribution_chain() -> None:
    """prompt 必须把 attribution_chain 整段塞入（受控约束 #1）。"""
    rec = PREAMBLE_OUT_OF_ORDER
    prompt = build_controlled_prompt(rec)
    for line in rec.attribution_chain:
        assert line in prompt, f"chain line missing from prompt: {line!r}"


def test_controlled_prompt_states_hard_constraints() -> None:
    """prompt 必须显式包含 4 条硬约束关键词。"""
    rec = PREAMBLE_OUT_OF_ORDER
    prompt = build_controlled_prompt(rec)
    assert "只改语气" in prompt or "不改写其事实" in prompt or "只改语气不增事实" in prompt
    assert "三句话" in prompt
    assert "保留原始归因链中所有关键词" in prompt
    assert "不要输出英文" in prompt or "不要输出英文" in prompt


def test_controlled_prompt_lists_synonyms() -> None:
    """prompt 必须把 SYNONYM_MAP 列给 LLM（受控替换边界）。"""
    rec = PREAMBLE_OUT_OF_ORDER
    prompt = build_controlled_prompt(rec)
    assert "受控同义词表" in prompt
    assert "超前" in prompt
    assert "缺失" in prompt


# ----------------------------------------------------------------------
# 同义改写与关键词提取
# ----------------------------------------------------------------------


def test_apply_synonyms_rewrites_known_terms() -> None:
    """apply_synonyms 必须把"超前"等关键词替换为受控同义。"""
    text = "FSM 当时位于 idle 阶段，规范上应在 crossmatch_done 之后，归因: 事件超前到达"
    out = apply_synonyms(text)
    assert "超前" not in out or "不应早于" in out  # 二者至少一真
    assert "FSM 当时位于" not in out or "系统当时判定为" in out


def test_extract_keywords_includes_event_type_and_states() -> None:
    """extract_keywords 必须从结构化字段抽取事实关键词（不含语气词）。"""
    rec = PREAMBLE_OUT_OF_ORDER
    kws = extract_keywords(rec)
    # 结构化字段
    assert "blood_issued" in kws                # event_type
    assert "precheck_done" in kws               # current_state
    assert "crossmatch_done" in kws             # expected_state
    assert "PT-DEMO-001" in kws                 # patient_placeholder
    # 审计/元数据字段（rule_version / province_id / timestamp）已剥离
    assert "v1" not in kws
    assert "DEFAULT" not in kws
    assert "2026-07-08" not in kws
    # attribution_chain 中的语气词不会被收集
    assert "FSM" not in kws
    assert "事件" not in kws
    assert "归因" not in kws


# ----------------------------------------------------------------------
# Adapter 降级路径
# ----------------------------------------------------------------------


def test_ollama_adapter_falls_back_when_offline() -> None:
    """OllamaAdapter 在离线/无服务时应降级为 MockAdapter。"""
    from llm import OllamaAdapter

    adapter = OllamaAdapter(base_url="http://127.0.0.1:1", timeout_s=0.5)  # 不可达
    rec = PREAMBLE_OUT_OF_ORDER
    result = adapter.rewrite(render_skeleton(rec), build_controlled_prompt(rec), rec)
    assert result.source == "mock"
    assert "ollama_fallback" in result.degrade_reason
    # 降级输出仍要可读
    score = score_text(result.text)
    assert score.passed


def test_api_adapter_falls_back_without_key() -> None:
    """APIAdapter 在无 api_key 时降级。"""
    from llm import APIAdapter

    adapter = APIAdapter(api_key="", base_url="http://127.0.0.1:1", timeout_s=0.5)
    rec = PREAMBLE_OUT_OF_ORDER
    result = adapter.rewrite(render_skeleton(rec), build_controlled_prompt(rec), rec)
    assert result.source == "mock"
    assert "api_fallback" in result.degrade_reason


def test_default_adapter_is_mock_without_env() -> None:
    """无环境变量配置时，default_adapter 应返回 MockAdapter。"""
    import os
    from llm import default_adapter

    saved_backend = os.environ.pop("FSM_WARDEN_LLM_BACKEND", None)
    saved_key = os.environ.pop("FSM_WARDEN_API_KEY", None)
    try:
        adapter = default_adapter()
        assert adapter.name() == "mock"
    finally:
        if saved_backend is not None:
            os.environ["FSM_WARDEN_LLM_BACKEND"] = saved_backend
        if saved_key is not None:
            os.environ["FSM_WARDEN_API_KEY"] = saved_key
