#!/usr/bin/env bash
# scripts/viz_spawn.sh — 后台启动 vite preview :5173 并返回 PID
#
# 解决 macOS 上无 setsid 的限制：通过在子 shell 内把 stdio 重定向到
# /dev/null 后用 nohup + & + disown 切断 stdio 与父 shell 的关联。
# 父 shell 调用本脚本可立即返回（与 disown 后的 vite 子进程完全解耦），
# 不再被 vite 的 event loop 阻塞。
#
# 用法：
#   scripts/viz_spawn.sh PORT  # 返回 vite PID
#   scripts/viz_spawn.sh kill PID  # kill 掉上次启的 PID
#
# 输出约定：
#   stdout: 单行整数（PID）
#   stderr: 日志（> logs/vite-preview.log）

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
mkdir -p logs

case "${1:-}" in
    kill)
        PID="${2:-}"
        if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
            pkill -P "$PID" 2>/dev/null || true
            kill "$PID" 2>/dev/null || true
        fi
        exit 0
        ;;
    "")
        echo "usage: scripts/viz_spawn.sh PORT" >&2
        exit 64
        ;;
esac

PORT="${1}"

# 检查前置
if [ ! -d web/dist ]; then
    echo "web/dist 不存在 — 跳过 viz-check" >&2
    exit 0
fi
if [ ! -x web/node_modules/.bin/vite ]; then
    echo "vite 二进制不可执行 — 跳过 viz-check" >&2
    exit 0
fi

# 用 python 派生进程并 detach（macOS 上无 setsid 的最稳方法）
PID=$(python3 -c "
import os, sys, subprocess
# double-fork 模式脱离父进程
pid = os.fork()
if pid > 0:
    sys.exit(0)  # 父进程立即退出，让 stdout 立刻返回 PID
os.setsid()
pid = os.fork()
if pid > 0:
    print(pid)  # 子进程再退出，留孙进程为孤儿 init 接管
    sys.exit(0)
log = open(os.path.join(os.environ.get('LOG_DIR', 'logs'), 'vite-preview.log'), 'w')
os.dup2(log.fileno(), 1)
os.dup2(log.fileno(), 2)
devnull = open('/dev/null', 'r')
os.dup2(devnull.fileno(), 0)
os.chdir('web')
os.execvp('./node_modules/.bin/vite', ['./node_modules/.bin/vite', 'preview',
    '--port', str(${PORT}), '--strictPort'])
" LOG_DIR="$ROOT/logs")
echo "$PID"