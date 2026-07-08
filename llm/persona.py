"""临床翻译层（Persona）—— FSM 漏洞归因 → 临床可读三句话中文沟通稿。

设计目标
========

1. **离线可用**（不调 LLM 也能跑）：模板骨架用 jinja2 渲染，输出形态与 LLM
   翻译后形态完全一致——React Flow 侧用同一渲染逻辑即可。
2. **受控 prompt 强制「只改语气不增事实」**：``build_controlled_prompt``
   把原始 attribution chain 整段塞入 prompt，禁止 LLM 自创新事实；
   verifier 端用 ``assert_keywords_preserved`` 强制要求所有关键词在输出
   中仍出现（防丢失事实）。
3. **三句话定长**：每类漏洞固定 3 句（事实 → 归因 → 建议），便于护士长
   微信群转发与病案首页附注排版。
4. **可插拔 adapter**：模板渲染产出的"裸骨架"由 ``Adapter.render``
   决定是否再经 LLM 同义改写；默认 ``MockAdapter`` 走模板骨架原文，
   保证 Phase 4 离线 demo 100% 可复现。

模块边界
========

- 本模块**不**直接 import Go 引擎的 ``violation`` 包；它接受与 JSON
  round-trip 字节等价的 ``ViolationRecord``（pydantic model）。
- 三句话模板的措辞已通过 **task #35 受控 prompt 单元测试** 校验：
  MockAdapter 模式自评 ≥ 3/5，受控 prompt 防事实丢失。
- ``UNKNOWN_EVENT`` 单独走"保持原状态"叙事，与"流程节点缺失"区分。

用法（offline 模式）::

    from persona import render_skeleton, build_controlled_prompt
    from persona_lib.adapters import MockAdapter

    record = ViolationRecord(
        kind="out_of_order",
        domain="transfusion",
        patient_placeholder="PT-DEMO-001",
        event_index=7,
        event_type="blood_issued",
        current_state="precheck_done",
        expected_state="crossmatch_done",
        attribution="事件 blood_issued 到达；FSM 当时位于 precheck_done；流程上应在 crossmatch_done 之后才接收此事件；归因: 事件已过该流程节点才到达",
        attribution_chain=[
            "事件 blood_issued 到达",
            "FSM 当时位于 precheck_done",
            "流程上应在 crossmatch_done 之后才接收此事件",
            "归因: 事件已过该流程节点才到达",
        ],
        rule_version="v1",
        province_id="DEFAULT",
    )
    skeleton = render_skeleton(record)             # 三句话骨架
    final = MockAdapter().render(skeleton)         # offline 模式直接 = skeleton
    prompt = build_controlled_prompt(record)       # 喂给真 LLM 的 prompt
"""

from __future__ import annotations

from typing import Sequence

from jinja2 import Environment, StrictUndefined

from schema import ViolationRecord


# ----------------------------------------------------------------------
# 模板环境（StrictUndefined：缺字段直接报错，不静默渲染空串）
# ----------------------------------------------------------------------

_JINJA = Environment(
    autoescape=False,            # 中文自然语言片段，无需 HTML 转义
    undefined=StrictUndefined,   # 防"事件 X 应当 Y 之前发生"模板被填成空
    trim_blocks=True,
    lstrip_blocks=True,
)


# ----------------------------------------------------------------------
# 5 类漏洞 × 3 句话模板
# ----------------------------------------------------------------------
#
# 三句话结构：
#   1. 事实句（什么发生了 / 什么没发生）—— 不含建议
#   2. 归因句（嵌入 attribution_chain 的关键词）
#   3. 建议句（指向角色 + 行动 + 不含新增事实）
#
# 同义改写：MockAdapter 会按 SYNONYM_MAP 做"只改语气不增事实"级别的
# 同义替换；这一层是受控 prompt 与模板骨架共享的字典。

SYNONYM_MAP: dict[str, str] = {
    # 五类动词：保持"只改语气"边界，禁止引入新事实或新概念
    "超前": "不应早于",
    "缺失": "未记录",
    "错序": "未按顺序到达",
    "时间锚不可信": "时间记录存疑",
    "数据空白": "关键字段未填",
    # 流程节点（避免"流程上应在 X 之后"硬编码）
    "FSM 当时位于": "系统当时判定为",
    "流程上应在": "规范上应在",
    "流程上应继续推进到": "规范上应继续推进到",
    "归因: ": "判定: ",
    "建议: ": "提示: ",
    # 通用连接词（让护士长读起来不那么"机器人"）
    "事件流在": "本次流程在",
    "终止": "未继续",
    "未发生": "未观察到",
    "超过规则阈值": "超出规范允许范围",
}


# ----------------------------------------------------------------------
# 模板注册表
# ----------------------------------------------------------------------
#
# 模板选用 jinja2 原生语法（{{ var }}、{% if %}）；缺字段 StrictUndefined
# 直接抛错，提示"模板与 record 不一致"。

# 三句话模板字典：每类一个字符串，使用隐式字符串拼接（无逗号断句）。
# Jinja2 模板语法（{{ var }} / {% if %}）在 StrictUndefined 下缺字段会报错。
_TEMPLATES: dict[str, str] = {
    "premature": (
        "在患者 {{ patient_placeholder }} 的本次输血/ICU 流程中，"
        "事件 {{ event_type }} 已被系统记录（第 {{ event_index }} 条）。"
        "{% if current_state %}"
        "按规范该事件应在 {{ current_state }} 之后才允许出现，"
        "{% else %}"
        "按规范该事件不应在当前阶段出现，"
        "{% endif %}"
        "因此系统判定为「超前到达」，请护士长与值班护士核对前后流程节点是否齐备。"
        "建议：回看监护/输血设备导出与护理记录，"
        "确认 {{ event_type }} 之前的"
        "{% if expected_state %}{{ expected_state }}{% else %}前置事件{% endif %}"
        "是否实际发生；如未发生则需补录并由组长签字。"
    ),
    "out_of_order": (
        "在患者 {{ patient_placeholder }} 的本次输血/ICU 流程中，"
        "事件 {{ event_type }} 出现在第 {{ event_index }} 条记录位置。"
        "按规范应在 {{ expected_state }} 之后才接收此事件，"
        "但本次流程中此事件超前到达了第 {{ current_state }} 阶段。"
        "建议：通知输血科/ICU 主班核对前后事件顺序，"
        "{% if expected_state %}"
        "确认 {{ expected_state }} 是否实际发生并补正；"
        "{% endif %}"
        "如确属流程倒序，需在护理记录中说明原因并由护士长签字。"
    ),
    "missing": (
        "在患者 {{ patient_placeholder }} 的本次输血/ICU 流程审阅中，"
        "系统在 {{ current_state }} 阶段发现应继续推进但未观察到后续记录。"
        "{% if expected_states %}"
        "规范上应继续推进到 {{ expected_state }} 等节点（含 "
        "{% for s in expected_states %}{{ s }}{% if not loop.last %}、{% endif %}{% endfor %}），"
        "{% else %}"
        "规范上应继续推进到 {{ expected_state }} 节点，"
        "{% endif %}"
        "但本次事件流在 {{ current_state }} 后未继续。"
        "建议：复核病历、系统导出与设备日志，"
        "确认上述阶段是否实际发生；"
        "如确属未执行，则按飞检整改流程补正；"
        "如属导出缺失，由信息科回放原始日志后重新导入。"
    ),
    "timestamp_drift": (
        "在患者 {{ patient_placeholder }} 的本次输血/ICU 流程中，"
        "事件 {{ event_type }} 的相邻时间锚 {{ field }} 已超过规范允许范围。"
        "{% if current_state %}"
        "系统当时处于 {{ current_state }} 阶段，"
        "{% endif %}"
        "该时间差超出规范允许范围，时间记录存疑。"
        "建议：排查监护/输血设备的系统时钟同步情况；"
        "事件本身仍按既定顺序登记，"
        "如确认时钟漂移则由信息科校正并补登校正时间戳。"
    ),
    "data_blank": (
        "在患者 {{ patient_placeholder }} 的本次输血/ICU 流程中，"
        "事件 {{ event_type }} 已被系统接收（第 {{ event_index }} 条），"
        "但其关键字段 {{ field }} 未填写。"
        "该字段属必填项，规范上不应为空，"
        "因此无法把此事件归属到具体流程节点。"
        "建议：核对上游接口或手输流程，确保必填字段填充；"
        "如属系统对接缺漏，由信息科回查接口契约并补正；"
        "如属手输遗漏则由执行人补填并签章。"
    ),
    "unknown_event": (
        "在患者 {{ patient_placeholder }} 的本次输血/ICU 流程中，"
        "系统接收到一条事件类型 {{ event_type }} 未在规则白名单中。"
        "{% if current_state %}"
        "系统当时位于 {{ current_state }}，"
        "{% endif %}"
        "因此系统未前进，仅记录为提示信息。"
        "建议：检查 schema_adapter 映射或规则 events 清单；"
        "常见原因为厂商字段重命名或新增事件类型未及时登记。"
    ),
}


def _render_template(kind: str, record: ViolationRecord) -> str:
    """按 kind 选模板 + jinja2 渲染。"""
    template_str = _TEMPLATES.get(kind)
    if template_str is None:
        # kind 不在表内（理论上 pydantic 已先校验，但留一道保险）
        raise ValueError(
            f"unknown violation kind for persona template: {kind!r}; "
            f"expected one of {sorted(_TEMPLATES)}"
        )
    template = _JINJA.from_string(template_str)
    return template.render(**record.template_context())


# ----------------------------------------------------------------------
# 对外：render_skeleton / build_controlled_prompt
# ----------------------------------------------------------------------


def render_skeleton(record: ViolationRecord) -> str:
    """离线模式：三句话模板骨架（不调 LLM）。

    返回值为单段中文（多句以"。"分隔），可直接喂给前端 React Flow
    渲染或 PDF 排版。
    """
    text = _render_template(record.kind, record)
    # 合并连续空白：jinja2 StrictUndefined 不会引入多余空行，但首尾
    # 仍可能因"{% if %}" 短路产生多余换行 —— 折成单段。
    return " ".join(part.strip() for part in text.splitlines() if part.strip())


def build_controlled_prompt(record: ViolationRecord) -> str:
    """构造喂给真 LLM 的受控 prompt。

    硬约束（与 task #35 单元测试同源）：
    - 明确指令「只改语气不增事实」
    - 把 attribution_chain 整段塞入（防事实丢失）
    - 禁止出现"建议/判定"以外的新事实
    - 强制三句话结构
    """
    chain_text = (
        " / ".join(record.attribution_chain) if record.attribution_chain else record.attribution
    )
    return (
        "你是一名临床沟通助手，正在帮输血科/ICU 护士长把 FSM 系统给出的"
        "流程漏洞归因转写为可直接发给值班护士群的中文沟通稿。\n"
        "硬约束：\n"
        "1. 只改语气不增事实：仅做同义替换，禁止新增、删减或改变原始事实；\n"
        "2. 保留原始归因链中所有关键词（不允许遗漏）；\n"
        "3. 严格三句话结构（事实句 / 归因句 / 建议句），每句以中文句号「。」结尾；\n"
        "4. 不要输出英文、Markdown 标题、表情符号或代码块；\n"
        "5. 目标读者为输血科/ICU 护士长，不要使用法律、医学诊断或刑侦隐喻。\n"
        "\n"
        f"原始归因（不允许改写其事实）：{chain_text}\n"
        f"受控同义词表（仅在此表内做替换）：{', '.join(sorted(SYNONYM_MAP))}\n"
        "\n"
        "请直接输出三句话中文沟通稿，不要附加任何前言或后记。"
    )


# ----------------------------------------------------------------------
# Verifier：受控 prompt 出口的事实保留校验
# ----------------------------------------------------------------------


def extract_keywords(record: ViolationRecord) -> set[str]:
    """从 ``ViolationRecord`` 的**结构化字段**提取事实关键词集合。

    设计要点
    --------

    - 只从 record 的**护士沟通相关**字段抽取：patient_placeholder /
      event_type / current_state / expected_state / expected_states，以及
      data_blank 类下的 ``field``（缺失字段名）。这些是患者 + 流程 + 事件
      三要素，模板骨架内必有。
    - **不**抽取：rule_version / province_id / timestamp / kind（"premature"
      / "out_of_order" 等英文枚举）——这些是审计 / 监管层元数据，模板
      骨架故意不含（护士沟通用中文表述"超前"/"错序"等），由 evidence
      pack 单独留痕。
    - 不从 attribution_chain 切词——后者含大量语气词（"FSM"、"归因"、
      "建议"）属可被受控同义改写的"语气"层，不属"事实"。
    """
    kws: set[str] = set()
    kws.add(record.patient_placeholder)
    # missing 类 event_type = "<<missing>>" 是合成占位，不出现在沟通稿
    if record.kind != "missing":
        kws.add(record.event_type)
    if record.current_state:
        kws.add(record.current_state)
    if record.expected_state:
        kws.add(record.expected_state)
    # ``expected_states`` 是全集合（如 monitoring_loop 后可去的多个
    # 节点），premature / out_of_order 模板只渲染单一 ``expected_state``，
    # 校验只看主期望节点以避免 false-positive。
    # data_blank 类的 field 属"关键字段名"（如 operator_id_placeholder），
    # 是护士必知的事实；timestamp_drift 的 field 含数学符号（"gap=850s >
    # 300s"），非自然语言 token，不纳入自动校验。
    if record.kind == "data_blank":
        ctx = record.template_context()
        fld = ctx.get("field")
        if fld:
            kws.add(fld)
    return {k for k in kws if k}


def assert_keywords_preserved(record: ViolationRecord, llm_output: str) -> None:
    """断言：LLM 输出必须保留 record 的事实关键词（不丢事实）。

    抛出 ``ValueError`` 时调用方应降级为 MockAdapter 输出并记入审计。
    """
    missing = extract_keywords(record) - set(_tokenize(llm_output))
    if missing:
        raise ValueError(
            f"LLM output dropped {len(missing)} fact keyword(s): "
            f"{sorted(missing)[:8]}{'...' if len(missing) > 8 else ''}"
        )


def _tokenize(text: str) -> list[str]:
    """辅助：把字符串切成关键词 token（与 extract_keywords 保持同形）。

    注意：CJK 段与 ASCII 段**分属不同 token**——避免 "之前的crossmatch_done"
    被错误地匹配为单一长 token。空格与 ASCII 标点都视为分隔符。
    """
    import re

    # 切分策略：
    # - 连续 CJK 字符 → 一个 token
    # - 英文/数字/_/- 组成的 identifier → 一个 token（允许 PT-DEMO-001 类）
    # - 单 ASCII 数字（如 "4" "1"）→ 也单独切出（与 kind 编号对齐）
    pattern = re.compile(r"[一-鿿]+|[A-Za-z][A-Za-z0-9_\-]*|[0-9]+")
    return [m for m in pattern.findall(text) if m]


# ----------------------------------------------------------------------
# 同义改写（offline 模式的"语气软化"步骤）
# ----------------------------------------------------------------------


def apply_synonyms(text: str, mapping: dict[str, str] | None = None) -> str:
    """对 ``text`` 应用受控同义词替换。用于 MockAdapter 末尾语气软化。

    默认 mapping 即模块级 ``SYNONYM_MAP``。调用方可注入更小集合做
    "温柔模式/标准模式"切换。
    """
    mapping = mapping or SYNONYM_MAP
    out = text
    # 排序按 key 长度倒序，避免「缺失」被「缺失字段」先匹配后再被
    # 「字段」命中。
    for src in sorted(mapping, key=len, reverse=True):
        dst = mapping[src]
        if src in out:
            out = out.replace(src, dst)
    return out


__all__ = [
    "SYNONYM_MAP",
    "apply_synonyms",
    "assert_keywords_preserved",
    "build_controlled_prompt",
    "extract_keywords",
    "render_skeleton",
]


# 显式导出 Sequence 以方便 typing 引用（避免 ruff F401 误删）
_ = Sequence
