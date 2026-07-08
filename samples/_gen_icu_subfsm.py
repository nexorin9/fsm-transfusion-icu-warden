#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
Generate samples/icu.subfsm.jsonl — 30 条脱敏事件覆盖 ICU alert sub-FSM
的 4 情形 (ack 缺失 / escalate 顺序错 / 超时未 resolve / resolve 后又
出现 alert)。

每个 scenario 7-8 行事件,4 情形共 30 行。全部使用占位符 (无真实 PHI):

  * <P-EX-ICU-ALERT-*>       (4 个患者占位)
  * <OP-NURSE-1>..<OP-NURSE-3> (操作者占位)
  * <DEV-ICU-ALERT-1>        (设备占位)
  * <ENCD-EX-ICU-ALERT-*>    (就诊占位 — 备而不用)

可重跑: `python3 samples/_gen_icu_subfsm.py` →
        `samples/icu.subfsm.jsonl` (覆盖)。
"""
from __future__ import annotations

import json
import os
import sys
from datetime import datetime, timedelta, timezone

OUT = os.path.join(os.path.dirname(__file__), "icu.subfsm.jsonl")

# Helper builders ------------------------------------------------------------

def ts(base: datetime, seconds: int) -> str:
    """RFC3339 timestamp, second-precision."""
    return (base + timedelta(seconds=seconds)).strftime("%Y-%m-%dT%H:%M:%S+00:00")


def make_event(
    event_type: str,
    patient: str,
    operator: str,
    device: str,
    timestamp: str,
    alert_flag: bool = False,
    encounter: str | None = None,
) -> dict:
    """Build one canonical ICU event (flat structure with nested icu payload)."""
    e: dict = {
        "domain": "icu",
        "patient_placeholder": patient,
        "operator_id_placeholder": operator,
        "device_id_placeholder": device,
        "event_type": event_type,
        "timestamp": timestamp,
        "icu": {
            "sample_type": "vital_sign",
            "vital_sign": "hr",
            "value": 80,
            "unit": "bpm",
        },
    }
    if encounter:
        e["encounter_id"] = encounter
    if alert_flag:
        e["icu"]["alert_flag"] = True
    return e


def make_cycle_event(
    event_type: str,
    patient: str,
    operator: str,
    device: str,
    timestamp: str,
    encounter: str | None = None,
) -> dict:
    """Build a sub-FSM cycle event (alert_ack / alert_escalate / alert_resolve)."""
    e: dict = {
        "domain": "icu",
        "patient_placeholder": patient,
        "operator_id_placeholder": operator,
        "device_id_placeholder": device,
        "event_type": event_type,
        "timestamp": timestamp,
        "icu": {
            "sample_type": "alert_cycle",
        },
    }
    if encounter:
        e["encounter_id"] = encounter
    return e


# Scenarios ------------------------------------------------------------------

def scenario_a_ack_missing(scenario_id: int) -> list[dict]:
    """情形 A: alert 触发后无 ack → 超时归因。

    8 events: 3 setup + 1 alert + 4 long-delayed non-alert events.
    """
    base = datetime(2026, 7, 1, 8, 0, 0, tzinfo=timezone.utc)
    patient = f"<P-EX-ICU-ALERT-A{scenario_id}>"
    op = "<OP-NURSE-1>"
    dev = "<DEV-ICU-ALERT-1>"
    return [
        make_event("admit", patient, op, dev, ts(base, 0)),
        make_event("baseline_set", patient, op, dev, ts(base, 60)),
        make_event("monitoring_loop", patient, op, dev, ts(base, 120)),
        # Alert at +3min, no ack.
        make_event("monitoring_loop", patient, op, dev, ts(base, 180), alert_flag=True),
        # Long-delayed non-alert event at +6min (> 120s ack timeout).
        make_event("sample_collected", patient, op, dev, ts(base, 360)),
        make_event("alert_evaluated", patient, op, dev, ts(base, 420)),
        make_event("monitoring_loop", patient, op, dev, ts(base, 480)),
        make_event("discharge", patient, op, dev, ts(base, 540)),
    ]


def scenario_b_escalate_out_of_sync(scenario_id: int) -> list[dict]:
    """情形 B: alert → ack → 直接走 monitoring_loop (跳过 escalate)。

    7 events: 3 setup + 1 alert + 1 ack + 1 non-alert (skip escalate) + 1 final。
    """
    base = datetime(2026, 7, 1, 8, 0, 0, tzinfo=timezone.utc)
    patient = f"<P-EX-ICU-ALERT-B{scenario_id}>"
    op1 = "<OP-NURSE-1>"
    op2 = "<OP-NURSE-2>"
    dev = "<DEV-ICU-ALERT-1>"
    return [
        make_event("admit", patient, op1, dev, ts(base, 0)),
        make_event("baseline_set", patient, op1, dev, ts(base, 60)),
        make_event("monitoring_loop", patient, op1, dev, ts(base, 120)),
        # Alert + ack.
        make_event("monitoring_loop", patient, op1, dev, ts(base, 180), alert_flag=True),
        make_cycle_event("alert_ack", patient, op1, dev, ts(base, 190)),
        # Skip escalate: non-alert event at +4min.
        make_event("sample_collected", patient, op1, dev, ts(base, 240)),
        # Force-resolve with a resolve cycle event (clean exit).
        make_cycle_event("alert_resolve", patient, op2, dev, ts(base, 250)),
    ]


def scenario_c_resolve_timeout(scenario_id: int) -> list[dict]:
    """情形 C: alert → ack → escalate → 长延迟 (6+ min) → non-alert。

    7 events: 3 setup + 1 alert + 1 ack + 1 escalate + 1 long-delayed non-alert.
    """
    base = datetime(2026, 7, 1, 8, 0, 0, tzinfo=timezone.utc)
    patient = f"<P-EX-ICU-ALERT-C{scenario_id}>"
    op1 = "<OP-NURSE-1>"
    op2 = "<OP-NURSE-2>"
    dev = "<DEV-ICU-ALERT-1>"
    return [
        make_event("admit", patient, op1, dev, ts(base, 0)),
        make_event("baseline_set", patient, op1, dev, ts(base, 60)),
        make_event("monitoring_loop", patient, op1, dev, ts(base, 120)),
        # Alert + ack + escalate.
        make_event("monitoring_loop", patient, op1, dev, ts(base, 180), alert_flag=True),
        make_cycle_event("alert_ack", patient, op1, dev, ts(base, 190)),
        make_cycle_event("alert_escalate", patient, op2, dev, ts(base, 200)),
        # 6+ min after escalate (> 300s escalation timeout).
        make_event("sample_collected", patient, op2, dev, ts(base, 600)),
    ]


def scenario_d_resolve_then_new_alert(scenario_id: int) -> list[dict]:
    """情形 D: alert → ack → resolve → non-alert → 新的 alert。

    8 events: 3 setup + 1 alert + 1 ack + 1 resolve + 1 non-alert + 1 new alert.
    """
    base = datetime(2026, 7, 1, 8, 0, 0, tzinfo=timezone.utc)
    patient = f"<P-EX-ICU-ALERT-D{scenario_id}>"
    op1 = "<OP-NURSE-1>"
    op2 = "<OP-NURSE-2>"
    dev = "<DEV-ICU-ALERT-1>"
    return [
        make_event("admit", patient, op1, dev, ts(base, 0)),
        make_event("baseline_set", patient, op1, dev, ts(base, 60)),
        make_event("monitoring_loop", patient, op1, dev, ts(base, 120)),
        # First cycle: alert → ack → resolve.
        make_event("monitoring_loop", patient, op1, dev, ts(base, 180), alert_flag=True),
        make_cycle_event("alert_ack", patient, op1, dev, ts(base, 190)),
        make_cycle_event("alert_resolve", patient, op1, dev, ts(base, 210)),
        # Non-alert to mark sub-FSM idle.
        make_event("sample_collected", patient, op1, dev, ts(base, 240)),
        # Second cycle: new alert (different operator).
        make_event("monitoring_loop", patient, op2, dev, ts(base, 300), alert_flag=True),
    ]


# Main: emit 4 情形 × 1-2 scenarios each (= 30 events) -----------------------

def main() -> int:
    evs: list[dict] = []

    # 情形 A: 4 scenarios × 8 events = 32 events → truncate to 8 (1 scenario, 8 events)
    # But we need 30 events total across 4 情形. Distribute:
    #   A: 1 scenario × 8 = 8
    #   B: 1 scenario × 7 = 7
    #   C: 1 scenario × 7 = 7
    #   D: 1 scenario × 8 = 8
    # Total: 30 events.
    evs.extend(scenario_a_ack_missing(1))            # 8 events
    evs.extend(scenario_b_escalate_out_of_sync(1))   # 7 events
    evs.extend(scenario_c_resolve_timeout(1))        # 7 events
    evs.extend(scenario_d_resolve_then_new_alert(1)) # 8 events

    assert len(evs) == 30, f"expected 30 events, got {len(evs)}"

    with open(OUT, "w", encoding="utf-8") as f:
        for e in evs:
            f.write(json.dumps(e, ensure_ascii=False) + "\n")

    print(f"[gen] wrote {len(evs)} events → {OUT}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
