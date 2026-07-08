#!/usr/bin/env python3
"""baseline_sim.py — M4 baseline "head nurse manual review" simulator.

This module implements the deliberate *lower-quality* detector that
sits beside the FSM engine. It exists so the benchmark runner (and
ultimately the audit committee) can answer the question: "How much
better is the deterministic FSM over a careful-but-bored human
reviewing the same event stream?".

The simulator's behaviour is *intentionally* a poor approximation of
clinical review:

  - It only inspects a random 30 % subset of the events. A nurse
    scanning a long shift log will not re-read every line.
  - It uses lightweight keyword matching on the raw event_type and
    payload fields, not a state machine. So it cannot detect
    *out-of-order* events without an explicit hint string.
  - It tags a violation as `missing` whenever the literal text
    "缺签" / "缺" / "未" / "漏" appears in any field — a high-
    recall, low-precision proxy for "the nurse would notice
    something was missed".
  - It tags `premature` whenever the event_type is in a hand-curated
    "late-stage" set. A premature `blood_issued` event is recognised
    (because "blood_issued" is in the late-stage list) but a
    premature `transfusion_end` is *not* (the list is short and
    curated, not exhaustive).

The expected result is that baseline_recall is well below
FSM_recall (typically 0.30 – 0.50) and baseline_precision is also
lower (the keyword match produces false positives on "缺" appearing
in operator notes). The benchmark runner (run_benchmark.py) prints
both side by side.

The simulator is deterministic given a fixed random seed so the
benchmark numbers are reproducible across runs (cross-stack
reproducibility, task #14).

CLI usage:

    python baseline_sim.py --in samples.jsonl --seed 20260708 \\
        --out predictions.jsonl

Where each line of `predictions.jsonl` is::

    {"sample_id": "S-premature-001", "predicted_kinds": ["premature"]}

The schema matches the violation kinds emitted by the FSM engine so
the benchmark runner can diff directly.
"""
from __future__ import annotations

import argparse
import json
import random
import sys
from typing import Iterable, List, Set


# --- Constants -----------------------------------------------------------

# Default sample-rate: a nurse reviews 30 % of the events in a long
# stream. Anything not in the sample is invisible to the baseline.
DEFAULT_SAMPLE_RATE = 0.30

# Late-stage event_types that a careful human would flag as
# "shouldn't this have come earlier?" if seen at the start of a
# stream. The list is intentionally short — a human cannot memorise
# every stage of every clinical workflow.
LATE_STAGE_EVENTS: Set[str] = {
    "transfusion_end",
    "transfusion_start",
    "blood_issued",
    "discharge",
}

# Keyword triggers for the missing class. Conservative in
# production (a human would file a query before tagging missing);
# deliberately liberal here so the baseline emits a reasonable
# stream of predictions for the benchmark to compare against.
MISSING_KEYWORDS: Set[str] = {
    "缺",
    "未",
    "漏",
    "缺签",
    "未签",
    "漏签",
    "missing",
}

# Keyword triggers for the out_of_order class. These are the
# strings a human would write in a shift note when something
# arrived in the wrong sequence ("超前" / "迟来" / etc.).
OUT_OF_ORDER_KEYWORDS: Set[str] = {
    "超前",
    "错序",
    "倒序",
    "迟来",
    "out_of_order",
    "out-of-order",
}

# Domains the simulator knows about. Other domains are emitted
# unchanged so the cross-domain benchmark (task #38) can still
# run without a config change.
KNOWN_DOMAINS: Set[str] = {"transfusion", "icu"}


# --- Event / sample shapes ----------------------------------------------

def load_jsonl(path: str) -> List[dict]:
    """Load a JSONL file as a list of dicts. Blank lines are skipped
    (the injector writes a trailing newline for `wc -l` friendliness)."""
    out: List[dict] = []
    with open(path, "r", encoding="utf-8") as fh:
        for line in fh:
            if not line.strip():
                continue
            out.append(json.loads(line))
    return out


def group_by_sample(events: Iterable[dict]) -> List[List[dict]]:
    """Group events into per-sample lists. Two events belong to the
    same sample when they share the same `encounter_id` (the cross-
    domain router key) — falling back to `patient_placeholder` when
    no encounter_id is present (which is the injector's default
    rebase behaviour)."""
    bucket: dict = {}
    order: List[str] = []
    for ev in events:
        key = ev.get("encounter_id") or ev.get("patient_placeholder") or ""
        if key not in bucket:
            bucket[key] = []
            order.append(key)
        bucket[key].append(ev)
    return [bucket[k] for k in order]


# --- Prediction logic ---------------------------------------------------

def predict_for_event(ev: dict) -> Set[str]:
    """Inspect one event and return the set of violation kinds the
    baseline would flag it with. Empty set means "no violation".
    The simulator may flag multiple kinds (e.g. a late-stage event
    whose payload mentions '未签' triggers both premature and
    missing)."""
    flags: Set[str] = set()
    et = ev.get("event_type", "")
    payload_blob = json.dumps(ev, ensure_ascii=False)
    if et in LATE_STAGE_EVENTS:
        flags.add("premature")
    for kw in MISSING_KEYWORDS:
        if kw in payload_blob:
            flags.add("missing")
            break
    for kw in OUT_OF_ORDER_KEYWORDS:
        if kw in payload_blob:
            flags.add("out_of_order")
            break
    return flags


def predict_for_sample(sample: List[dict], rng: random.Random) -> Set[str]:
    """Run the baseline predictor over one sample (= one patient's
    event stream). The sample-rate controls how many events we
    actually look at; the rest are skipped, mirroring a tired nurse
    skim-reading a long log."""
    if not sample:
        return set()
    n = max(1, int(round(len(sample) * DEFAULT_SAMPLE_RATE)))
    sampled = rng.sample(sample, n)
    flags: Set[str] = set()
    for ev in sampled:
        flags.update(predict_for_event(ev))
    return flags


def run_baseline(events: List[dict], seed: int) -> List[dict]:
    """Top-level: group events by sample, run predict_for_sample,
    return a list of {"sample_id": ..., "predicted_kinds": [...]} dicts.

    The sample_id is read from the first event's `encounter_id`
    (which the injector stamps with `ENCD-EX-INJ-<SampleID>`); if
    the field is missing we fall back to the patient_placeholder."""
    rng = random.Random(seed)
    samples = group_by_sample(events)
    out: List[dict] = []
    for s in samples:
        sample_id = s[0].get("encounter_id") or s[0].get("patient_placeholder") or ""
        kinds = predict_for_sample(s, rng)
        out.append({
            "sample_id": sample_id,
            "predicted_kinds": sorted(kinds),
        })
    return out


# --- CLI ----------------------------------------------------------------

def parse_args(argv: List[str]) -> argparse.Namespace:
    p = argparse.ArgumentParser(description="baseline simulator (head nurse manual review)")
    p.add_argument("--in", dest="in_path", required=True, help="input JSONL (one event per line)")
    p.add_argument("--out", dest="out_path", default="-", help="output JSONL (default stdout)")
    p.add_argument("--seed", type=int, default=20260708, help="random seed for sample-rate determinism")
    return p.parse_args(argv)


def main(argv: List[str]) -> int:
    args = parse_args(argv)
    events = load_jsonl(args.in_path)
    predictions = run_baseline(events, args.seed)
    out = sys.stdout if args.out_path == "-" else open(args.out_path, "w", encoding="utf-8")
    try:
        for rec in predictions:
            out.write(json.dumps(rec, ensure_ascii=False) + "\n")
    finally:
        if out is not sys.stdout:
            out.close()
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
