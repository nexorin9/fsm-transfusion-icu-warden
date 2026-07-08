#!/usr/bin/env python3
# screenshot.py — M5 时序图 headless 截图脚本（task #30）
#
# 输入：web/dist/timeline.html（Mermaid 静态兜底，由 fsm-warden render 生成）
# 输出：docs/screenshot-timeline.png（README 「时序图演示」章节引用）
#
# 设计要点（与 spec MVP 对齐）：
#   1. 优先使用 playwright（如果环境已安装）；否则 fallback 到
#      Google Chrome headless --screenshot（与 README 中"复现命令"一致）
#   2. viewport 1280×720（spec MVP 最小尺寸）；fullPage 截图捕获整页
#   3. 截图文件 size > 10KB、width × height ≥ 1280×720（由 screenshot_test.py
#      用 PIL 验证）
#   4. 不引入外部 python 包（requests / PIL 除外，且 PIL 是可选验证依赖）
#
# 用法（在 web/ 目录内）：
#   python3 screenshot.py
#   python3 screenshot.py --html ../dist/timeline.html --out ../docs/screenshot-timeline.png
#   python3 screenshot.py --viewport 1400x2400   # 自定义 viewport
#
# 退出码：
#   0  成功
#   2  找不到 chrome / playwright
#   3  截图失败

from __future__ import annotations

import argparse
import os
import shutil
import subprocess
import sys
import time
from pathlib import Path

# ---------- 路径常量 ----------
THIS_FILE = Path(__file__).resolve()
WEB_DIR = THIS_FILE.parent
PROJECT_ROOT = WEB_DIR.parent
DEFAULT_HTML = PROJECT_ROOT / "dist" / "timeline.html"
DEFAULT_OUT = PROJECT_ROOT / "docs" / "screenshot-timeline.png"

# ---------- 工具函数 ----------
def _log(msg: str) -> None:
    print(f"[screenshot] {msg}", flush=True)


def _parse_viewport(s: str) -> tuple[int, int]:
    """'1280x720' -> (1280, 720)；其它形式报错。"""
    try:
        w, h = s.lower().split("x", 1)
        return int(w), int(h)
    except (ValueError, AttributeError) as exc:
        raise argparse.ArgumentTypeError(
            f"viewport 必须是 WxH 形式（如 1280x720），收到：{s!r}"
        ) from exc


def _resolve_chrome() -> str | None:
    """按优先级找可执行 chromium 路径（macOS / Linux / win）。"""
    candidates = [
        # macOS
        "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
        "/Applications/Chromium.app/Contents/MacOS/Chromium",
        # Linux
        "/usr/bin/google-chrome",
        "/usr/bin/chromium",
        "/usr/bin/chromium-browser",
        # Windows
        "C:/Program Files/Google/Chrome/Application/chrome.exe",
        "C:/Program Files (x86)/Google/Chrome/Application/chrome.exe",
    ]
    for path in candidates:
        if os.path.isfile(path) and os.access(path, os.X_OK):
            return path
    # PATH 兜底
    for name in ("google-chrome", "chromium", "chromium-browser", "chrome"):
        found = shutil.which(name)
        if found:
            return found
    return None


def _try_playwright(html: Path, out: Path, viewport: tuple[int, int]) -> bool:
    """如果 playwright 已安装，用它截图；返回 True 成功。"""
    try:
        from playwright.sync_api import sync_playwright  # type: ignore
    except ImportError:
        return False
    except Exception as exc:  # noqa: BLE001
        _log(f"playwright 导入异常（非致命，回退到 chrome）：{exc}")
        return False

    w, h = viewport
    file_url = "file://" + str(html.resolve())
    out.parent.mkdir(parents=True, exist_ok=True)
    _log(f"使用 playwright：viewport={w}x{h}  url={file_url}")
    try:
        with sync_playwright() as p:
            browser = p.chromium.launch(headless=True)
            try:
                context = browser.new_context(viewport={"width": w, "height": h})
                page = context.new_page()
                page.goto(file_url, wait_until="load", timeout=30_000)
                # Mermaid 渲染需要时间（>= 700ms），且 timeline.html 内嵌
                # 的 summary 表格是同步生成；等首屏与 summary DOM 完成
                page.wait_for_load_state("networkidle", timeout=10_000)
                page.screenshot(path=str(out), full_page=True)
            finally:
                browser.close()
        return True
    except Exception as exc:  # noqa: BLE001
        _log(f"playwright 截图失败（回退到 chrome）：{exc}")
        return False


def _chrome_headless_screenshot(
    chrome: str, html: Path, out: Path, viewport: tuple[int, int]
) -> None:
    """用 Chrome --headless --screenshot 截图（旧式但稳定的兜底）。"""
    w, h = viewport
    file_url = "file://" + str(html.resolve())
    out.parent.mkdir(parents=True, exist_ok=True)
    cmd = [
        chrome,
        "--headless=new",
        "--disable-gpu",
        "--no-sandbox",
        f"--window-size={w},{h}",
        "--virtual-time-budget=7000",
        "--hide-scrollbars",
        f"--screenshot={out}",
        file_url,
    ]
    _log(f"使用 chrome headless：viewport={w}x{h}")
    _log(f"  cmd: {' '.join(cmd[:3])} … --screenshot=<out> <url>")
    start = time.time()
    proc = subprocess.run(
        cmd, check=False, capture_output=True, text=True, timeout=60
    )
    elapsed = time.time() - start
    if proc.returncode != 0:
        raise RuntimeError(
            f"chrome 退出码 {proc.returncode}（elapsed={elapsed:.1f}s）；"
            f"stderr 前 5 行：\n{proc.stderr[:800]}"
        )
    _log(f"  chrome 退出码=0，elapsed={elapsed:.1f}s")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="M5 时序图 headless 截图（playwright 优先，chrome 兜底）"
    )
    parser.add_argument(
        "--html",
        type=Path,
        default=DEFAULT_HTML,
        help=f"输入 HTML 路径（默认：{DEFAULT_OUT.relative_to(PROJECT_ROOT).parent}/timeline.html）",
    )
    parser.add_argument(
        "--out",
        type=Path,
        default=DEFAULT_OUT,
        help=f"输出 PNG 路径（默认：{DEFAULT_OUT.relative_to(PROJECT_ROOT)}）",
    )
    parser.add_argument(
        "--viewport",
        type=_parse_viewport,
        default="1280x720",
        help="viewport 尺寸 WxH（默认 1280x720）",
    )
    parser.add_argument(
        "--force-chrome",
        action="store_true",
        help="强制使用 chrome headless（跳过 playwright）",
    )
    args = parser.parse_args(argv)

    if not args.html.exists():
        print(
            f"[screenshot] 错误：HTML 不存在 {args.html}；请先跑 'make render'",
            file=sys.stderr,
        )
        return 3

    # 1) 尝试 playwright
    if not args.force_chrome and _try_playwright(args.html, args.out, args.viewport):
        pass
    else:
        # 2) 回退到 chrome headless
        chrome = _resolve_chrome()
        if chrome is None:
            print(
                "[screenshot] 错误：未找到 google-chrome / chromium / playwright；"
                "请安装其中之一（macOS: brew install --cask google-chrome）。",
                file=sys.stderr,
            )
            return 2
        _chrome_headless_screenshot(chrome, args.html, args.out, args.viewport)

    # 3) 输出大小自检（轻量）
    if not args.out.exists():
        print(f"[screenshot] 错误：未生成 {args.out}", file=sys.stderr)
        return 3
    size_kb = args.out.stat().st_size / 1024.0
    _log(f"✓ 截图已保存 {args.out}（{size_kb:.1f} KB）")
    if size_kb < 10:
        print(
            f"[screenshot] 警告：截图 < 10KB（{size_kb:.1f}KB），可能被截空",
            file=sys.stderr,
        )
        return 3
    return 0


if __name__ == "__main__":
    sys.exit(main())
