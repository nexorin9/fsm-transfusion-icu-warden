#!/usr/bin/env python3
"""Append timestamp_drift and data_blank samples to samples/icu.violations.jsonl
so that the file covers all 5 violation kinds required by spec task #14
(M2 task says: "5 类漏洞各 ≥50 条：含 timestamp_drift + data_blank").

The CLI's `inject` only supports premature/missing/out_of_order, so the
two drift / blank kinds are hand-crafted here (consistent with the way
the validator layer in the Go engine produces them).
"""
import json
import os
import random
from datetime import datetime, timedelta, timezone

ROOT = os.path.dirname(os.path.abspath(__file__))
TZ = timezone(timedelta(hours=8))

ICU_PIPELINE = [
    ("admit",              None,        0),
    ("baseline_set",       None,        5),
    ("monitoring_loop",    None,        1),
    ("sample_collected",   "vital_sign", 2),
    ("sample_collected",   "vital_sign", 2),
    ("sample_collected",   "vital_sign", 2),
    ("alert_evaluated",    "alert",      5),
    ("monitoring_loop",    None,        1),
    ("discharge",          None,        60),
]
VITAL_SIGNS = ["hr", "map", "spo2", "temp", "rr"]
UNITS = {"hr": "bpm", "map": "mmHg", "spo2": "%", "temp": "C", "rr": "bpm"}


def gen_timestamp_drift(seed=20260714, n=50):
    """Same normal pipeline but adjacent sample_collected events are
    separated by > max_drift_seconds (30s in icu.default.json) so the
    FSM's DriftDetector flags them as timestamp_drift (kind)."""
    rng = random.Random(seed)
    out = []
    base = datetime(2026, 7, 1, 8, 30, 0, tzinfo=TZ)
    for i in range(n):
        ph = f"<P-INJ-DRIFT-{i+1:03d}>"
        eid = f"ENCD-EX-INJ-S-timestamp_drift-{i+1:03d}"
        device = f"<DEV-INJ-DRIFT-{i % 6:02d}>"
        cursor = base + timedelta(minutes=i * 70)
        for et, sample_type, dt_min in ICU_PIPELINE:
            cursor = cursor + timedelta(minutes=dt_min)
            if et == "sample_collected":
                # 5 minutes between samples (300s) > 30s default
                cursor = cursor + timedelta(minutes=5)
            vs = rng.choice(VITAL_SIGNS)
            val_map = {
                "hr": rng.randint(55, 110),
                "map": rng.randint(60, 100),
                "spo2": rng.randint(90, 100),
                "temp": round(rng.uniform(36.0, 38.5), 1),
                "rr": rng.randint(12, 24),
            }
            icu_payload = None
            if et == "sample_collected" or et == "alert_evaluated":
                icu_payload = {
                    "sample_type": sample_type,
                    "vital_sign": vs,
                    "value": float(val_map[vs]),
                    "unit": UNITS[vs],
                }
                if et == "alert_evaluated":
                    icu_payload["alert_flag"] = False
            ev = {
                "domain": "icu",
                "patient_placeholder": ph,
                "event_type": et,
                "timestamp": cursor.isoformat(),
                "device_id_placeholder": device,
                "encounter_id": eid,
                "icu": icu_payload,
            }
            out.append(ev)
    return out


def gen_data_blank(seed=20260715, n=50):
    """Same normal pipeline but the `device_id_placeholder` field is
    missing (empty) on critical events (sample_collected / alert_evaluated).
    The validator layer then flags those as data_blank (kind)."""
    rng = random.Random(seed)
    out = []
    base = datetime(2026, 7, 1, 9, 0, 0, tzinfo=TZ)
    for i in range(n):
        ph = f"<P-INJ-BLANK-{i+1:03d}>"
        eid = f"ENCD-EX-INJ-S-data_blank-{i+1:03d}"
        device = f"<DEV-INJ-BLANK-{i % 6:02d}>"
        cursor = base + timedelta(minutes=i * 70)
        for j, (et, sample_type, dt_min) in enumerate(ICU_PIPELINE):
            cursor = cursor + timedelta(minutes=dt_min)
            vs = rng.choice(VITAL_SIGNS)
            val_map = {
                "hr": rng.randint(55, 110),
                "map": rng.randint(60, 100),
                "spo2": rng.randint(90, 100),
                "temp": round(rng.uniform(36.0, 38.5), 1),
                "rr": rng.randint(12, 24),
            }
            icu_payload = None
            if et == "sample_collected" or et == "alert_evaluated":
                icu_payload = {
                    "sample_type": sample_type,
                    "vital_sign": vs,
                    "value": float(val_map[vs]),
                    "unit": UNITS[vs],
                }
                if et == "alert_evaluated":
                    icu_payload["alert_flag"] = False
            # blank device_id on sample_collected and alert_evaluated
            dev = device
            if et in ("sample_collected", "alert_evaluated"):
                dev = ""
            ev = {
                "domain": "icu",
                "patient_placeholder": ph,
                "event_type": et,
                "timestamp": cursor.isoformat(),
                "device_id_placeholder": dev,
                "encounter_id": eid,
                "icu": icu_payload,
            }
            out.append(ev)
    return out


def main():
    drift = gen_timestamp_drift(n=50)
    blank = gen_data_blank(n=50)
    out_path = os.path.join(ROOT, "icu.violations.jsonl")
    with open(out_path, "a", encoding="utf-8") as fh:
        for ev in drift:
            fh.write(json.dumps(ev, ensure_ascii=False) + "\n")
        for ev in blank:
            fh.write(json.dumps(ev, ensure_ascii=False) + "\n")
    print(f"appended {len(drift)} drift + {len(blank)} blank samples to {out_path}")


if __name__ == "__main__":
    main()
