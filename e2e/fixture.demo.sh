#!/usr/bin/env bash
# e2e/fixture.demo.sh — task #36 `make demo` 一键闭环端到端验证
#
# 验收门（task #36 / spec MVP 故事 1+4+5）：
#   1. `make demo` 在 ≤ 300 秒内跑通
#   2. exit code = 0
#   3. 全流程输出 4 个产物：samples/injected.jsonl + dist/timeline.json +
#      dist/timeline.html + evidence.jsonld.zip
#   4. 任一步骤失败立即 exit code ≠ 0 并打印步骤名
#
# 跑法（在项目子目录根）：
#   bash e2e/fixture.demo.sh
#
# 退出码：
#   0   全流程 ≤ 300s 跑通
#   124 超时（DEMO TIMEOUT）
#   其它 步骤失败（带步骤名 + 退出码 + stderr tail）

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

ERR_LOG="${ROOT}/logs/e2e.demo.stderr.log"
mkdir -p "${ROOT}/logs"
: > "$ERR_LOG"

# 允许 CI 用 DEMO_TIMEOUT_SEC 覆盖默认 300s
DEMO_TIMEOUT_SEC="${DEMO_TIMEOUT_SEC:-300}"

on_err() {
    local exit_code=$?
    local step_name=$1
    local lineno=$2
    echo "" >&2
    echo "========================================" >&2
    echo "e2e/fixture.demo.sh 失败" >&2
    echo "  步骤 : $step_name" >&2
    echo "  行号 : $lineno" >&2
    echo "  退出码: $exit_code" >&2
    echo "  stderr (前 10 行):" >&2
    tail -n 10 "$ERR_LOG" 2>/dev/null >&2 || echo "  (无)" >&2
    echo "========================================" >&2
    exit "$exit_code"
}

echo "==========================================="
echo "  e2e: make demo 一键闭环 (task #36)"
echo "  工作目录   : $ROOT"
echo "  超时阈值   : ${DEMO_TIMEOUT_SEC}s"
echo "  当前时间   : $(date '+%Y-%m-%d %H:%M:%S')"
echo "==========================================="
echo ""

# ---------- 步骤 1/4：清空上轮 demo 产物 ----------
trap 'on_err "1/4 清理上轮 demo 产物" $LINENO' ERR
echo "[1/4] 清理上轮 demo 产物 ..."
rm -f samples/injected.jsonl
rm -f dist/replay.buckets.jsonl dist/timeline.json dist/timeline.html
rm -f evidence.jsonld.zip
echo "    -> dist/ + samples/injected.jsonl + evidence.jsonld.zip 已清空"
echo ""

# ---------- 步骤 2/4：跑 make demo ----------
trap 'on_err "2/4 make demo" $LINENO' ERR
echo "[2/4] make demo (目标: ≤ ${DEMO_TIMEOUT_SEC}s) ..."
START_TS=$(date +%s)

# 用 python 子进程包装实现超时（macOS 上无 GNU coreutils timeout）
DEMO_EXIT=$(python3 -c "
import subprocess, sys, time, os
try:
    proc = subprocess.Popen(['make', 'demo'], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                            preexec_fn=os.setsid if hasattr(os, 'setsid') else None)
    deadline = time.time() + ${DEMO_TIMEOUT_SEC}
    while proc.poll() is None:
        if time.time() > deadline:
            try: os.killpg(os.getpgid(proc.pid), 15)
            except OSError: pass
            time.sleep(0.5)
            try: os.killpg(os.getpgid(proc.pid), 9)
            except OSError: pass
            sys.exit(124)
        time.sleep(0.5)
    sys.exit(proc.returncode)
except KeyboardInterrupt:
    try: os.killpg(os.getpgid(proc.pid), 9)
    except OSError: pass
    sys.exit(130)
")
DEMO_EXIT=$?

END_TS=$(date +%s)
ELAPSED=$((END_TS - START_TS))

if [ "$DEMO_EXIT" -eq 124 ]; then
    echo "" >&2
    echo "========================================" >&2
    echo "DEMO TIMEOUT (${DEMO_TIMEOUT_SEC}s): actual=${ELAPSED}s" >&2
    echo "========================================" >&2
    exit 124
fi
if [ "$DEMO_EXIT" -ne 0 ]; then
    echo "FAIL: make demo exit code = $DEMO_EXIT (actual ${ELAPSED}s)" >&2
    exit "$DEMO_EXIT"
fi
echo "    -> make demo exit 0 (${ELAPSED}s)"
echo ""

# ---------- 步骤 3/4：验证关键产物齐全 ----------
trap 'on_err "3/4 验证产物" $LINENO' ERR
echo "[3/4] 验证 make demo 关键产物 ..."
declare -a REQUIRED=(
    "samples/injected.jsonl"
    "dist/timeline.json"
    "dist/timeline.html"
    "evidence.jsonld.zip"
)
for f in "${REQUIRED[@]}"; do
    if [ ! -s "$f" ]; then
        echo "FAIL: 缺少或空文件: $f" >&2
        exit 2
    fi
    SIZE=$(stat -f %z "$f" 2>/dev/null || stat -c %s "$f")
    echo "    -> $f = $((SIZE / 1024)) KB"
done

# 3 类漏洞验证（spec MVP 故事 1）
for kind in out_of_order missing premature; do
    COUNT=$(grep -c "\"$kind\"" dist/timeline.json || true)
    [ "$COUNT" -ge 1 ] || { echo "FAIL: dist/timeline.json 缺少 $kind 漏洞"; exit 3; }
done
echo "    -> premature / missing / out_of_order 3 类漏洞均被检出"
echo ""

# ---------- 步骤 4/4：汇总报告 ----------
trap 'on_err "4/4 汇总" $LINENO' ERR
echo "[4/4] 汇总 ..."
TL_SIZE=$(stat -f %z dist/timeline.json | tr -d ' ')
HTML_SIZE=$(stat -f %z dist/timeline.html | tr -d ' ')
ZIP_SIZE=$(stat -f %z evidence.jsonld.zip | tr -d ' ')
N_INJ=$(wc -l < samples/injected.jsonl | tr -d ' ')
N_BUCKETS=$(wc -l < dist/replay.buckets.jsonl 2>/dev/null || echo "0")
N_BUCKETS=$(echo "$N_BUCKETS" | tr -d ' ')

# 把本次 demo 实际时长落 e2e/demo_timing.tsv 以便跨轮对比
TSV_FILE="${ROOT}/e2e/demo_timing.tsv"
if [ ! -f "$TSV_FILE" ]; then
    printf 'timestamp\telapsed_sec\tinjected_events\treplay_buckets\ttimeline_json_kb\ttimeline_html_kb\tevidence_zip_kb\n' > "$TSV_FILE"
fi
printf '%s\t%d\t%s\t%s\t%d\t%d\t%d\n' \
    "$(date '+%Y-%m-%d %H:%M:%S')" \
    "$ELAPSED" \
    "$N_INJ" \
    "$N_BUCKETS" \
    "$((TL_SIZE / 1024))" \
    "$((HTML_SIZE / 1024))" \
    "$((ZIP_SIZE / 1024))" \
    >> "$TSV_FILE"

echo "==========================================="
echo "  ✓ e2e/fixture.demo.sh 验收通过"
echo "    make demo 实际耗时  : ${ELAPSED}s (阈值 ${DEMO_TIMEOUT_SEC}s)"
echo "    samples/injected    : $N_INJ 条事件"
echo "    replay.buckets      : $N_BUCKETS 个 encounter 桶"
echo "    dist/timeline.json  : $((TL_SIZE / 1024)) KB"
echo "    dist/timeline.html  : $((HTML_SIZE / 1024)) KB"
echo "    evidence.jsonld.zip : $((ZIP_SIZE / 1024)) KB"
echo "    时长记录            : e2e/demo_timing.tsv (已追加)"
echo "==========================================="
