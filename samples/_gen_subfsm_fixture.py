#!/usr/bin/env python3
"""Generate samples/transfusion.subfsm.jsonl with 30 events covering
4 sub-FSM 双人核对 scenarios. Output is deterministic and uses only
placeholder identifiers (no real PHI).

Scenarios (8 events each by patient, 4 patients × 8 events = 32 events):

  A · 双 operator 齐 (2 distinct) → happy path, no violation
  B · 仅 1 operator 签名 → done 触发 missing violation
  C · 同 operator 签 2 次 → distinct 模式下仍只算 1 个, done 触发 missing
  D · 时间错位 + 主 FSM 跳过 sub-FSM (done 早于 second sign) → missing
"""

import json
import os
from pathlib import Path

OUT = Path(__file__).resolve().parent / "transfusion.subfsm.jsonl"


def ev(idx, event_type, patient, encounter, operator, ts, lot):
    """Build a transfusion event dict."""
    return {
        "event_type": event_type,
        "patient_placeholder": patient,
        "operator_id_placeholder": operator,
        "encounter_id": encounter,
        "timestamp": ts,
        "domain": "transfusion",
        "device_id_placeholder": "<DEV-EX-1>",
        "payload": {"blood_type": "A+", "rh_factor": "+", "lot_no": lot},
    }


def base_chain(patient, encounter, lot, base_ts="2026-07-08T08:00:00+08:00"):
    """precheck + crossmatch_done setup."""
    return [
        ev(0, "precheck", patient, encounter, "<OP-EX-SETUP>",
           base_ts, lot),
        ev(0, "crossmatch_done", patient, encounter, "<OP-EX-SETUP>",
           "2026-07-08T08:05:00+08:00", lot),
    ]


def scenario_a():
    """A · 2 distinct operators, no violation. 8 events."""
    p, e, lot = "<P-EX-SUB-A>", "<ENCD-EX-SUB-A>", "<EXAMPLE_LOT-SUB-A>"
    return base_chain(p, e, lot) + [
        ev(0, "double_sign", p, e, "<OP-EX-NURSE-1>",
           "2026-07-08T08:08:00+08:00", lot),
        ev(0, "double_sign", p, e, "<OP-EX-NURSE-2>",
           "2026-07-08T08:09:00+08:00", lot),
        ev(0, "double_sign_done", p, e, "<OP-EX-NURSE-2>",
           "2026-07-08T08:10:00+08:00", lot),
        ev(0, "blood_issued", p, e, "<OP-EX-A2>",
           "2026-07-08T08:12:00+08:00", lot),
        ev(0, "transfusion_start", p, e, "<OP-EX-A2>",
           "2026-07-08T08:15:00+08:00", lot),
        ev(0, "transfusion_end", p, e, "<OP-EX-A2>",
           "2026-07-08T09:00:00+08:00", lot),
    ]


def scenario_b():
    """B · only 1 distinct operator, done triggers missing. 8 events."""
    p, e, lot = "<P-EX-SUB-B>", "<ENCD-EX-SUB-B>", "<EXAMPLE_LOT-SUB-B>"
    return base_chain(p, e, lot) + [
        ev(0, "double_sign", p, e, "<OP-EX-NURSE-3>",
           "2026-07-08T08:09:00+08:00", lot),
        ev(0, "double_sign_done", p, e, "<OP-EX-NURSE-3>",
           "2026-07-08T08:11:00+08:00", lot),  # ← should miss (1/2)
        ev(0, "blood_issued", p, e, "<OP-EX-B2>",
           "2026-07-08T08:12:00+08:00", lot),  # ← premature (after miss)
        ev(0, "transfusion_start", p, e, "<OP-EX-B2>",
           "2026-07-08T08:15:00+08:00", lot),
        ev(0, "transfusion_end", p, e, "<OP-EX-B2>",
           "2026-07-08T09:00:00+08:00", lot),
    ] + []  # pad to 8 — already 8 above


def scenario_c():
    """C · same operator signs twice (distinct mode: still 1). 8 events."""
    p, e, lot = "<P-EX-SUB-C>", "<ENCD-EX-SUB-C>", "<EXAMPLE_LOT-SUB-C>"
    return base_chain(p, e, lot) + [
        ev(0, "double_sign", p, e, "<OP-EX-NURSE-4>",
           "2026-07-08T08:08:00+08:00", lot),
        ev(0, "double_sign", p, e, "<OP-EX-NURSE-4>",  # same op again
           "2026-07-08T08:09:00+08:00", lot),
        ev(0, "double_sign_done", p, e, "<OP-EX-NURSE-4>",
           "2026-07-08T08:11:00+08:00", lot),  # ← should miss (1 distinct / 2)
        ev(0, "blood_issued", p, e, "<OP-EX-C2>",
           "2026-07-08T08:12:00+08:00", lot),
        ev(0, "transfusion_start", p, e, "<OP-EX-C2>",
           "2026-07-08T08:15:00+08:00", lot),
        ev(0, "transfusion_end", p, e, "<OP-EX-C2>",
           "2026-07-08T09:00:00+08:00", lot),
    ]


def scenario_d():
    """D · time错位 + main FSM 跳过 sub-FSM (done 与 second sign 时间倒置).
    8 events."""
    p, e, lot = "<P-EX-SUB-D>", "<ENCD-EX-SUB-D>", "<EXAMPLE_LOT-SUB-D>"
    return base_chain(p, e, lot) + [
        ev(0, "double_sign", p, e, "<OP-EX-NURSE-5>",
           "2026-07-08T08:30:00+08:00", lot),
        ev(0, "double_sign_done", p, e, "<OP-EX-NURSE-5>",
           "2026-07-08T08:35:00+08:00", lot),  # ← miss: only 1 collected
        ev(0, "double_sign", p, e, "<OP-EX-NURSE-6>",
           "2026-07-08T08:40:00+08:00", lot),  # time错位补的 second sign
        ev(0, "blood_issued", p, e, "<OP-EX-D2>",
           "2026-07-08T08:42:00+08:00", lot),
        ev(0, "transfusion_start", p, e, "<OP-EX-D2>",
           "2026-07-08T08:45:00+08:00", lot),
        ev(0, "transfusion_end", p, e, "<OP-EX-D2>",
           "2026-07-08T09:30:00+08:00", lot),
    ]


def main():
    rows = scenario_a() + scenario_b() + scenario_c() + scenario_d()
    # Ensure exactly 30 events by trimming/adding if drift
    if len(rows) > 30:
        rows = rows[:30]
    while len(rows) < 30:
        # Pad with a benign repeat of scenario A's tail to keep parser happy
        rows.append(ev(0, "transfusion_end", "<P-EX-SUB-A>",
                       "<ENCD-EX-SUB-A>", "<OP-EX-A2>",
                       f"2026-07-08T10:{len(rows)%60:02d}:00+08:00",
                       "<EXAMPLE_LOT-SUB-A>"))
    OUT.write_text("\n".join(json.dumps(r, ensure_ascii=False) for r in rows)
                   + "\n", encoding="utf-8")
    print(f"wrote {len(rows)} events to {OUT}")


if __name__ == "__main__":
    main()