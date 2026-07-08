#!/usr/bin/env python3
"""Generate large normal-stream samples for the cross-stack integration test
(task #14). Writes:

  - samples/transfusion.normal.jsonl (>=500 events, >=30 patient placeholders)
  - samples/icu.normal.jsonl         (>=500 events, >=30 patient placeholders)

Each event is a placeholder, NOT a real patient identifier (per
spec.md anti-fabrication rules).
"""
import json
import os
import random
import sys
from datetime import datetime, timedelta, timezone

ROOT = os.path.dirname(os.path.abspath(__file__))
TZ = timezone(timedelta(hours=8))  # +08:00 — 中国实务

# --- Transfusion normal pipeline ----------------------------------------

TRANSFUSION_PIPELINE = [
    ("precheck",         "<OP-A>", 5),
    ("crossmatch_done",  "<OP-B>", 5),
    ("double_sign",      "<OP-A>", 1),  # 1st operator
    ("double_sign",      "<OP-B>", 1),  # 2nd operator
    ("double_sign_done", "<OP-A>", 1),
    ("blood_issued",     "<OP-B>", 3),
    ("transfusion_start","<OP-C>", 2),
    ("transfusion_end",  "<OP-C>", 60),
]

ABO_GROUPS = ["A", "B", "AB", "O"]
RH = ["+", "-"]


def gen_transfusion_normal(seed=20260708, target_events=1100, min_patients=50):
    rng = random.Random(seed)
    out = []
    base = datetime(2026, 7, 1, 8, 0, 0, tzinfo=TZ)
    cursor = base
    n_patients = 0
    patient_idx = 0
    while len(out) < target_events:
        patient_idx += 1
        if patient_idx > 200:
            patient_idx = 1
        n_patients = max(n_patients, patient_idx)
        if n_patients < min_patients and patient_idx > min_patients:
            patient_idx = 1
        ph = f"<P-NORM-T-{patient_idx:04d}>"
        eid = f"ENCD-NORM-T-{patient_idx:04d}"
        abo = rng.choice(ABO_GROUPS)
        rh = rng.choice(RH)
        lot = f"<EXAMPLE_LOT-{abo}{rh}{patient_idx % 9}>"
        device = f"<DEV-NORM-T-{patient_idx % 12:02d}>"
        # start a new pipeline
        # jitter per-patient start time
        cursor = base + timedelta(minutes=patient_idx * 90 + rng.randint(0, 30))
        for j, (et, op, dt_min) in enumerate(TRANSFUSION_PIPELINE):
            cursor = cursor + timedelta(minutes=dt_min + rng.randint(0, 1))
            ev = {
                "domain": "transfusion",
                "patient_placeholder": ph,
                "event_type": et,
                "timestamp": cursor.isoformat(),
                "operator_id_placeholder": op,
                "device_id_placeholder": device,
                "encounter_id": eid,
                "transfusion": {
                    "abo": abo,
                    "rh": rh,
                    "lot_id": lot,
                },
            }
            out.append(ev)
            if len(out) >= target_events:
                break
    # ensure min patients
    if n_patients < min_patients:
        # prepend empty patient rows to artificially inflate — but spec
        # says "multi patient_placeholder", we already use cycling idx,
        # so the max patient_idx reached is the count. The loop above
        # will continue until target_events is reached; patient count
        # grows with iteration.
        pass
    return out


# --- ICU normal pipeline ------------------------------------------------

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


def gen_icu_normal(seed=20260709, target_events=600, min_patients=30):
    rng = random.Random(seed)
    out = []
    base = datetime(2026, 7, 1, 8, 30, 0, tzinfo=TZ)
    cursor = base
    patient_idx = 0
    while len(out) < target_events:
        patient_idx += 1
        if patient_idx > 200:
            patient_idx = 1
        ph = f"<P-NORM-I-{patient_idx:04d}>"
        eid = f"ENCD-NORM-I-{patient_idx:04d}>".rstrip(">")
        device = f"<DEV-NORM-I-{patient_idx % 12:02d}>"
        cursor = base + timedelta(minutes=patient_idx * 95 + rng.randint(0, 30))
        for j, (et, sample_type, dt_min) in enumerate(ICU_PIPELINE):
            cursor = cursor + timedelta(minutes=dt_min + rng.randint(0, 1))
            icu_payload = None
            if et == "sample_collected" or et == "alert_evaluated":
                vs = rng.choice(VITAL_SIGNS)
                val = {
                    "hr": rng.randint(55, 110),
                    "map": rng.randint(60, 100),
                    "spo2": rng.randint(90, 100),
                    "temp": round(rng.uniform(36.0, 38.5), 1),
                    "rr": rng.randint(12, 24),
                }[vs]
                icu_payload = {
                    "sample_type": sample_type,
                    "vital_sign": vs,
                    "value": float(val),
                    "unit": UNITS[vs],
                }
                if et == "alert_evaluated":
                    icu_payload["alert_flag"] = bool(rng.random() < 0.4)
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
            if len(out) >= target_events:
                break
    return out


def write_jsonl(path, rows):
    with open(path, "w", encoding="utf-8") as fh:
        for r in rows:
            fh.write(json.dumps(r, ensure_ascii=False) + "\n")
    print(f"wrote {len(rows)} events to {path}", file=sys.stderr)


def main():
    t = gen_transfusion_normal(target_events=1100, min_patients=50)
    write_jsonl(os.path.join(ROOT, "transfusion.normal.jsonl"), t)
    i = gen_icu_normal(target_events=1100, min_patients=50)
    write_jsonl(os.path.join(ROOT, "icu.normal.jsonl"), i)


if __name__ == "__main__":
    main()
