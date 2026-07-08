#!/usr/bin/env python3
"""
Generate vendor_a and vendor_b shaped event stream samples
for the task #3 adapter e2e fixture.

Both files contain the SAME logical events (same patient placeholders,
same timestamps, same blood bank IDs, same business flow), differing
only in:
  - field naming convention (camelCase vs PascalCase)
  - enum spelling (ALL_CAPS vs hyphen-case)
  - nested field names inside transfusion{} / icu{} blocks
  - ICU nested-key names (SampleKind vs SampleClass)
"""
import json
import os

OUT = os.path.dirname(os.path.abspath(__file__))


def write_jsonl(path, events):
    with open(path, "w", encoding="utf-8") as f:
        for e in events:
            f.write(json.dumps(e, ensure_ascii=False, sort_keys=True) + "\n")


# Enum canonical -> vendor_a (ALL_CAPS_UNDERSCORE)
T_EVENTS_A = {
    "precheck":         "PRECHECK",
    "crossmatch_done":  "CROSSMATCH_DONE",
    "double_sign":      "DOUBLE_SIGN",
    "double_sign_done": "DOUBLE_SIGN_DONE",
    "blood_issued":     "BLOOD_ISSUED",
    "transfusion_start":"TRANSFUSION_START",
    "transfusion_end":  "TRANSFUSION_END",
}
I_EVENTS_A = {
    "admit":            "ADMIT",
    "baseline_set":     "BASELINE_SET",
    "monitoring_loop":  "MONITORING_LOOP",
    "sample_collected": "SAMPLE_COLLECTED",
    "alert_evaluated":  "ALERT_EVALUATED",
    "discharge":        "DISCHARGE",
}

# Enum canonical -> vendor_b (lowercase-hyphen)
T_EVENTS_B = {
    "precheck":         "pre-check",
    "crossmatch_done":  "crossmatch-done",
    "double_sign":      "double-sign",
    "double_sign_done": "double-sign-done",
    "blood_issued":     "blood-issued",
    "transfusion_start":"transfusion-start",
    "transfusion_end":  "transfusion-end",
}
I_EVENTS_B = {
    "admit":            "admit",
    "baseline_set":     "baseline-set",
    "monitoring_loop":  "monitoring-loop",
    "sample_collected": "sample-collected",
    "alert_evaluated":  "alert-evaluated",
    "discharge":        "discharge",
}


def t_event_a(patient, evt_canon, ts, op, dev, abo, rh, lot):
    """Vendor A transfusion event: camelCase top + nested PascalCase."""
    return {
        "domain": "transfusion",
        "patientId": patient,
        "opId": op,
        "devId": dev,
        "evtType": T_EVENTS_A[evt_canon],
        "evtTime": ts,
        "transfusion": {"BloodType": abo, "RhFactor": rh, "LotNo": lot},
    }


def t_event_b(patient, evt_canon, ts, op, dev, abo, rh, lot):
    """Vendor B transfusion event: PascalCase top + nested PascalCase different."""
    return {
        "domain": "transfusion",
        "PatientId": patient,
        "PractId": op,
        "DevId": dev,
        "EventCode": T_EVENTS_B[evt_canon],
        "EventTime": ts,
        "transfusion": {"ABOType": abo, "Rhesus": rh, "LotNumber": lot},
    }


def i_event_a(patient, evt_canon, ts, dev, kind, vital, value, unit):
    """Vendor A ICU event: camelCase top + nested PascalCase."""
    return {
        "domain": "icu",
        "patientId": patient,
        "devId": dev,
        "evtType": I_EVENTS_A[evt_canon],
        "evtTime": ts,
        "icu": {"SampleKind": kind, "VitalKey": vital, "VitalValue": value, "UnitName": unit},
    }


def i_event_b(patient, evt_canon, ts, dev, kind, vital, value, unit):
    """Vendor B ICU event: PascalCase top + nested PascalCase different."""
    return {
        "domain": "icu",
        "PatientId": patient,
        "DevId": dev,
        "EventCode": I_EVENTS_B[evt_canon],
        "EventTime": ts,
        "icu": {"SampleClass": kind, "VitalName": vital, "Measured": value, "UnitText": unit},
    }


def build_transfusion_flow():
    """Same logical flow for both vendors."""
    rows = []
    # P-EX-001 — full 8-event transfusion flow
    rows.append(t_event_a("<P-EX-001>", "precheck",         "2026-07-01T08:00:00+08:00", "<OP-001>", "<DEV-001>", "A", "+", "<EXAMPLE_LOT-A1>"))
    rows.append(t_event_a("<P-EX-001>", "crossmatch_done",  "2026-07-01T08:10:00+08:00", "<OP-002>", "<DEV-001>", "A", "+", "<EXAMPLE_LOT-A1>"))
    rows.append(t_event_a("<P-EX-001>", "double_sign",      "2026-07-01T08:12:00+08:00", "<OP-001>", "<DEV-001>", "A", "+", "<EXAMPLE_LOT-A1>"))
    rows.append(t_event_a("<P-EX-001>", "double_sign",      "2026-07-01T08:13:00+08:00", "<OP-002>", "<DEV-001>", "A", "+", "<EXAMPLE_LOT-A1>"))
    rows.append(t_event_a("<P-EX-001>", "double_sign_done", "2026-07-01T08:14:00+08:00", "<OP-001>", "<DEV-001>", "A", "+", "<EXAMPLE_LOT-A1>"))
    rows.append(t_event_a("<P-EX-001>", "blood_issued",     "2026-07-01T08:15:00+08:00", "<OP-002>", "<DEV-001>", "A", "+", "<EXAMPLE_LOT-A1>"))
    rows.append(t_event_a("<P-EX-001>", "transfusion_start","2026-07-01T08:20:00+08:00", "<OP-001>", "<DEV-001>", "A", "+", "<EXAMPLE_LOT-A1>"))
    rows.append(t_event_a("<P-EX-001>", "transfusion_end",  "2026-07-01T09:05:00+08:00", "<OP-002>", "<DEV-001>", "A", "+", "<EXAMPLE_LOT-A1>"))
    # P-EX-002 — second patient (shorter flow)
    rows.append(t_event_a("<P-EX-002>", "precheck",         "2026-07-01T09:30:00+08:00", "<OP-003>", "<DEV-002>", "O", "-", "<EXAMPLE_LOT-O2>"))
    rows.append(t_event_a("<P-EX-002>", "crossmatch_done",  "2026-07-01T09:40:00+08:00", "<OP-004>", "<DEV-002>", "O", "-", "<EXAMPLE_LOT-O2>"))
    rows.append(t_event_a("<P-EX-002>", "double_sign",      "2026-07-01T09:42:00+08:00", "<OP-003>", "<DEV-002>", "O", "-", "<EXAMPLE_LOT-O2>"))
    rows.append(t_event_a("<P-EX-002>", "double_sign",      "2026-07-01T09:43:00+08:00", "<OP-004>", "<DEV-002>", "O", "-", "<EXAMPLE_LOT-O2>"))
    rows.append(t_event_a("<P-EX-002>", "double_sign_done", "2026-07-01T09:44:00+08:00", "<OP-003>", "<DEV-002>", "O", "-", "<EXAMPLE_LOT-O2>"))
    rows.append(t_event_a("<P-EX-002>", "blood_issued",     "2026-07-01T09:45:00+08:00", "<OP-004>", "<DEV-002>", "O", "-", "<EXAMPLE_LOT-O2>"))
    rows.append(t_event_a("<P-EX-002>", "transfusion_start","2026-07-01T09:50:00+08:00", "<OP-003>", "<DEV-002>", "O", "-", "<EXAMPLE_LOT-O2>"))
    rows.append(t_event_a("<P-EX-002>", "transfusion_end",  "2026-07-01T10:25:00+08:00", "<OP-004>", "<DEV-002>", "O", "-", "<EXAMPLE_LOT-O2>"))
    return rows


def build_icu_flow():
    rows = []
    # P-EX-003 — full 8-event ICU flow (slightly compressed)
    rows.append(i_event_a("<P-EX-003>", "admit",            "2026-07-01T07:00:00+08:00", "<DEV-ICU-A>", "vital_sign", "hr", 82, "bpm"))
    rows.append(i_event_a("<P-EX-003>", "baseline_set",     "2026-07-01T07:05:00+08:00", "<DEV-ICU-A>", "vital_sign", "map", 85, "mmHg"))
    rows.append(i_event_a("<P-EX-003>", "monitoring_loop",  "2026-07-01T07:10:00+08:00", "<DEV-ICU-A>", "vital_sign", "spo2", 98, "%"))
    rows.append(i_event_a("<P-EX-003>", "sample_collected", "2026-07-01T07:15:00+08:00", "<DEV-ICU-A>", "vital_sign", "hr", 80, "bpm"))
    rows.append(i_event_a("<P-EX-003>", "sample_collected", "2026-07-01T07:20:00+08:00", "<DEV-ICU-A>", "vital_sign", "map", 88, "mmHg"))
    rows.append(i_event_a("<P-EX-003>", "alert_evaluated",  "2026-07-01T07:25:00+08:00", "<DEV-ICU-A>", "alert", "hr", 130, "bpm"))
    rows.append(i_event_a("<P-EX-003>", "monitoring_loop",  "2026-07-01T07:30:00+08:00", "<DEV-ICU-A>", "vital_sign", "spo2", 97, "%"))
    rows.append(i_event_a("<P-EX-003>", "discharge",        "2026-07-01T11:00:00+08:00", "<DEV-ICU-A>", "vital_sign", "hr", 75, "bpm"))
    # P-EX-004 — second ICU patient (10 events)
    rows.append(i_event_a("<P-EX-004>", "admit",            "2026-07-01T08:00:00+08:00", "<DEV-ICU-B>", "vital_sign", "hr", 90, "bpm"))
    rows.append(i_event_a("<P-EX-004>", "baseline_set",     "2026-07-01T08:05:00+08:00", "<DEV-ICU-B>", "vital_sign", "map", 92, "mmHg"))
    rows.append(i_event_a("<P-EX-004>", "sample_collected", "2026-07-01T08:10:00+08:00", "<DEV-ICU-B>", "vital_sign", "hr", 88, "bpm"))
    rows.append(i_event_a("<P-EX-004>", "monitoring_loop",  "2026-07-01T08:15:00+08:00", "<DEV-ICU-B>", "vital_sign", "spo2", 99, "%"))
    rows.append(i_event_a("<P-EX-004>", "sample_collected", "2026-07-01T08:20:00+08:00", "<DEV-ICU-B>", "vital_sign", "temp", 37.2, "C"))
    rows.append(i_event_a("<P-EX-004>", "sample_collected", "2026-07-01T08:25:00+08:00", "<DEV-ICU-B>", "vital_sign", "hr", 86, "bpm"))
    rows.append(i_event_a("<P-EX-004>", "alert_evaluated",  "2026-07-01T08:30:00+08:00", "<DEV-ICU-B>", "alert", "map", 65, "mmHg"))
    rows.append(i_event_a("<P-EX-004>", "monitoring_loop",  "2026-07-01T08:35:00+08:00", "<DEV-ICU-B>", "vital_sign", "spo2", 98, "%"))
    rows.append(i_event_a("<P-EX-004>", "sample_collected", "2026-07-01T08:40:00+08:00", "<DEV-ICU-B>", "vital_sign", "map", 90, "mmHg"))
    rows.append(i_event_a("<P-EX-004>", "discharge",        "2026-07-01T12:00:00+08:00", "<DEV-ICU-B>", "vital_sign", "hr", 78, "bpm"))
    return rows


def transform_to_b(events_a):
    """Re-key vendor_a shape to vendor_b shape (used to mirror the same business content)."""
    rows = []
    for e in events_a:
        # Transfusion event
        if "transfusion" in e:
            # reverse map event_type
            canon = next((k for k, v in T_EVENTS_A.items() if v == e["evtType"]), None)
            t = e["transfusion"]
            rows.append(t_event_b(
                e["patientId"], canon, e["evtTime"], e["opId"], e["devId"],
                t["BloodType"], t["RhFactor"], t["LotNo"],
            ))
        elif "icu" in e:
            canon = next((k for k, v in I_EVENTS_A.items() if v == e["evtType"]), None)
            i = e["icu"]
            rows.append(i_event_b(
                e["patientId"], canon, e["evtTime"], e["devId"],
                i["SampleKind"], i["VitalKey"], i["VitalValue"], i["UnitName"],
            ))
        else:
            raise RuntimeError("unknown event kind")
    return rows


def main():
    t_a = build_transfusion_flow()
    i_a = build_icu_flow()
    t_b = transform_to_b(t_a)
    i_b = transform_to_b(i_a)

    # sort_keys=True above so byte-order is deterministic. Both
    # vendor files contain the SAME logical events in the SAME
    # order — the only difference is field naming.
    write_jsonl(os.path.join(OUT, "transfusion.vendor_a.jsonl"), t_a)
    write_jsonl(os.path.join(OUT, "icu.vendor_a.jsonl"), i_a)
    write_jsonl(os.path.join(OUT, "transfusion.vendor_b.jsonl"), t_b)
    write_jsonl(os.path.join(OUT, "icu.vendor_b.jsonl"), i_b)
    print(f"wrote: transfusion.vendor_a={len(t_a)} icu.vendor_a={len(i_a)} "
          f"transfusion.vendor_b={len(t_b)} icu.vendor_b={len(i_b)}")


if __name__ == "__main__":
    main()