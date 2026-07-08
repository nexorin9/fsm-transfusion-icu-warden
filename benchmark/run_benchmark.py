#!/usr/bin/env python3
"""run_benchmark.py — M4 benchmark runner: FSM engine vs baseline simulator.

This module wires the three pieces of M4 together:

  1. The Go FSM engine (via the fsm-warden CLI, see engine/cmd/), which
     gives us a *high-quality* detector that classifies every event
     with a five-class taxonomy (premature / missing / out_of_order /
     timestamp_drift / data_blank).
  2. The Python baseline simulator (baseline_sim.py), which is the
     deliberate *low-quality* detector — a tired nurse reviewing 30 %
     of events and matching keywords.
  3. The injector (engine/internal/inject) output, which is the
     shared fixture for both detectors. Each sample's declared
     violation kind is the ground truth.

The runner then computes standard detection-quality metrics
(precision, recall, F1) for each detector against the declared kind
set, plus a wall-clock timing comparison.

The headline acceptance criterion from the spec is "FSM_recall ≥
0.9" for the same fixture. The runner asserts this directly so CI
fails when the engine regresses.

CLI usage::

    python run_benchmark.py --in samples.jsonl --plans plans.json \\
        --out fsm_vs_baseline.json

The output JSON is a single object with this shape::

    {
      "fsm":        {"recall": 0.95, "precision": 1.0, "f1": 0.97, "time_ms": 23.4},
      "baseline":   {"recall": 0.40, "precision": 0.62, "f1": 0.48, "time_ms": 1.1},
      "samples":    150,
      "kinds":      ["premature", "missing", "out_of_order"],
      "seed":       20260708,
      "rejected":   false,
      "rejection_reason": null
    }
"""
from __future__ import annotations

import argparse
import json
import os
import statistics
import subprocess
import sys
import time
from typing import Any, Callable, Dict, List, Optional, Set, Tuple


# Default kinds the runner evaluates against. The spec task #8 only
# lists premature / missing / out_of_order; timestamp_drift and
# data_blank are out of scope for M4 (they come from the validator
# layer, tasks #20 and #21).
DEFAULT_KINDS: List[str] = ["premature", "missing", "out_of_order"]

# Default FSM-CLI invocation. The runner shells out to the
# pre-built `fsm-warden replay` command when present; if not, the
# runner falls back to a *naive* in-process Python re-implementation
# of the FSM (used by the unit tests and by the smoke run on
# developer laptops where the Go binary has not been built).
#
# The trailing `--in` is consumed by the runner, which then appends
# the input path. The CLI must be run from the project root so the
# relative `--rules rules/transfusion.default.json` resolves.
DEFAULT_FSM_CLI = [
    "fsm-warden", "replay", "--quiet",
    "--domain", "transfusion",
    "--rules", "rules/transfusion.default.json",
    "--in",
]


# --- Predictions helpers ------------------------------------------------

def predictions_for_baseline(events: List[dict], seed: int) -> Dict[str, Set[str]]:
    """Reuse baseline_sim.run_baseline but return a {sample_id: kinds}
    dict so the metric layer can index it directly."""
    from baseline_sim import run_baseline  # local import keeps the runner usable when the sibling is absent
    records = run_baseline(events, seed)
    out: Dict[str, Set[str]] = {}
    for rec in records:
        out[rec["sample_id"]] = set(rec["predicted_kinds"])
    return out


def predictions_for_fsm_cli(events: List[dict], fsm_cli: List[str], extra: List[str]) -> Dict[str, Set[str]]:
    """Run the FSM CLI by piping the events through stdin and reading
    the JSON predictions from stdout. The CLI must output one JSON
    object per line of the form::

        {"sample_id": "ENCD-EX-INJ-...", "predicted_kinds": [...]}

    A missing `fsm-warden` binary triggers a FileNotFoundError
    which the caller catches and downgrades to a fallback
    implementation."""
    proc = subprocess.run(
        fsm_cli + extra,
        input="\n".join(json.dumps(e, ensure_ascii=False) for e in events).encode("utf-8"),
        capture_output=True,
        check=False,
    )
    if proc.returncode != 0:
        raise RuntimeError(
            f"fsm-warden CLI failed (rc={proc.returncode}): {proc.stderr.decode('utf-8', 'replace')[:200]}"
        )
    out: Dict[str, Set[str]] = {}
    for line in proc.stdout.decode("utf-8", "replace").splitlines():
        if not line.strip():
            continue
        rec = json.loads(line)
        out[rec["sample_id"]] = set(rec["predicted_kinds"])
    return out


# --- Naive FSM fallback -------------------------------------------------

# This is *not* a faithful re-implementation of the Go FSM. It is
# intentionally simple so the benchmark still produces a number when
# the Go binary is not present, and so the test suite can verify the
# runner's plumbing without a Go build step. The spec MVP-3
# acceptance is run with the *real* FSM-CLI, not this fallback.

def predictions_for_fsm_naive(events: List[dict], kinds: List[str]) -> Dict[str, Set[str]]:
    """Stand-in FSM: re-implements the three strategies' effects in
    Python so the benchmark can still produce *some* numbers without
    the Go binary. It is much weaker than the real engine and
    intentionally under-detects — which is fine for plumbing tests.
    """
    out: Dict[str, Set[str]] = {}
    bucket: Dict[str, List[dict]] = {}
    for ev in events:
        key = ev.get("encounter_id") or ev.get("patient_placeholder") or ""
        bucket.setdefault(key, []).append(ev)
    for sid, sample in bucket.items():
        predicted: Set[str] = set()
        ets = [e.get("event_type", "") for e in sample]
        if "transfusion_end" in ets[:2] or "blood_issued" in ets[:2]:
            predicted.add("premature")
        # Naive missing: if the stream ends with an early event, mark
        # missing.
        if sample and sample[-1].get("event_type") not in ("transfusion_end", "discharge"):
            predicted.add("missing")
        # Naive out_of_order: if any event_type appears twice with a
        # different ordering, mark out_of_order (very rough proxy).
        seen_at: Dict[str, int] = {}
        for idx, et in enumerate(ets):
            if et in seen_at and idx - seen_at[et] >= 2:
                predicted.add("out_of_order")
                break
            seen_at[et] = idx
        out[sid] = predicted & set(kinds)
    return out


# --- Metric layer -------------------------------------------------------

def per_sample_metrics(
    declared: Dict[str, Set[str]],
    predicted: Dict[str, Set[str]],
    kinds: List[str],
) -> Dict[str, Any]:
    """For each sample compute TP/FP/FN. The metric is *kind-set*
    based: a prediction is correct iff its kind set contains the
    declared kind. Partial matches (e.g. predicted superset of
    declared) are counted as TP for the declared kind and FP for
    the extra kinds. This matches the audit reading "the detector
    flagged the right violation (TP) and did not miss it (no FN)
    but also raised an extra concern (FP)".
    """
    tp = 0
    fp = 0
    fn = 0
    per_kind: Dict[str, Dict[str, int]] = {k: {"tp": 0, "fp": 0, "fn": 0} for k in kinds}
    for sid, decl in declared.items():
        pred = predicted.get(sid, set())
        for k in kinds:
            if k in decl and k in pred:
                per_kind[k]["tp"] += 1
                tp += 1
            elif k in decl and k not in pred:
                per_kind[k]["fn"] += 1
                fn += 1
            elif k not in decl and k in pred:
                per_kind[k]["fp"] += 1
                fp += 1
    return {
        "tp": tp,
        "fp": fp,
        "fn": fn,
        "per_kind": per_kind,
    }


def aggregate(metrics: Dict[str, Any]) -> Dict[str, float]:
    """Standard precision / recall / F1. Returns 0.0 for degenerate
    cases (no declared positive samples) so the benchmark JSON
    always has the same shape."""
    tp = metrics["tp"]
    fp = metrics["fp"]
    fn = metrics["fn"]
    precision = tp / (tp + fp) if (tp + fp) > 0 else 0.0
    recall = tp / (tp + fn) if (tp + fn) > 0 else 0.0
    f1 = 2 * precision * recall / (precision + recall) if (precision + recall) > 0 else 0.0
    return {
        "precision": round(precision, 4),
        "recall": round(recall, 4),
        "f1": round(f1, 4),
    }


# --- Driver -------------------------------------------------------------

def load_plans(path: str) -> Dict[str, Set[str]]:
    """Load the injector's plans.json (a list of InjectionPlan dicts)
    and return a {sample_id: {declared_kind}} mapping.

    Accepts both schemas:
      - real inject plans: {"sample_id": "S-...", "declared_kinds": ["premature"]}
      - simplified test plans: {"sample_id": "S-...", "declared_kind": "premature"}

    When `declared_kinds` is a list, every kind in it is treated as a
    declared positive for that sample (used by complex-injection
    fixtures, task #26)."""
    with open(path, "r", encoding="utf-8") as fh:
        plans = json.load(fh)
    out: Dict[str, Set[str]] = {}
    for p in plans:
        sid = "ENCD-EX-INJ-" + p["sample_id"]
        if "declared_kinds" in p:
            kinds_set: Set[str] = {k for k in p["declared_kinds"] if k}
        elif "declared_kind" in p:
            kinds_set = {p["declared_kind"]}
        else:
            raise SystemExit(
                f"plan entry {p.get('sample_id', '?')!r} has neither "
                "'declared_kinds' nor 'declared_kind' field"
            )
        if kinds_set:
            out[sid] = kinds_set
    return out


def run_benchmark(
    in_path: str,
    plans_path: str,
    fsm_cli: Optional[List[str]],
    seed: int,
    kinds: List[str],
) -> Dict[str, Any]:
    events: List[dict] = []
    with open(in_path, "r", encoding="utf-8") as fh:
        for line in fh:
            if line.strip():
                events.append(json.loads(line))
    declared = load_plans(plans_path)
    if not declared:
        raise SystemExit(f"plans file {plans_path} produced no declared samples")

    # Baseline
    t0 = time.perf_counter()
    baseline_pred = predictions_for_baseline(events, seed)
    base_ms = (time.perf_counter() - t0) * 1000.0
    base_metrics = per_sample_metrics(declared, baseline_pred, kinds)
    base_summary = aggregate(base_metrics)
    base_summary["time_ms"] = round(base_ms, 2)

    # FSM
    fsm_pred: Dict[str, Set[str]] = {}
    fsm_mode = "cli"
    fsm_ms = 0.0
    fsm_error: Optional[str] = None
    t0 = time.perf_counter()
    if fsm_cli is not None:
        try:
            fsm_pred = predictions_for_fsm_cli(events, fsm_cli, [in_path])
        except (FileNotFoundError, RuntimeError) as e:
            fsm_error = f"fsm CLI unavailable ({e.__class__.__name__}); falling back to naive Python FSM"
            fsm_pred = predictions_for_fsm_naive(events, kinds)
            fsm_mode = "naive-fallback"
    else:
        fsm_pred = predictions_for_fsm_naive(events, kinds)
        fsm_mode = "naive"
    fsm_ms = (time.perf_counter() - t0) * 1000.0
    fsm_metrics = per_sample_metrics(declared, fsm_pred, kinds)
    fsm_summary = aggregate(fsm_metrics)
    fsm_summary["time_ms"] = round(fsm_ms, 2)

    result: Dict[str, Any] = {
        "fsm": fsm_summary,
        "baseline": base_summary,
        "samples": len(declared),
        "kinds": kinds,
        "seed": seed,
        "fsm_mode": fsm_mode,
        "rejected": False,
        "rejection_reason": None,
    }
    if fsm_error is not None:
        result["fsm_error"] = fsm_error
    return result


# --- Acceptance gate ----------------------------------------------------

MIN_FSM_RECALL = 0.90


def evaluate_acceptance(result: Dict[str, Any]) -> Tuple[bool, Optional[str]]:
    """Apply the spec MVP-3 gate: FSM_recall ≥ 0.9. Return (ok,
    reason). The runner does not raise — it returns the verdict and
    the caller (CLI) decides whether to exit non-zero."""
    if result["samples"] == 0:
        return True, "no samples"
    if result["fsm_mode"] != "cli":
        return False, f"FSM mode is {result['fsm_mode']!r}, not 'cli' — benchmark must use the real engine"
    if result["fsm"]["recall"] < MIN_FSM_RECALL:
        return False, (
            f"FSM_recall={result['fsm']['recall']:.3f} < {MIN_FSM_RECALL:.2f} threshold"
        )
    return True, None


# --- CLI ----------------------------------------------------------------

def parse_args(argv: List[str]) -> argparse.Namespace:
    p = argparse.ArgumentParser(description="M4 benchmark runner (FSM vs baseline)")
    p.add_argument("--in", dest="in_path", required=True, help="injected samples JSONL")
    p.add_argument("--plans", dest="plans_path", required=True, help="injector plans.json (declared kinds)")
    p.add_argument("--out", dest="out_path", default="-", help="output JSON path (default stdout)")
    p.add_argument("--seed", type=int, default=20260708, help="random seed (deterministic baseline)")
    p.add_argument("--kinds", default=",".join(DEFAULT_KINDS), help="comma-separated violation kinds to score")
    p.add_argument(
        "--fsm-cli",
        default=os.environ.get("FSM_CLI"),
        help="path to fsm-warden CLI; set empty string to force the naive Python fallback",
    )
    p.add_argument(
        "--no-strict",
        action="store_true",
        help="do not exit non-zero when FSM_recall < 0.9 (still print the result)",
    )
    return p.parse_args(argv)


def main(argv: List[str]) -> int:
    args = parse_args(argv)
    kinds = [k.strip() for k in args.kinds.split(",") if k.strip()]
    # CLI precedence:
    #   --fsm-cli ""   → force the naive Python fallback
    #   --fsm-cli PATH → use [PATH, "replay", ..., "--in"]
    #   --fsm-cli (default) → use DEFAULT_FSM_CLI
    fsm_cli: Optional[List[str]]
    if args.fsm_cli == "":
        fsm_cli = None
    elif args.fsm_cli is None:
        fsm_cli = DEFAULT_FSM_CLI
    else:
        fsm_cli = [args.fsm_cli, "replay", "--quiet",
                   "--domain", "transfusion",
                   "--rules", "rules/transfusion.default.json",
                   "--in"]
    result = run_benchmark(
        in_path=args.in_path,
        plans_path=args.plans_path,
        fsm_cli=fsm_cli,
        seed=args.seed,
        kinds=kinds,
    )
    ok, reason = evaluate_acceptance(result)
    result["rejected"] = not ok
    result["rejection_reason"] = reason
    text = json.dumps(result, ensure_ascii=False, indent=2)
    if args.out_path == "-":
        sys.stdout.write(text + "\n")
    else:
        with open(args.out_path, "w", encoding="utf-8") as fh:
            fh.write(text + "\n")
    if not ok and not args.no_strict:
        sys.stderr.write(f"benchmark REJECTED: {reason}\n")
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
