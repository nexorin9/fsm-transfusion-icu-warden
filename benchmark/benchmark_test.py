#!/usr/bin/env python3
"""Tests for run_benchmark.py.

We deliberately avoid pytest so the suite runs on a stock Python
install with no third-party dependencies. Run with::

    python3 benchmark/benchmark_test.py

The tests focus on the *plumbing* (metric layer, plan loading,
aggregation). The end-to-end driver is exercised by
`e2e/run_benchmark_e2e.sh` in task #14, which is the canonical
acceptance run for spec MVP story 3 (FSM_recall ≥ 0.9).
"""
from __future__ import annotations

import json
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import run_benchmark as rb  # noqa: E402


class TestPerSampleMetrics(unittest.TestCase):
    def test_perfect_match(self) -> None:
        declared = {"S1": {"premature"}, "S2": {"missing"}}
        predicted = {"S1": {"premature"}, "S2": {"missing"}}
        m = rb.per_sample_metrics(declared, predicted, ["premature", "missing"])
        agg = rb.aggregate(m)
        self.assertEqual(agg["precision"], 1.0)
        self.assertEqual(agg["recall"], 1.0)
        self.assertEqual(agg["f1"], 1.0)

    def test_no_predictions(self) -> None:
        declared = {"S1": {"premature"}}
        predicted: dict = {"S1": set()}
        m = rb.per_sample_metrics(declared, predicted, ["premature"])
        agg = rb.aggregate(m)
        self.assertEqual(agg["precision"], 0.0)
        self.assertEqual(agg["recall"], 0.0)
        self.assertEqual(agg["f1"], 0.0)

    def test_extra_predictions_count_as_fp(self) -> None:
        declared = {"S1": {"premature"}}
        predicted = {"S1": {"premature", "missing"}}  # missing is FP
        m = rb.per_sample_metrics(declared, predicted, ["premature", "missing"])
        # tp=1 (premature), fp=1 (missing), fn=0
        self.assertEqual(m["tp"], 1)
        self.assertEqual(m["fp"], 1)
        self.assertEqual(m["fn"], 0)
        agg = rb.aggregate(m)
        self.assertEqual(agg["precision"], 0.5)
        self.assertEqual(agg["recall"], 1.0)
        self.assertAlmostEqual(agg["f1"], 2 / 3, places=4)

    def test_undeclared_sample_ignored_in_recall(self) -> None:
        # A sample the detector flagged but no one declared as a
        # violation. The metric layer only iterates over `declared`
        # (recall is the headline metric), so this sample is silently
        # ignored. The benchmark uses this behaviour on purpose: a
        # detector that flags phantom samples is still a worse
        # detector, but we only score against the declared truth set.
        declared: dict = {}
        predicted = {"S1": {"premature"}}
        m = rb.per_sample_metrics(declared, predicted, ["premature"])
        self.assertEqual(m["tp"], 0)
        self.assertEqual(m["fp"], 0)
        self.assertEqual(m["fn"], 0)
        agg = rb.aggregate(m)
        # no declared positives → recall=0, precision=0
        self.assertEqual(agg["recall"], 0.0)
        self.assertEqual(agg["precision"], 0.0)


class TestLoadPlans(unittest.TestCase):
    def test_load_plans_indexed_by_sample_id(self) -> None:
        plans = [
            {"sample_id": "S-premature-001", "declared_kind": "premature"},
            {"sample_id": "S-missing-002", "declared_kind": "missing"},
        ]
        with tempfile.NamedTemporaryFile("w", delete=False, suffix=".json") as fh:
            json.dump(plans, fh)
            path = fh.name
        try:
            declared = rb.load_plans(path)
            self.assertEqual(declared, {
                "ENCD-EX-INJ-S-premature-001": {"premature"},
                "ENCD-EX-INJ-S-missing-002": {"missing"},
            })
        finally:
            os.unlink(path)


class TestAcceptanceGate(unittest.TestCase):
    def test_pass_when_recall_high(self) -> None:
        result = {
            "fsm": {"recall": 0.95},
            "samples": 15,
            "fsm_mode": "cli",
        }
        ok, reason = rb.evaluate_acceptance(result)
        self.assertTrue(ok, reason)
        self.assertIsNone(reason)

    def test_fail_when_recall_low(self) -> None:
        result = {
            "fsm": {"recall": 0.5},
            "samples": 15,
            "fsm_mode": "cli",
        }
        ok, reason = rb.evaluate_acceptance(result)
        self.assertFalse(ok)
        self.assertIn("0.500", reason)
        self.assertIn("0.90", reason)

    def test_fail_when_not_cli(self) -> None:
        result = {
            "fsm": {"recall": 1.0},
            "samples": 15,
            "fsm_mode": "naive-fallback",
        }
        ok, reason = rb.evaluate_acceptance(result)
        self.assertFalse(ok)
        self.assertIn("naive-fallback", reason)

    def test_pass_when_no_samples(self) -> None:
        result = {
            "fsm": {"recall": 0.0},
            "samples": 0,
            "fsm_mode": "cli",
        }
        ok, reason = rb.evaluate_acceptance(result)
        self.assertTrue(ok)
        self.assertEqual(reason, "no samples")


class TestBaselineEndToEnd(unittest.TestCase):
    """A small black-box test: feed a hand-crafted JSONL to the
    baseline and assert the predicted kinds are correct."""

    def test_baseline_detects_late_event_as_premature(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            in_path = os.path.join(d, "events.jsonl")
            with open(in_path, "w") as fh:
                # A premature scenario: blood_issued at position 0.
                fh.write(json.dumps({
                    "encounter_id": "ENCD-EX-INJ-X-1",
                    "event_type": "blood_issued",
                    "patient_placeholder": "<P-EX-X-1>",
                }) + "\n")
            pred = rb.predictions_for_baseline([
                {"encounter_id": "ENCD-EX-INJ-X-1",
                 "event_type": "blood_issued",
                 "patient_placeholder": "<P-EX-X-1>"}
            ], seed=20260708)
            # 100 % sample rate means the late event will be seen.
            self.assertIn("premature", pred["ENCD-EX-INJ-X-1"])


if __name__ == "__main__":
    unittest.main(verbosity=2)
