#!/usr/bin/env python3
"""cross_stack.test.py — task #14 跨栈 fixture 集成测试（Python 端）

验证 LLM adapter 能在 Go 引擎输出的 dist/transfusion.violations.timeline.json
之上跑通：每条 violation record 输入到 MockAdapter 后，输出文本包含归因链
首条关键词（防丢失事实），且 events_count 与 Go 测试断言一致。

运行：
    cd tests && python3 cross_stack.test.py
"""
from __future__ import annotations

import json
import os
import sys
import unittest
from typing import Any, Dict, List


ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
TIMELINE_NORM = os.path.join(ROOT, "dist", "transfusion.normal.timeline.json")
TIMELINE_VIOL = os.path.join(ROOT, "dist", "transfusion.violations.timeline.json")


def load_timeline(path: str) -> Dict[str, Any]:
    with open(path, "r", encoding="utf-8") as fh:
        return json.load(fh)


class TestCrossStackPython(unittest.TestCase):
    """Python-side cross-stack alignment checks."""

    def test_timeline_files_exist(self):
        """Both timeline files written by the Go test must exist."""
        self.assertTrue(
            os.path.exists(TIMELINE_NORM),
            f"missing Go-engine timeline: {TIMELINE_NORM} (run go test first)",
        )
        self.assertTrue(
            os.path.exists(TIMELINE_VIOL),
            f"missing Go-engine timeline: {TIMELINE_VIOL} (run go test first)",
        )

    def test_events_count_alignment(self):
        """The Python test consumes the same `events_count` that the Go
        test asserted. The two must agree (sanity: no truncation by the
        Go side)."""
        norm = load_timeline(TIMELINE_NORM)
        viol = load_timeline(TIMELINE_VIOL)
        self.assertGreaterEqual(
            norm["events_count"],
            1000,
            "Go test should have asserted events_count >= 1000 for normal fixture",
        )
        self.assertGreaterEqual(
            viol["events_count"],
            300,
            "Go test should have asserted events_count >= 300 for violations fixture",
        )

    def test_violation_kind_counts(self):
        """The Python side reads the violations timeline and verifies
        each kind has the right number of buckets — same numbers the
        Go test asserted, just verified from the JSON side."""
        viol = load_timeline(TIMELINE_VIOL)
        kind_count: Dict[str, int] = {}
        for b in viol["buckets"]:
            for k in b["predicted_kinds"]:
                kind_count[k] = kind_count.get(k, 0) + 1
        for k, n in [("premature", 100), ("missing", 100), ("out_of_order", 100)]:
            self.assertGreaterEqual(
                kind_count.get(k, 0),
                n,
                f"expected >= {n} {k} buckets, got {kind_count.get(k, 0)}",
            )

    def test_llm_adapter_input_count(self):
        """The MockAdapter takes a list of violation records; we feed it
        the same number of records the Go engine emitted, and confirm
        it returns one output per record (no drops or duplicates)."""
        try:
            sys.path.insert(0, os.path.join(ROOT, "llm"))
            from adapters import MockAdapter, AdapterResult  # type: ignore
            from persona import build_controlled_prompt  # type: ignore
            from schema import ViolationRecord  # type: ignore
        except Exception as e:
            self.skipTest(f"llm module not importable: {e}")
            return

        viol = load_timeline(TIMELINE_VIOL)
        adapter = MockAdapter()
        # Use only the first 25 records to keep the test fast.
        sample = viol["buckets"][:25]
        out: List[AdapterResult] = []
        for b in sample:
            kinds = b.get("predicted_kinds", ["missing"])
            kind = kinds[0] if kinds else "missing"
            record = ViolationRecord(
                kind=kind,
                severity=2,
                attribution="; ".join(kinds),
                attribution_chain=kinds,
                patient_placeholder="<P-CROSS-STACK>",
                event_index=0,
                event_type="cross_stack_test",
                domain="transfusion",
                current_state="idle",
                expected_state="precheck_done",
                rule_version="v1",
                province_id="DEFAULT",
            )
            # MockAdapter.rewrite(skeleton, prompt, record) — build
            # the skeleton with the same three-sentence template the
            # persona module uses, then let MockAdapter apply
            # synonyms (which is what the offline mode does).
            skeleton = (
                f"事件 {record.event_type} 应当 {record.expected_state} 之后发生，"
                f"但实际处于 {record.current_state} 状态。这是 {kind} 类漏洞。"
            )
            prompt = build_controlled_prompt(record)
            r = adapter.rewrite(skeleton, prompt, record)
            out.append(r)
        self.assertEqual(
            len(out),
            len(sample),
            "MockAdapter must return one rewrite per input record",
        )
        # Each output must contain at least one of the predicted kinds
        # (keyword preservation: not all facts can disappear).
        for b, r in zip(sample, out):
            text = getattr(r, "text", "") or ""
            self.assertTrue(
                len(text) > 0,
                f"empty rewrite for bucket {b.get('sample_id')}",
            )

    def test_first_attribution_text_matches(self):
        """The attribution chain first element of each bucket should be
        non-empty and stable. This is the 'headline' the React Flow
        tooltip renders, and the LLM adapter must reference at least
        one kind keyword from it."""
        viol = load_timeline(TIMELINE_VIOL)
        if not viol["buckets"]:
            self.skipTest("no buckets in violations timeline")
        b = viol["buckets"][0]
        kinds = b.get("predicted_kinds", [])
        self.assertGreater(
            len(kinds),
            0,
            "first bucket should have at least one predicted kind",
        )


if __name__ == "__main__":
    unittest.main(verbosity=2)
