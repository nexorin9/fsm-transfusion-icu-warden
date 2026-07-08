"""LLM Adapter 三档可插拔实现。

- :class:`MockAdapter` — offline 模式：直接返回 ``apply_synonyms(skeleton)``，
  不调任何外部 LLM。**Phase 4 默认走这一档**，保证 demo / 单元测试
  100% 复现。
- :class:`OllamaAdapter` — 本地 Ollama 7B（如 qwen2.5:7b / llama3.1:8b）。
  失败时自动 fallback 到 MockAdapter 输出。
- :class:`APIAdapter` — 通用 OpenAI-compatible HTTP API（OpenAI / 智谱
  / DeepSeek / 阿里 DashScope 兼容模式等）。失败时同样 fallback。

受控语义
========

所有 Adapter **必须**在 ``rewrite`` 调用结束时满足以下任一条件：

1. LLM 调用成功且 ``assert_keywords_preserved(record, output)`` 通过 → 返
   回 LLM 输出；
2. LLM 调用失败 / 超时 / 关键词缺失 → 降级为 MockAdapter 输出并记入
   ``degrade_reason`` 字段（不抛错，便于审计 / 飞检留痕）。
"""

from __future__ import annotations

import os
import time
from dataclasses import dataclass, field
from typing import Any, Optional, Protocol, runtime_checkable

import requests

from persona import (
    SYNONYM_MAP,
    apply_synonyms,
    assert_keywords_preserved,
    build_controlled_prompt,
    extract_keywords,
)
from schema import ViolationRecord


# ----------------------------------------------------------------------
# Adapter 抽象接口
# ----------------------------------------------------------------------


@runtime_checkable
class Adapter(Protocol):
    """所有 LLM adapter 必须实现的最小接口。

    - :meth:`rewrite` — 接受三句话骨架 + 受控 prompt，输出最终中文
    - :meth:`name` — 返回 adapter 标识（"mock" / "ollama" / "api"），
      用于 evidence pack 与 React Flow 侧标注
    """

    def rewrite(self, skeleton: str, prompt: str, record: ViolationRecord) -> "AdapterResult": ...

    def name(self) -> str: ...


# ----------------------------------------------------------------------
# 统一返回结构
# ----------------------------------------------------------------------


@dataclass
class AdapterResult:
    """Adapter 输出 + 审计留痕。

    - :attr:`text` — 最终中文沟通稿
    - :attr:`source` — "mock"/"llm" 二选一（mock 含 fallback 路径）
    - :attr:`degrade_reason` — 若降级，写明原因（"timeout" / "missing_keywords" 等）
    - :attr:`latency_ms` — 端到端耗时（MockAdapter ≈ 0ms）
    """

    text: str
    source: str
    adapter_name: str
    degrade_reason: str = ""
    latency_ms: float = 0.0
    extra: dict[str, Any] = field(default_factory=dict)

    @property
    def is_degraded(self) -> bool:
        return self.source != "llm" or bool(self.degrade_reason)


# ----------------------------------------------------------------------
# MockAdapter —— offline 模式
# ----------------------------------------------------------------------


class MockAdapter:
    """离线 Adapter：不做任何外部调用。

    行为：``rewrite(skeleton, _, _)`` 返回 ``apply_synonyms(skeleton)``，
    即"模板骨架 + 受控同义替换"。这一档是 spec.md MVP 验收故事的
    默认路径——任何 demo / 单测都跑这一档，零网络、零密钥。
    """

    def __init__(self, synonyms: dict[str, str] | None = None) -> None:
        self._synonyms = synonyms or SYNONYM_MAP

    def name(self) -> str:
        return "mock"

    def rewrite(
        self, skeleton: str, prompt: str, record: ViolationRecord
    ) -> AdapterResult:
        started = time.perf_counter()
        text = apply_synonyms(skeleton, self._synonyms)
        # MockAdapter 必须保证关键词保留（否则模板骨架本身就有 bug）
        try:
            assert_keywords_preserved(record, text)
            degrade_reason = ""
        except ValueError as exc:
            degrade_reason = f"mock_skeleton_missing_keywords: {exc}"
        return AdapterResult(
            text=text,
            source="mock",
            adapter_name=self.name(),
            degrade_reason=degrade_reason,
            latency_ms=(time.perf_counter() - started) * 1000.0,
        )


# ----------------------------------------------------------------------
# OllamaAdapter —— 本地 7B
# ----------------------------------------------------------------------


class OllamaAdapter:
    """本地 Ollama 7B Adapter（如 qwen2.5:7b / llama3.1:8b）。

    默认 base URL: ``http://127.0.0.1:11434``（Ollama 默认端口）。
    模型名: 通过环境变量 ``FSM_WARDEN_OLLAMA_MODEL`` 覆盖，默认
    ``qwen2.5:7b``。
    """

    DEFAULT_BASE_URL = "http://127.0.0.1:11434"
    DEFAULT_MODEL = "qwen2.5:7b"
    DEFAULT_TIMEOUT_S = 30.0

    def __init__(
        self,
        base_url: str | None = None,
        model: str | None = None,
        timeout_s: float | None = None,
        mock_fallback: MockAdapter | None = None,
    ) -> None:
        self._base_url = (
            base_url or os.environ.get("FSM_WARDEN_OLLAMA_URL") or self.DEFAULT_BASE_URL
        ).rstrip("/")
        self._model = (
            model or os.environ.get("FSM_WARDEN_OLLAMA_MODEL") or self.DEFAULT_MODEL
        )
        self._timeout = timeout_s or self.DEFAULT_TIMEOUT_S
        self._fallback = mock_fallback or MockAdapter()

    def name(self) -> str:
        return "ollama"

    def rewrite(
        self, skeleton: str, prompt: str, record: ViolationRecord
    ) -> AdapterResult:
        started = time.perf_counter()
        url = f"{self._base_url}/api/generate"
        payload = {
            "model": self._model,
            "prompt": prompt,
            "stream": False,
            "options": {
                "temperature": 0.2,        # 越低越"只改语气不增事实"
                "top_p": 0.9,
                "num_predict": 320,         # 三句话 ~120 中文字符即可
            },
        }
        try:
            resp = requests.post(url, json=payload, timeout=self._timeout)
            resp.raise_for_status()
            llm_text = (resp.json().get("response") or "").strip()
            if not llm_text:
                raise RuntimeError("empty LLM response")
            # 关键词事实保留校验
            try:
                assert_keywords_preserved(record, llm_text)
            except ValueError as exc:
                raise RuntimeError(f"keyword_preservation_failed: {exc}") from exc
            return AdapterResult(
                text=llm_text,
                source="llm",
                adapter_name=self.name(),
                latency_ms=(time.perf_counter() - started) * 1000.0,
                extra={"model": self._model, "url": self._base_url},
            )
        except (requests.RequestException, RuntimeError, ValueError) as exc:
            # 任何失败：降级为 MockAdapter
            fallback = self._fallback.rewrite(skeleton, prompt, record)
            return AdapterResult(
                text=fallback.text,
                source="mock",
                adapter_name=self.name(),
                degrade_reason=f"ollama_fallback: {type(exc).__name__}: {exc}",
                latency_ms=(time.perf_counter() - started) * 1000.0,
                extra={"model": self._model, "url": self._base_url, "error": str(exc)},
            )


# ----------------------------------------------------------------------
# APIAdapter —— OpenAI-compatible HTTP API
# ----------------------------------------------------------------------


class APIAdapter:
    """通用 OpenAI-compatible Adapter（OpenAI / 智谱 / DeepSeek / DashScope 等）。

    默认按 OpenAI chat completions 协议：``POST {base_url}/chat/completions``。
    鉴权: ``Authorization: Bearer {api_key}``。
    """

    DEFAULT_BASE_URL = "https://api.openai.com/v1"
    DEFAULT_MODEL = "gpt-4o-mini"
    DEFAULT_TIMEOUT_S = 30.0

    def __init__(
        self,
        base_url: str | None = None,
        api_key: str | None = None,
        model: str | None = None,
        timeout_s: float | None = None,
        mock_fallback: MockAdapter | None = None,
    ) -> None:
        self._base_url = (
            base_url or os.environ.get("FSM_WARDEN_API_BASE_URL") or self.DEFAULT_BASE_URL
        ).rstrip("/")
        self._api_key = api_key or os.environ.get("FSM_WARDEN_API_KEY") or ""
        self._model = (
            model or os.environ.get("FSM_WARDEN_API_MODEL") or self.DEFAULT_MODEL
        )
        self._timeout = timeout_s or self.DEFAULT_TIMEOUT_S
        self._fallback = mock_fallback or MockAdapter()

    def name(self) -> str:
        return "api"

    def rewrite(
        self, skeleton: str, prompt: str, record: ViolationRecord
    ) -> AdapterResult:
        started = time.perf_counter()
        url = f"{self._base_url}/chat/completions"
        headers = {"Content-Type": "application/json"}
        if self._api_key:
            headers["Authorization"] = f"Bearer {self._api_key}"
        payload = {
            "model": self._model,
            "messages": [
                {"role": "system", "content": "你是临床沟通助手，受控改写、不增事实。"},
                {"role": "user", "content": prompt},
            ],
            "temperature": 0.2,
            "max_tokens": 320,
        }
        try:
            if not self._api_key:
                raise RuntimeError("no api_key configured (set FSM_WARDEN_API_KEY)")
            resp = requests.post(url, json=payload, headers=headers, timeout=self._timeout)
            resp.raise_for_status()
            data = resp.json()
            llm_text = (
                (data.get("choices") or [{}])[0]
                .get("message", {})
                .get("content", "")
                .strip()
            )
            if not llm_text:
                raise RuntimeError("empty LLM response")
            try:
                assert_keywords_preserved(record, llm_text)
            except ValueError as exc:
                raise RuntimeError(f"keyword_preservation_failed: {exc}") from exc
            return AdapterResult(
                text=llm_text,
                source="llm",
                adapter_name=self.name(),
                latency_ms=(time.perf_counter() - started) * 1000.0,
                extra={
                    "model": self._model,
                    "url": self._base_url,
                    "usage": data.get("usage", {}),
                },
            )
        except (requests.RequestException, RuntimeError, ValueError) as exc:
            fallback = self._fallback.rewrite(skeleton, prompt, record)
            return AdapterResult(
                text=fallback.text,
                source="mock",
                adapter_name=self.name(),
                degrade_reason=f"api_fallback: {type(exc).__name__}: {exc}",
                latency_ms=(time.perf_counter() - started) * 1000.0,
                extra={"model": self._model, "url": self._base_url, "error": str(exc)},
            )


# ----------------------------------------------------------------------
# 工厂
# ----------------------------------------------------------------------


def default_adapter() -> Adapter:
    """按环境变量选择默认 Adapter。

    优先级：``FSM_WARDEN_LLM_BACKEND=ollama|api|mock`` 显式指定 → 否则
    API 有 key 走 api → 否则走 mock（offline 默认）。

    该工厂用于 evidence 包导出、Phase 4 demo 闭环脚本与 React Flow
    服务端 SSR（如果有）。
    """
    backend = (os.environ.get("FSM_WARDEN_LLM_BACKEND") or "").strip().lower()
    if backend == "ollama":
        return OllamaAdapter()
    if backend == "api":
        return APIAdapter()
    if os.environ.get("FSM_WARDEN_API_KEY"):
        return APIAdapter()
    return MockAdapter()


__all__ = [
    "Adapter",
    "AdapterResult",
    "APIAdapter",
    "MockAdapter",
    "OllamaAdapter",
    "default_adapter",
]
