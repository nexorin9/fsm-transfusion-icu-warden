#!/usr/bin/env python3
# screenshot_test.py — M5 时序图截图验收测试（task #30）
#
# 验收门（与 spec.md MVP + task #30 steps 3 对齐）：
#   1. 截图文件存在
#   2. 文件 size > 10KB（防止空白截屏）
#   3. PNG 头部 width × height ≥ 1280×720（用 PIL 读 PNG 头部）
#   4. （可选）若 dist/timeline.html 存在，HTML 体积 > 5KB（Mermaid 真实渲染产物）
#
# 用法：
#   python3 web/screenshot_test.py
#   python3 web/screenshot_test.py --png docs/screenshot-timeline.png
#   python3 web/screenshot_test.py --html dist/timeline.html
#
# 退出码：
#   0  全部断言通过
#   非 0  至少一项断言失败

from __future__ import annotations

import argparse
import os
import sys
from pathlib import Path

THIS_FILE = Path(__file__).resolve()
WEB_DIR = THIS_FILE.parent
PROJECT_ROOT = WEB_DIR.parent

DEFAULT_PNG = PROJECT_ROOT / "docs" / "screenshot-timeline.png"
DEFAULT_HTML = PROJECT_ROOT / "dist" / "timeline.html"

# spec MVP 验收最小尺寸
MIN_W = 1280
MIN_H = 720
MIN_PNG_BYTES = 10 * 1024  # 10KB
MIN_HTML_BYTES = 5 * 1024  # 5KB（防 HTML 也是空白）


def _read_png_size(path: Path) -> tuple[int, int]:
    """读 PNG 头部 IHDR 拿 width/height（不依赖 PIL 的退化路径）。"""
    with open(path, "rb") as f:
        head = f.read(24)
    if len(head) < 24 or head[:8] != b"\x89PNG\r\n\x1a\n":
        raise ValueError(f"{path} 不是合法 PNG（magic bytes 不匹配）")
    # IHDR 在第 8 字节起，width/height 在 16-23 字节
    w = int.from_bytes(head[16:20], "big", signed=False)
    h = int.from_bytes(head[20:24], "big", signed=False)
    return w, h


def _read_png_size_pil(path: Path) -> tuple[int, int]:
    """PIL 路径（更鲁棒，但需要 pillow）。"""
    from PIL import Image  # type: ignore
    with Image.open(path) as img:
        return img.size  # (width, height)


def check_png(png: Path) -> list[str]:
    """返回失败原因列表（空 = 全部通过）。"""
    errs: list[str] = []
    if not png.exists():
        return [f"PNG 不存在：{png}"]
    size = png.stat().st_size
    if size < MIN_PNG_BYTES:
        errs.append(
            f"PNG 文件 size={size}B < {MIN_PNG_BYTES}B（防空白截屏失败）"
        )
    # 读尺寸：先 PIL，后字节头部
    try:
        try:
            w, h = _read_png_size_pil(png)
        except ImportError:
            w, h = _read_png_size(png)
    except Exception as exc:  # noqa: BLE001
        return [f"读 PNG 尺寸失败：{exc}"]
    if w < MIN_W or h < MIN_H:
        errs.append(
            f"PNG 尺寸 {w}×{h} < {MIN_W}×{MIN_H}（spec MVP viewport 下限）"
        )
    return errs


def check_html(html: Path) -> list[str]:
    """HTML 体积粗检（防 HTML 空白导致截图无内容）。"""
    if not html.exists():
        return [f"HTML 不存在：{html}（不影响 PNG 验收，仅作 warning）"]
    size = html.stat().st_size
    if size < MIN_HTML_BYTES:
        return [f"HTML 文件 size={size}B < {MIN_HTML_BYTES}B（防空白 source）"]
    return []


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="M5 时序图截图验收（PNG 尺寸 / 体积 / HTML 体积）"
    )
    parser.add_argument(
        "--png", type=Path, default=DEFAULT_PNG, help=f"待验 PNG（默认 {DEFAULT_PNG.relative_to(PROJECT_ROOT)}）"
    )
    parser.add_argument(
        "--html",
        type=Path,
        default=DEFAULT_HTML,
        help=f"源 HTML（默认 {DEFAULT_HTML.relative_to(PROJECT_ROOT)}）",
    )
    parser.add_argument(
        "--strict-html", action="store_true", help="HTML 缺失/过小也视为错误（默认仅 warning）"
    )
    args = parser.parse_args(argv)

    print(f"[screenshot_test] PNG : {args.png}")
    print(f"[screenshot_test] HTML: {args.html}")
    print(f"[screenshot_test] spec: width×height ≥ {MIN_W}×{MIN_H}, size > {MIN_PNG_BYTES}B")

    png_errs = check_png(args.png)
    html_errs = check_html(args.html)
    if args.strict_html:
        errs = png_errs + html_errs
    else:
        errs = png_errs
        if html_errs:
            print(f"[screenshot_test] WARNING: {'; '.join(html_errs)}")

    if errs:
        print("[screenshot_test] FAIL:")
        for e in errs:
            print(f"  - {e}")
        return 1

    # 通过 —— 打印摘要
    try:
        try:
            w, h = _read_png_size_pil(args.png)
        except ImportError:
            w, h = _read_png_size(args.png)
    except Exception:  # noqa: BLE001
        w, h = (-1, -1)
    size_kb = args.png.stat().st_size / 1024.0
    print(
        f"[screenshot_test] PASS: {args.png.name} {w}×{h} px, {size_kb:.1f} KB"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
