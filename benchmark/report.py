#!/usr/bin/env python3
"""report.py — M4 benchmark SVG report generator.

Reads `fsm_vs_baseline.json` (produced by `run_benchmark.py`) and
emits `fsm_vs_baseline.svg` — a bar chart comparing the FSM engine
and the "tired nurse" baseline simulator on three metrics:

  - precision
  - recall
  - f1

The SVG is offline / no-external-deps (pure matplotlib svg backend,
no JavaScript), so the chart can be embedded directly into a
GitHub-flavored markdown README (or attached to a 飞检 PDF report
as a static image).

The script also writes `fsm_vs_baseline_report.md` — a small
machine-generated summary of the same numbers in markdown table
form (used in benchmark/README.md and the top-level README).

Usage::

    python3 benchmark/report.py \
        --in benchmark/fsm_vs_baseline.json \
        --svg benchmark/fsm_vs_baseline.svg \
        --md benchmark/fsm_vs_baseline_report.md
"""
from __future__ import annotations

import argparse
import json
import os
import sys
from typing import Any, Dict, List, Tuple

# Force matplotlib to use the *SVG* backend. This avoids any
# X-server / display requirement and is safe in CI.
import matplotlib
matplotlib.use("Agg")  # noqa: E402
import matplotlib.pyplot as plt  # noqa: E402
from matplotlib import font_manager  # noqa: E402


def _pick_cjk_font() -> str:
    """Pick a CJK-capable font available on this system.

    macOS typically has Hiragino Sans GB / Heiti TC; Linux distros
    ship Noto Sans CJK; CI images may have none. The function
    falls back to the default sans-serif and emits a warning so the
    generated SVG is still correct (just with squares for CJK)."""
    candidates = [
        "Hiragino Sans GB",
        "Heiti TC",
        "Heiti SC",
        "PingFang SC",
        "STHeiti",
        "Noto Sans CJK SC",
        "Noto Sans CJK TC",
        "Source Han Sans CN",
    ]
    available = {f.name for f in font_manager.fontManager.ttflist}
    for name in candidates:
        if name in available:
            return name
    return "sans-serif"


# Apply the picked font globally so all CJK text renders.  This
# intentionally lives before any plotting happens.
plt.rcParams["font.sans-serif"] = [_pick_cjk_font(), "DejaVu Sans"]
plt.rcParams["axes.unicode_minus"] = False


# Colors are picked to be friendly to most README themes and to
# distinguish the two detectors at a glance.  FSM = teal-ish
# (darker), baseline = warm orange.
FSM_COLOR = "#1f6f8b"
BASELINE_COLOR = "#d97a3a"
BG_COLOR = "#ffffff"
TEXT_COLOR = "#222222"


def _load(path: str) -> Dict[str, Any]:
    with open(path, "r", encoding="utf-8") as fh:
        return json.load(fh)


def _bar_chart_svg(payload: Dict[str, Any], out_path: str) -> None:
    """Render a grouped bar chart (FSM vs baseline) for the three
    detection-quality metrics and save it as inline SVG."""
    metrics: List[str] = ["precision", "recall", "f1"]
    fsm_vals: List[float] = [float(payload["fsm"][m]) for m in metrics]
    base_vals: List[float] = [float(payload["baseline"][m]) for m in metrics]

    fig, ax = plt.subplots(figsize=(7.5, 4.2), dpi=120)
    fig.patch.set_facecolor(BG_COLOR)
    ax.set_facecolor(BG_COLOR)

    x = list(range(len(metrics)))
    width = 0.36

    bars_fsm = ax.bar(
        [i - width / 2 for i in x],
        fsm_vals,
        width=width,
        color=FSM_COLOR,
        label="FSM 引擎（确定性归一）",
    )
    bars_base = ax.bar(
        [i + width / 2 for i in x],
        base_vals,
        width=width,
        color=BASELINE_COLOR,
        label="护士长人工复核 baseline",
    )

    for bars in (bars_fsm, bars_base):
        for bar in bars:
            height = bar.get_height()
            ax.annotate(
                f"{height:.2f}",
                xy=(bar.get_x() + bar.get_width() / 2, height),
                xytext=(0, 4),
                textcoords="offset points",
                ha="center",
                va="bottom",
                fontsize=9,
                color=TEXT_COLOR,
            )

    ax.set_xticks(x)
    ax.set_xticklabels(
        ["Precision (精确率)", "Recall (召回率)", "F1 (调和均值)"],
        fontsize=10,
        color=TEXT_COLOR,
    )
    ax.set_ylim(0, 1.08)
    ax.set_ylabel("分数（0–1）", fontsize=10, color=TEXT_COLOR)
    ax.set_title(
        "M4 红队 benchmark：FSM 引擎 vs 护士长人工复核 baseline",
        fontsize=12,
        color=TEXT_COLOR,
        pad=12,
    )
    ax.legend(loc="upper right", fontsize=9, frameon=False)
    ax.grid(axis="y", linestyle=":", alpha=0.4, color="#cccccc")
    ax.spines["top"].set_visible(False)
    ax.spines["right"].set_visible(False)
    ax.spines["left"].set_color("#888888")
    ax.spines["bottom"].set_color("#888888")
    ax.tick_params(colors=TEXT_COLOR)

    samples = int(payload.get("samples", 0))
    kinds = ", ".join(payload.get("kinds", [])) or "—"
    seed = payload.get("seed", "—")
    fsm_recall = float(payload["fsm"]["recall"])
    verdict = "✅ 通过" if fsm_recall >= 0.9 else "❌ 未通过"
    fig.text(
        0.5,
        0.01,
        f"样本：{samples}（kinds: {kinds}）· seed: {seed} · "
        f"FSM 召回 {fsm_recall:.4f}  · spec MVP-3 门槛 ≥ 0.9：{verdict}",
        ha="center",
        fontsize=8,
        color="#666666",
    )

    fig.tight_layout(rect=(0, 0.04, 1, 1))
    fig.savefig(out_path, format="svg", facecolor=BG_COLOR, bbox_inches="tight")
    plt.close(fig)


def _markdown_table(payload: Dict[str, Any]) -> str:
    """Render a small markdown table that mirrors the SVG (used in
    the README and as a fallback for non-image viewers)."""
    metrics: List[Tuple[str, str]] = [
        ("Precision", "precision"),
        ("Recall", "recall"),
        ("F1", "f1"),
    ]
    samples = int(payload.get("samples", 0))
    kinds = ", ".join(payload.get("kinds", [])) or "—"
    seed = payload.get("seed", "—")
    rejected = bool(payload.get("rejected", False))
    rejection_reason = payload.get("rejection_reason") or "—"

    fsm_t = float(payload["fsm"]["time_ms"])
    base_t = float(payload["baseline"]["time_ms"])
    fsm_mode = payload.get("fsm_mode", "cli")

    lines: List[str] = []
    lines.append("| Detector | Precision | Recall | F1 | time (ms) |")
    lines.append("|----------|----------:|-------:|---:|----------:|")
    lines.append(
        f"| **FSM 引擎**（`{fsm_mode}`） | "
        f"{float(payload['fsm']['precision']):.4f} | "
        f"{float(payload['fsm']['recall']):.4f} | "
        f"{float(payload['fsm']['f1']):.4f} | "
        f"{fsm_t:.2f} |"
    )
    lines.append(
        f"| Baseline（护士长）  | "
        f"{float(payload['baseline']['precision']):.4f} | "
        f"{float(payload['baseline']['recall']):.4f} | "
        f"{float(payload['baseline']['f1']):.4f} | "
        f"{base_t:.2f} |"
    )
    lines.append("")
    lines.append(
        f"样本数：{samples}  · kinds：{kinds}  · seed：{seed}  "
        f"· rejected：{str(rejected).lower()}（{rejection_reason}）"
    )
    return "\n".join(lines)


def main(argv: List[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--in", dest="in_path", required=True,
                        help="Path to fsm_vs_baseline.json (input)")
    parser.add_argument("--svg", dest="svg_path", required=True,
                        help="Path to fsm_vs_baseline.svg (output)")
    parser.add_argument("--md", dest="md_path", required=False, default=None,
                        help="Optional markdown table output path")
    args = parser.parse_args(argv)

    if not os.path.exists(args.in_path):
        print(f"ERROR: input JSON not found: {args.in_path}", file=sys.stderr)
        return 2
    payload = _load(args.in_path)

    # sanity: required top-level keys
    for k in ("fsm", "baseline", "samples", "kinds"):
        if k not in payload:
            print(f"ERROR: input JSON missing top-level key: {k}", file=sys.stderr)
            return 2

    os.makedirs(os.path.dirname(os.path.abspath(args.svg_path)) or ".", exist_ok=True)
    _bar_chart_svg(payload, args.svg_path)
    print(f"wrote SVG: {args.svg_path}")

    if args.md_path:
        os.makedirs(os.path.dirname(os.path.abspath(args.md_path)) or ".", exist_ok=True)
        with open(args.md_path, "w", encoding="utf-8") as fh:
            fh.write("# M4 红队 benchmark · FSM vs baseline\n\n")
            fh.write("> 自动生成自 `fsm_vs_baseline.json`，与 SVG 内容一致。\n\n")
            fh.write(_markdown_table(payload))
            fh.write("\n")
        print(f"wrote markdown table: {args.md_path}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
