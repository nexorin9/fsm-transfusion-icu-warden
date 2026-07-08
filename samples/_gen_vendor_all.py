#!/usr/bin/env python3
"""
samples/_gen_vendor_all.py

Generate vendor_a / vendor_b / vendor_c shaped samples from the
canonical-form *.normal.jsonl files.

Three flavours, one logical event per row, byte-aligned across all
three files. This is what fixture.adapter_multivendor.sh needs in
order to prove that the three adapters normalise to the same
canonical output.

  - vendor_a: camelCase top + nested PascalCase + ALL_CAPS enums
  - vendor_b: PascalCase top + nested PascalCase (different) + hyphen enums
  - vendor_c: Chinese keys + full-width ASCII values

Run from project root:

    python3 samples/_gen_vendor_all.py

Overwrites:

    samples/transfusion.vendor_a.jsonl
    samples/transfusion.vendor_b.jsonl
    samples/transfusion.vendor_c.jsonl
    samples/icu.vendor_a.jsonl
    samples/icu.vendor_b.jsonl
    samples/icu.vendor_c.jsonl
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SAMPLES = ROOT / "samples"

# ---------- vendor_a (camelCase + ALL_CAPS enums) ----------
A_TOP = {
    "patient_placeholder":     "patientId",
    "operator_id_placeholder": "opId",
    "device_id_placeholder":   "devId",
    "encounter_id":            "encounterId",
    "event_type":              "evtType",
    "timestamp":               "evtTime",
}
A_NESTED = {
    "transfusion": {
        "abo":    "BloodType",
        "rh":     "RhFactor",
        "lot_id": "LotNo",
    },
    "icu": {
        "sample_type": "SampleKind",
        "vital_sign":  "VitalKey",
        "value":       "VitalValue",
        "unit":        "UnitName",
        "alert_flag":  "IsAlert",
    },
}
A_EVENT = {
    "precheck":         "PRECHECK",
    "crossmatch_done":  "CROSSMATCH_DONE",
    "double_sign":      "DOUBLE_SIGN",
    "double_sign_done": "DOUBLE_SIGN_DONE",
    "blood_issued":     "BLOOD_ISSUED",
    "transfusion_start":"TRANSFUSION_START",
    "transfusion_end":  "TRANSFUSION_END",
    "admit":            "ADMIT",
    "baseline_set":     "BASELINE_SET",
    "monitoring_loop":  "MONITORING_LOOP",
    "sample_collected": "SAMPLE_COLLECTED",
    "alert_evaluated":  "ALERT_EVALUATED",
    "discharge":        "DISCHARGE",
}
A_DOMAIN = {"transfusion": "TRANSFUSION", "icu": "ICU"}

# ---------- vendor_b (PascalCase + hyphen enums) ----------
B_TOP = {
    "patient_placeholder":     "PatientId",
    "operator_id_placeholder": "PractId",
    "device_id_placeholder":   "DevId",
    "encounter_id":            "EncounterId",
    "event_type":              "EventCode",
    "timestamp":               "EventTime",
}
B_NESTED = {
    "transfusion": {
        "abo":    "ABOType",
        "rh":     "Rhesus",
        "lot_id": "LotNumber",
    },
    "icu": {
        "sample_type": "SampleClass",
        "vital_sign":  "VitalName",
        "value":       "Measured",
        "unit":        "UnitText",
        "alert_flag":  "Alert",
    },
}
B_EVENT = {
    "precheck":         "pre-check",
    "crossmatch_done":  "crossmatch-done",
    "double_sign":      "double-sign",
    "double_sign_done": "double-sign-done",
    "blood_issued":     "blood-issued",
    "transfusion_start":"transfusion-start",
    "transfusion_end":  "transfusion-end",
    "admit":            "admit",
    "baseline_set":     "baseline-set",
    "monitoring_loop":  "monitoring-loop",
    "sample_collected": "sample-collected",
    "alert_evaluated":  "alert-evaluated",
    "discharge":        "discharge",
}
B_DOMAIN = {"transfusion": "trans", "icu": "icu"}

# ---------- vendor_c (Chinese keys + full-width ASCII) ----------
C_TOP = {
    "patient_placeholder":     "patient_姓名",
    "operator_id_placeholder": "操作员_编号",
    "device_id_placeholder":   "设备_编号",
    "encounter_id":            "就诊_编号",
    "event_type":              "事件_类型",
    "timestamp":               "事件_时间",
}
C_NESTED = {
    "transfusion": {
        "abo":    "血型_ABO",
        "rh":     "血型_RH",
        "lot_id": "批次_编号",
    },
    "icu": {
        "sample_type": "样本_类型",
        "vital_sign":  "生命体征_名称",
        "value":       "测量_值",
        "unit":        "单位",
        "alert_flag":  "告警_标记",
    },
}
C_EVENT = {
    "precheck":         "核对前",
    "crossmatch_done":  "交叉配血完成",
    "double_sign":      "双人核对",
    "double_sign_done": "双人核对完成",
    "blood_issued":     "血液发出",
    "transfusion_start":"输血开始",
    "transfusion_end":  "输血结束",
    "admit":            "入院",
    "baseline_set":     "基线建立",
    "monitoring_loop":  "监护循环",
    "sample_collected": "样本采集",
    "alert_evaluated":  "告警评估",
    "discharge":        "出院",
}
C_DOMAIN = {"transfusion": "输血", "icu": "重症"}


def rename(obj: dict, top: dict, nested: dict) -> dict:
    """Rename canonical keys to vendor keys per the inverse maps."""
    out: dict = {}
    for k, v in obj.items():
        if k in top:
            out[top[k]] = v
        else:
            out[k] = v
    for parent_key, child_map in nested.items():
        child = out.get(parent_key)
        if not isinstance(child, dict):
            continue
        new_child: dict = {}
        for ck, cv in child.items():
            if ck in child_map:
                new_child[child_map[ck]] = cv
            else:
                new_child[ck] = cv
        out[parent_key] = new_child
    return out


def rewrite_enums(obj: dict, event_map: dict, domain_map: dict) -> dict:
    """Apply enum-map rewrites to event_type and domain values."""
    out = dict(obj)
    if "event_type" in out and isinstance(out["event_type"], str):
        if out["event_type"] in event_map:
            out["event_type"] = event_map[out["event_type"]]
    if "domain" in out and isinstance(out["domain"], str):
        if out["domain"] in domain_map:
            out["domain"] = domain_map[out["domain"]]
    return out


def to_full_width(s: str) -> str:
    """Map half-width printable ASCII to full-width; CJK unchanged."""
    return "".join(
        chr(ord(ch) + 0xFEE0) if 0x21 <= ord(ch) <= 0x7E else ch
        for ch in s
    )


def write_jsonl(path: Path, rows: list[str]) -> None:
    with path.open("w", encoding="utf-8") as f:
        for r in rows:
            f.write(r + "\n")


def convert(in_path: Path, vendor: str) -> list[str]:
    """Read canonical JSONL, return list of vendor-flavoured JSONL lines."""
    if vendor == "a":
        top, nested, emap, dmap = A_TOP, A_NESTED, A_EVENT, A_DOMAIN
    elif vendor == "b":
        top, nested, emap, dmap = B_TOP, B_NESTED, B_EVENT, B_DOMAIN
    elif vendor == "c":
        top, nested, emap, dmap = C_TOP, C_NESTED, C_EVENT, C_DOMAIN
    else:
        raise ValueError(vendor)

    out_lines: list[str] = []
    with in_path.open("r", encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            obj = json.loads(line)
            renamed = rename(obj, top, nested)
            rewritten = rewrite_enums(renamed, emap, dmap)
            json_str = json.dumps(rewritten, ensure_ascii=False, sort_keys=True)
            if vendor == "c":
                json_str = to_full_width(json_str)
            out_lines.append(json_str)
    return out_lines


def main() -> int:
    totals = {v: 0 for v in ("a", "b", "c")}
    for domain in ("transfusion", "icu"):
        src = SAMPLES / f"{domain}.normal.jsonl"
        if not src.exists():
            print(f"WARN: missing {src}, skipping", file=sys.stderr)
            continue
        a_rows = convert(src, "a")
        b_rows = convert(src, "b")
        c_rows = convert(src, "c")
        n = min(len(a_rows), len(b_rows), len(c_rows))
        a_rows, b_rows, c_rows = a_rows[:n], b_rows[:n], c_rows[:n]
        write_jsonl(SAMPLES / f"{domain}.vendor_a.jsonl", a_rows)
        write_jsonl(SAMPLES / f"{domain}.vendor_b.jsonl", b_rows)
        write_jsonl(SAMPLES / f"{domain}.vendor_c.jsonl", c_rows)
        for v, rows in (("a", a_rows), ("b", b_rows), ("c", c_rows)):
            totals[v] += len(rows)
        print(f"[vendor-all] {domain}: {n} rows × 3 vendors")
    print(f"[vendor-all] totals: a={totals['a']} b={totals['b']} c={totals['c']}")
    return 0


if __name__ == "__main__":
    sys.exit(main())