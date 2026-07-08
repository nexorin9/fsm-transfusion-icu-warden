#!/usr/bin/env python3
"""plans_from_inject.py — derive a plans.json from an injected JSONL.

The Go `fsm-warden inject` command writes a JSONL whose first event
per sample is keyed by `encounter_id = ENCD-EX-INJ-S-<kind>-<NNN>`.
That naming convention is the single source of truth for the
declared kind, so we can reverse-engineer a plans.json from the
JSONL itself — no need to re-run inject with extra flags.

Usage::

    python3 plans_from_inject.py \\
        --in samples/bench_3x50.jsonl \\
        --out samples/bench_3x50.jsonl.plans.json

The output schema matches what run_benchmark.load_plans accepts
(`declared_kinds` array, list of InjectionPlan dicts).
"""
from __future__ import annotations

import argparse
import json
import re
import sys
from collections import OrderedDict
from typing import Dict, List


# The injector stamps `ENCD-EX-INJ-S-<kind>-<NNN>` on the very
# first event of every sample. Capturing <kind> here is the only
# reliable way to recover the declared kind without the inject
# report (which the CLI sends to stderr, not a file).
ENCD_RE = re.compile(r"^S-(premature|missing|out_of_order)-(\d+)$")
ENCD_PREFIX = "ENCD-EX-INJ-"


def parse_args(argv: List[str]) -> argparse.Namespace:
    p = argparse.ArgumentParser(description="derive plans.json from injected JSONL")
    p.add_argument("--in", dest="in_path", required=True, help="input JSONL")
    p.add_argument("--out", dest="out_path", required=True, help="output plans.json")
    p.add_argument("--domain", default="transfusion", help="domain tag (default: transfusion)")
    return p.parse_args(argv)


def main(argv: List[str]) -> int:
    args = parse_args(argv)
    seen: Dict[str, Dict] = OrderedDict()
    n_events = 0
    n_unrecognised = 0
    with open(args.in_path, "r", encoding="utf-8") as fh:
        for line in fh:
            if not line.strip():
                continue
            n_events += 1
            ev = json.loads(line)
            eid = ev.get("encounter_id", "")
            if not eid.startswith(ENCD_PREFIX):
                n_unrecognised += 1
                continue
            tail = eid[len(ENCD_PREFIX):]
            m = ENCD_RE.match(tail)
            if not m:
                n_unrecognised += 1
                continue
            kind = m.group(1)
            sid = tail  # use the bare "S-premature-001" form
            if sid not in seen:
                seen[sid] = {
                    "sample_id": sid,
                    "declared_kinds": [kind],
                    "strategy": "auto_from_inject",
                    "domain": args.domain,
                    "patient_placeholder": ev.get("patient_placeholder", ""),
                }

    plans: List[Dict] = list(seen.values())
    with open(args.out_path, "w", encoding="utf-8") as fh:
        json.dump(plans, fh, ensure_ascii=False, indent=2)
    sys.stderr.write(
        f"plans_from_inject: events={n_events} samples={len(plans)} "
        f"unrecognised={n_unrecognised} → {args.out_path}\n"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
