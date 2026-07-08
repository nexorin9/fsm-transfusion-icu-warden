#!/usr/bin/env python3
"""
samples/_gen_vendor_c.py

Generate vendor-c flavoured samples (Chinese keys + full-width ASCII
values) from the canonical-form transfusion.normal.jsonl and
icu.normal.jsonl.

Vendor-c represents a Chinese HIS vendor that emits JSON exports
with:

  - Chinese field names (e.g. "patient_姓名" instead of
    "patient_placeholder")
  - Full-width ASCII digits and punctuation (e.g. "２０２６－０７－０１"
    instead of "2026-07-01") — the natural IME habit when typing on a
    Chinese keyboard.

The fsm-warden adapter layer must collapse this back to the
canonical form on read. This script just produces the input
fixture; the adapter's normalisation is verified in
engine/internal/ingest/adapter_multivendor_test.go and in
e2e/fixture.adapter_multivendor.sh.

Run from project root:

    python3 samples/_gen_vendor_c.py

Outputs (overwrites):

    samples/transfusion.vendor_c.jsonl
    samples/icu.vendor_c.jsonl
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SAMPLES = ROOT / "samples"

# Inverse of vendor_c.json FieldMap / NestedMap. Keep keys sorted for
# deterministic output.
TOP_INVERSE = {
    "patient_placeholder":     "patient_姓名",
    "operator_id_placeholder": "操作员_编号",
    "device_id_placeholder":   "设备_编号",
    "encounter_id":            "就诊_编号",
    "event_type":              "事件_类型",
    "timestamp":               "事件_时间",
}
NESTED_INVERSE = {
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


def to_vendor_c(obj: dict) -> dict:
    """Rename canonical keys to vendor-c (Chinese) keys."""
    renamed: dict = {}
    for k, v in obj.items():
        if k in TOP_INVERSE:
            renamed[TOP_INVERSE[k]] = v
        else:
            renamed[k] = v
    for parent_key, inverse_child in NESTED_INVERSE.items():
        child = renamed.get(parent_key)
        if not isinstance(child, dict):
            continue
        new_child: dict = {}
        for ck, cv in child.items():
            if ck in inverse_child:
                new_child[inverse_child[ck]] = cv
            else:
                new_child[ck] = cv
        renamed[parent_key] = new_child
    return renamed


def to_full_width(s: str) -> str:
    """Map half-width printable ASCII to full-width; leave CJK alone."""
    out_chars: list[str] = []
    for ch in s:
        code = ord(ch)
        if 0x21 <= code <= 0x7E:
            out_chars.append(chr(code + 0xFEE0))
        else:
            out_chars.append(ch)
    return "".join(out_chars)


def convert_file(in_path: Path, out_path: Path) -> int:
    if not in_path.exists():
        print(f"WARN: missing {in_path}, skipping", file=sys.stderr)
        return 0
    n = 0
    with in_path.open("r", encoding="utf-8") as fin, \
         out_path.open("w", encoding="utf-8") as fout:
        for line in fin:
            line = line.strip()
            if not line:
                continue
            obj = json.loads(line)
            renamed = to_vendor_c(obj)
            # Apply full-width ASCII mapping to the entire JSON string
            # so dates / punctuation become full-width.
            json_str = json.dumps(renamed, ensure_ascii=False, sort_keys=True)
            full_width = to_full_width(json_str)
            fout.write(full_width + "\n")
            n += 1
    return n


def main() -> int:
    total = 0
    for domain in ("transfusion", "icu"):
        src = SAMPLES / f"{domain}.normal.jsonl"
        dst = SAMPLES / f"{domain}.vendor_c.jsonl"
        n = convert_file(src, dst)
        print(f"[vendor-c] {domain}: {n} rows → {dst.relative_to(ROOT)}")
        total += n
    print(f"[vendor-c] total: {total} rows")
    return 0


if __name__ == "__main__":
    sys.exit(main())