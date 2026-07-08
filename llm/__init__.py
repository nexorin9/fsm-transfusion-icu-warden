"""fsm-warden 临床翻译层（persona_lib）。

公开 API 概览
============

- :func:`persona.render_skeleton` —— 离线模式三句话骨架（不调 LLM）
- :func:`persona.build_controlled_prompt` —— 喂给真 LLM 的受控 prompt
- :func:`persona.assert_keywords_preserved` —— LLM 输出事实保留校验
- :func:`persona.apply_synonyms` —— 受控同义改写（MockAdapter 末尾语气软化）
- :class:`schema.ViolationRecord` —— 与 Go ``violation.Violation`` 字节对齐的
  pydantic 数据契约
- :mod:`adapters` —— MockAdapter / OllamaAdapter / APIAdapter 三档可插拔实现
- :mod:`readability` —— 中文段落可读性自评（句长 / 标点密度 / 术语密度）

使用建议
========

离线/默认（推荐）::

    from persona_lib import ViolationRecord, MockAdapter, render_skeleton
    record = ViolationRecord.model_validate_json(go_engine_output_line)
    text = MockAdapter().render(render_skeleton(record))

云端 LLM::

    from persona_lib import (
        ViolationRecord, APIAdapter, render_skeleton, build_controlled_prompt,
    )
    adapter = APIAdapter(base_url="https://api.openai.com/v1", api_key="sk-...")
    record = ViolationRecord.model_validate_json(go_engine_output_line)
    skeleton = render_skeleton(record)
    final = adapter.rewrite(skeleton, build_controlled_prompt(record))
    # verifier 防事实丢失
    assert_keywords_preserved(record, final)
"""

from __future__ import annotations

import os
import sys

# 兼容两种调用方式：
#   1. ``from llm import ...`` （pytest 从父目录运行）
#   2. ``python -m pytest llm/persona_test.py``（同上）
#   3. ``cd llm && pytest persona_test.py``（pytest 在包内运行）
#
# 后两种情况下，``persona``/``schema``/``adapters``/``readability`` 是
# 顶层模块（无父包），因此 ``__init__.py`` 把自身目录加入 sys.path，
# 使子模块可以"绝对导入"形式互访。
_PKG_DIR = os.path.dirname(os.path.abspath(__file__))
if _PKG_DIR not in sys.path:
    sys.path.insert(0, _PKG_DIR)

from persona import (  # noqa: E402
    SYNONYM_MAP,
    apply_synonyms,
    assert_keywords_preserved,
    build_controlled_prompt,
    extract_keywords,
    render_skeleton,
)
from readability import ReadabilityScore, score_text  # noqa: E402
from schema import (  # noqa: E402
    DOMAIN_VALUES,
    KIND_VALUES,
    SEVERITY_VALUES,
    ViolationRecord,
)

import adapters  # noqa: E402

# 兼容旧名（与 spec.md M8 段落中的命名一致）
MockAdapter = adapters.MockAdapter
OllamaAdapter = adapters.OllamaAdapter
APIAdapter = adapters.APIAdapter
default_adapter = adapters.default_adapter

__all__ = [
    "APIAdapter",
    "DOMAIN_VALUES",
    "KIND_VALUES",
    "MockAdapter",
    "OllamaAdapter",
    "ReadabilityScore",
    "SEVERITY_VALUES",
    "SYNONYM_MAP",
    "ViolationRecord",
    "adapters",
    "apply_synonyms",
    "assert_keywords_preserved",
    "build_controlled_prompt",
    "default_adapter",
    "extract_keywords",
    "render_skeleton",
    "score_text",
]
