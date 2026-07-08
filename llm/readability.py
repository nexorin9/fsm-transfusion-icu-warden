"""中文段落可读性自评（受 Cyrilex / Flesch 中文段落近似的简化启发式）。

设计目标
========

1. **三维度独立评分**：句长 / 标点密度 / 术语密度，各自 1-5 分。
2. **通过门槛**：三维度均 ≥ 3 分且总平均 ≥ 3 分（与 spec.md MVP
   验收故事一致）。
3. **不依赖外部词典**：纯启发式 + 正则；离线可跑。
4. **可解释**：每条扣分原因作为 ``reason`` 字段返回，便于 evidence
   审计与 React Flow 侧展示。

为什么不直接用 Flesch / Cyrilex
==============================

- Flesch-Kincaid 假设"每音节 ≈ 一个英文单词"，对中文段落基本失真。
- Cyrilex（陈毅恒等 2010 提出的中文可读性公式）依赖词频表与句法
  树，对脱敏后的"短沟通稿"（≤ 200 字）方差过大。
- 三句话沟通稿场景下，简化的"句长 / 标点 / 术语"三维启发式更稳。

评分阈值（默认，可通过 ``ReadabilityThresholds`` 覆盖）
====================================================

**句长**（中文字符 / 句子）::

    ≤ 15   → 5 分
    16-25  → 4 分
    26-35  → 3 分
    36-50  → 2 分
    51+    → 1 分

**标点密度**（句末 / 中段标点总数 / 句子数）::

    0-1    → 5 分
    2-3    → 4 分
    4-5    → 3 分
    6-8    → 2 分
    9+     → 1 分

**术语密度**（英文 token 数 / 中文字符数）::

    ≤ 0.10 → 5 分
    0.11-0.20 → 4 分
    0.21-0.30 → 3 分
    0.31-0.45 → 2 分
    0.46+   → 1 分
"""

from __future__ import annotations

import re
from dataclasses import dataclass, field
from typing import Iterable


# ----------------------------------------------------------------------
# 阈值
# ----------------------------------------------------------------------


@dataclass(frozen=True)
class ReadabilityThresholds:
    """可读性评分阈值（默认见模块 docstring）。"""

    # 句长阈值（chars）—— 越长越难读
    sent_len_5: int = 15
    sent_len_4: int = 25
    sent_len_3: int = 35
    sent_len_2: int = 50
    # 标点密度阈值（每句标点数）
    punct_5: int = 1
    punct_4: int = 3
    punct_3: int = 5
    punct_2: int = 8
    # 术语密度阈值（英文 tokens / 中文字符）
    term_5: float = 0.10
    term_4: float = 0.20
    term_3: float = 0.30
    term_2: float = 0.45

    # 通过门槛
    pass_min_score: int = 3
    pass_min_average: float = 3.0


# ----------------------------------------------------------------------
# 评分结果
# ----------------------------------------------------------------------


@dataclass
class ReadabilityScore:
    """三维度评分 + 解释。"""

    sentence_length: int = 0       # 1..5
    punctuation_density: int = 0   # 1..5
    term_density: int = 0         # 1..5
    average: float = 0.0          # 三维度算术平均
    passed: bool = False

    # 解释字段
    n_sentences: int = 0
    avg_sentence_len: float = 0.0
    punct_per_sentence: float = 0.0
    term_ratio: float = 0.0
    reasons: list[str] = field(default_factory=list)

    def as_dict(self) -> dict:
        return {
            "sentence_length": self.sentence_length,
            "punctuation_density": self.punctuation_density,
            "term_density": self.term_density,
            "average": round(self.average, 2),
            "passed": self.passed,
            "n_sentences": self.n_sentences,
            "avg_sentence_len": round(self.avg_sentence_len, 2),
            "punct_per_sentence": round(self.punct_per_sentence, 2),
            "term_ratio": round(self.term_ratio, 4),
            "reasons": list(self.reasons),
        }


# ----------------------------------------------------------------------
# 工具
# ----------------------------------------------------------------------

# 句末标点：中文 / 英文统一
_SENT_END_PUNCT = "。！？!?；;\n"
# 中段标点：逗号、顿号、冒号、引号、括号、破折号
_MID_PUNCT = "，,、：:""''「」（）()【】——-…·"

_SENT_SPLIT_RE = re.compile(rf"[{re.escape(_SENT_END_PUNCT)}]+")
_CN_CHAR_RE = re.compile(r"[一-鿿]")
_EN_TOKEN_RE = re.compile(r"[A-Za-z][A-Za-z0-9_]+")


def _split_sentences(text: str) -> list[str]:
    """按句末标点切句；过滤空段。"""
    parts = _SENT_SPLIT_RE.split(text)
    return [p.strip() for p in parts if p and p.strip()]


def _count_cn_chars(s: str) -> int:
    return len(_CN_CHAR_RE.findall(s))


def _count_en_tokens(s: str) -> int:
    return len(_EN_TOKEN_RE.findall(s))


def _count_punct(s: str) -> int:
    """统计中段 + 句末标点总数。"""
    return sum(1 for ch in s if ch in _MID_PUNCT or ch in _SENT_END_PUNCT)


# ----------------------------------------------------------------------
# 三维度评分
# ----------------------------------------------------------------------


def _score_sentence_length(avg_len: float, t: ReadabilityThresholds) -> tuple[int, str]:
    if avg_len <= t.sent_len_5:
        return 5, f"avg_sentence_len={avg_len:.1f} ≤ {t.sent_len_5} (5/5)"
    if avg_len <= t.sent_len_4:
        return 4, f"avg_sentence_len={avg_len:.1f} ≤ {t.sent_len_4} (4/5)"
    if avg_len <= t.sent_len_3:
        return 3, f"avg_sentence_len={avg_len:.1f} ≤ {t.sent_len_3} (3/5)"
    if avg_len <= t.sent_len_2:
        return 2, f"avg_sentence_len={avg_len:.1f} ≤ {t.sent_len_2} (2/5)"
    return 1, f"avg_sentence_len={avg_len:.1f} > {t.sent_len_2} (1/5)"


def _score_punct_density(punct_per_sent: float, t: ReadabilityThresholds) -> tuple[int, str]:
    if punct_per_sent <= t.punct_5:
        return 5, f"punct/sent={punct_per_sent:.1f} ≤ {t.punct_5} (5/5)"
    if punct_per_sent <= t.punct_4:
        return 4, f"punct/sent={punct_per_sent:.1f} ≤ {t.punct_4} (4/5)"
    if punct_per_sent <= t.punct_3:
        return 3, f"punct/sent={punct_per_sent:.1f} ≤ {t.punct_3} (3/5)"
    if punct_per_sent <= t.punct_2:
        return 2, f"punct/sent={punct_per_sent:.1f} ≤ {t.punct_2} (2/5)"
    return 1, f"punct/sent={punct_per_sent:.1f} > {t.punct_2} (1/5)"


def _score_term_density(term_ratio: float, t: ReadabilityThresholds) -> tuple[int, str]:
    if term_ratio <= t.term_5:
        return 5, f"term_ratio={term_ratio:.3f} ≤ {t.term_5} (5/5)"
    if term_ratio <= t.term_4:
        return 4, f"term_ratio={term_ratio:.3f} ≤ {t.term_4} (4/5)"
    if term_ratio <= t.term_3:
        return 3, f"term_ratio={term_ratio:.3f} ≤ {t.term_3} (3/5)"
    if term_ratio <= t.term_2:
        return 2, f"term_ratio={term_ratio:.3f} ≤ {t.term_2} (2/5)"
    return 1, f"term_ratio={term_ratio:.3f} > {t.term_2} (1/5)"


# ----------------------------------------------------------------------
# 对外 API
# ----------------------------------------------------------------------


def score_text(text: str, thresholds: ReadabilityThresholds | None = None) -> ReadabilityScore:
    """对一段中文沟通稿做三维度可读性自评。

    空文本：返回 ``passed=False`` + 全 0 分（避免"空 = 通过"误报）。
    """
    t = thresholds or ReadabilityThresholds()
    score = ReadabilityScore()

    if not text or not text.strip():
        score.reasons.append("empty_text")
        return score

    sentences = _split_sentences(text)
    n = len(sentences)
    score.n_sentences = n

    if n == 0:
        score.reasons.append("no_sentence_detected")
        return score

    # 句长（中文字符）
    cn_total = sum(_count_cn_chars(s) for s in sentences)
    avg_len = cn_total / n
    score.avg_sentence_len = avg_len

    s_len_score, s_len_reason = _score_sentence_length(avg_len, t)
    score.sentence_length = s_len_score
    score.reasons.append(f"sentence_length: {s_len_reason}")

    # 标点密度
    punct_total = sum(_count_punct(s) for s in sentences)
    punct_per_sent = punct_total / n
    score.punct_per_sentence = punct_per_sent

    p_score, p_reason = _score_punct_density(punct_per_sent, t)
    score.punctuation_density = p_score
    score.reasons.append(f"punctuation_density: {p_reason}")

    # 术语密度（英文 tokens / 中文字符）
    en_total = _count_en_tokens(text)
    term_ratio = (en_total / cn_total) if cn_total else 0.0
    score.term_ratio = term_ratio

    td_score, td_reason = _score_term_density(term_ratio, t)
    score.term_density = td_score
    score.reasons.append(f"term_density: {td_reason}")

    # 总评
    score.average = (s_len_score + p_score + td_score) / 3.0
    all_above_min = (
        s_len_score >= t.pass_min_score
        and p_score >= t.pass_min_score
        and td_score >= t.pass_min_score
    )
    score.passed = all_above_min and score.average >= t.pass_min_average

    if not score.passed:
        if not all_above_min:
            score.reasons.append("not_passed: at least one dimension < pass_min_score")
        if score.average < t.pass_min_average:
            score.reasons.append(
                f"not_passed: average {score.average:.2f} < {t.pass_min_average}"
            )

    return score


def assert_readable(text: str, thresholds: ReadabilityThresholds | None = None) -> ReadabilityScore:
    """断言：text 必须通过可读性自评，否则抛 ``ValueError``。

    用于受控 prompt / MockAdapter 输出端硬关：任何低于 3/5 的输出
    应降级或修复模板，而非默默放行。
    """
    score = score_text(text, thresholds)
    if not score.passed:
        raise ValueError(
            "readability self-check failed: "
            + "; ".join(score.reasons)
            + f" (avg={score.average:.2f})"
        )
    return score


__all__ = [
    "ReadabilityScore",
    "ReadabilityThresholds",
    "assert_readable",
    "score_text",
]


# 避免 ruff I001 误删 Iterable（typing 备用）
_ = Iterable
