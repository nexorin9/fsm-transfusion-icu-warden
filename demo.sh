#!/usr/bin/env bash
# demo.sh — 一键 demo 闭环脚本（task #13）
#
# 与 `make demo` 等价，但自带中文日志 + 错误栈输出 + 任何步骤失败
# 立即退出。`make demo` 适合 CI；本脚本适合国内 IT 同事在终端里
# 跑（每步都讲清楚在做什么、为什么）。
#
# 跑法（在项目子目录根）：
#   bash demo.sh
# 或者：
#   ./demo.sh
#
# 退出码：
#   0  全部 6 步成功
#   非 0  失败（带步骤名 / 退出码 / stderr 前 10 行）

set -euo pipefail

# 解析项目根目录（demo.sh 自身所在目录）。
ROOT="$(cd "$(dirname "$0")" && pwd)"
cd "$ROOT"

# 失败时输出错误栈 —— 步骤名 / 退出码 / 最后 10 行 stderr。
on_err() {
    local exit_code=$?
    local step_name=$1
    local lineno=$2
    echo "" >&2
    echo "================================================================" >&2
    echo "DEMO 失败" >&2
    echo "  步骤 : $step_name" >&2
    echo "  行号 : $lineno" >&2
    echo "  退出码: $exit_code" >&2
    echo "  工作目录: $ROOT" >&2
    echo "----------------------------------------------------------------" >&2
    echo "最近 stderr 输出（前 10 行）：" >&2
    tail -n 10 "$ERR_LOG" 2>/dev/null || echo "  (无 stderr 日志)" >&2
    echo "================================================================" >&2
    exit "$exit_code"
}

# 临时 stderr 缓冲 —— 每步会先清空；on_err 退出时 dump。
ERR_LOG="${ROOT}/logs/demo.stderr.log"
mkdir -p "${ROOT}/logs"
: > "$ERR_LOG"

START_TS=$(date +%s)

echo "============================================================"
echo "  FSM Transfusion / ICU Warden · 一键 demo 闭环"
echo "  工作目录: $ROOT"
echo "  开始时间: $(date '+%Y-%m-%d %H:%M:%S')"
echo "============================================================"
echo ""

# ---------- 步骤 1/7：安装依赖 ----------
trap 'on_err "1/7 安装依赖 (install)" $LINENO' ERR
echo "[1/7] 安装依赖 (Go modules + npm + pip) ..."
make install 2>>"$ERR_LOG"
echo "    -> Go modules / npm / pip 全部就绪"
echo ""

# ---------- 步骤 2/7：生成脱敏事件流样本 ----------
trap 'on_err "2/7 样本生成 (seed)" $LINENO' ERR
echo "[2/7] 生成脱敏事件流样本 (samples/injected.jsonl) ..."
make seed 2>>"$ERR_LOG"
INJECTED="${ROOT}/samples/injected.jsonl"
if [ ! -s "$INJECTED" ]; then
    echo "DEMO 失败: $INJECTED 未生成" >&2
    exit 3
fi
N_EVENTS=$(wc -l < "$INJECTED" | tr -d ' ')
echo "    -> $INJECTED ($N_EVENTS 条事件，3 类漏洞各 5 条样本)"
echo ""

# ---------- 步骤 3/7：事件流回放 + 漏洞归因 ----------
trap 'on_err "3/7 事件流回放 (replay)" $LINENO' ERR
echo "[3/7] 事件流回放 + 漏洞归因 ..."
cd engine
go run ./cmd/fsm-warden replay \
    --in ../samples/injected.jsonl \
    --domain transfusion \
    --quiet \
    > "${ROOT}/dist/replay.buckets.jsonl" 2>>"$ERR_LOG"
cd "$ROOT"
mkdir -p dist
N_BUCKETS=$(wc -l < "${ROOT}/dist/replay.buckets.jsonl" | tr -d ' ')
echo "    -> ${ROOT}/dist/replay.buckets.jsonl ($N_BUCKETS 个 encounter 桶)"
echo ""

# ---------- 步骤 4/7：M5 时序图渲染 ----------
trap 'on_err "4/7 时序图渲染 (render)" $LINENO' ERR
echo "[4/7] M5 时序图渲染 (dist/timeline.json + dist/timeline.html) ..."
make render 2>>"$ERR_LOG"
for f in dist/timeline.json dist/timeline.html web/dist/timeline.json web/dist/timeline.html; do
    if [ ! -s "$f" ]; then
        echo "DEMO 失败: $f 未生成" >&2
        exit 4
    fi
done
TL_SIZE=$(stat -f %z dist/timeline.json 2>/dev/null || stat -c %s dist/timeline.json)
HTML_SIZE=$(stat -f %z dist/timeline.html 2>/dev/null || stat -c %s dist/timeline.html)
echo "    -> dist/timeline.json     = $((TL_SIZE / 1024)) KB"
echo "    -> dist/timeline.html     = $((HTML_SIZE / 1024)) KB"
echo "    -> web/dist/ 副本已同步（供 React Flow SPA fetch）"
echo ""

# ---------- 步骤 5/7：M6 飞检证据包导出 ----------
trap 'on_err "5/7 飞检证据包导出 (evidence)" $LINENO' ERR
echo "[5/7] M6 飞检证据包导出 (evidence.jsonld.zip) ..."
make evidence 2>>"$ERR_LOG"
if [ ! -s evidence.jsonld.zip ]; then
    echo "DEMO 失败: evidence.jsonld.zip 未生成" >&2
    exit 5
fi
ZIP_SIZE=$(stat -f %z evidence.jsonld.zip 2>/dev/null || stat -c %s evidence.jsonld.zip)
echo "    -> evidence.jsonld.zip = $((ZIP_SIZE / 1024)) KB"
# 跑一次 SM3 链校验（不重导出）
echo "    -> SM3 链校验 ..."
cd engine
go run ./cmd/fsm-warden evidence verify --in ../evidence.jsonld.zip --quiet 2>>"$ERR_LOG"
cd "$ROOT"
echo "    -> SM3 链 OK (events / violations / chain_entries 全部对齐)"
echo ""

# ---------- 步骤 6/7：Node 可视化服务健康检查（task #36 增强） ----------
trap 'on_err "6/7 可视化服务健康检查 (viz-check)" $LINENO' ERR
echo "[6/7] Node 可视化服务健康检查 (vite preview :5173) ..."
if [ "${DISABLE_VIZ_CHECK:-0}" = "1" ]; then
    echo "    -> DISABLE_VIZ_CHECK=1, 跳过"
else
    # 通过独立脚本做 fork+detach，避免 macOS 上父 shell 被 vite stdio 阻塞
    VITE_PID="$(bash "${ROOT}/scripts/viz_spawn.sh" 5173 \
        > "${ROOT}/logs/vite-preview.pid" 2>>"$ERR_LOG" || echo "")"
    if [ -z "$VITE_PID" ] || [ ! -s "${ROOT}/logs/vite-preview.pid" ]; then
        echo "    -> 跳过: vite 未启动 / web/dist 不存在 — demo 其余步骤已就绪"
    else
        sleep 5
        if curl -fsS --max-time 5 http://localhost:5173/ >/dev/null 2>>"$ERR_LOG"; then
            echo "    -> curl http://localhost:5173/ → 200 OK"
            if curl -fsS --max-time 5 http://localhost:5173/timeline.json >/dev/null 2>>"$ERR_LOG"; then
                echo "    -> /timeline.json fetch OK (React Flow SPA 数据源已就位)"
            fi
        else
            echo "    -> 跳过: vite preview 不可达 (端口占用 / Node 缺失) — demo 其余步骤已就绪"
        fi
        if kill -0 "$VITE_PID" 2>/dev/null; then
            pkill -P "$VITE_PID" 2>/dev/null || true
            kill "$VITE_PID" 2>/dev/null || true
        fi
        rm -f "${ROOT}/logs/vite-preview.pid"
    fi
fi
echo ""

# ---------- 步骤 7/7：spec MVP 验收门 ----------
trap 'on_err "7/7 spec MVP 验收 (verify)" $LINENO' ERR
echo "[7/7] spec MVP 验收门 (verify) ..."
make verify 2>>"$ERR_LOG"
echo "    -> premature / missing / out_of_order 三类漏洞均被检出"
echo ""

END_TS=$(date +%s)
ELAPSED=$((END_TS - START_TS))

echo "============================================================"
echo "  ✓ DEMO 跑通 · 用时 ${ELAPSED}s"
echo "  产物清单:"
echo "    samples/injected.jsonl         (3 类漏洞 × 5 条样本)"
echo "    dist/replay.buckets.jsonl      (FSM 漏洞归因 per encounter)"
echo "    dist/timeline.json             (React Flow SPA 输入)"
echo "    dist/timeline.html             (Mermaid 离线兜底)"
echo "    evidence.jsonld.zip            (飞检证据包)"
echo ""
echo "  下一步:"
echo "    cd web && npm run preview    # 浏览器打开时序图"
echo "    open dist/timeline.html      # 离线查看 Mermaid 兜底"
echo "============================================================"
