#!/usr/bin/env bash
# e2e/run_all_e2e.sh — task #37 e2e 串接：replay_to_html / evidence_export / hot_reload
#
# 串接三套 e2e 脚本（spec MVP 故事 1+4 / 5 / 6+7）：
#   1. e2e/replay_to_html.sh     —— 端到端 replay → render，验证 timeline 产物
#   2. e2e/evidence_export.sh    —— 端到端 evidence 导出 + SM3 链校验 + 篡改检测
#   3. e2e/hot_reload.sh         —— 端到端规则热加载 + diff_report + WORM 留痕
#
# 行为契约：
#   - 任一脚本失败立即退出，exit code = 1
#   - 每套脚本都跑在子 shell 中，错误信号能被主脚本捕获
#   - 每套脚本的耗时（秒）汇总到末尾报告，便于排障
#   - 全流程输出带中文日志，便于国内 IT 同事按需查阅
#
# 跑法（在项目子目录根）：
#   bash e2e/run_all_e2e.sh
#
# 退出码：
#   0   三套 e2e 全部通过
#   1   至少一套失败（带具体失败的脚本名 + 退出码）
#
# 可选环境变量：
#   SKIP_REPLAY=1   跳过 replay_to_html.sh
#   SKIP_EVIDENCE=1 跳过 evidence_export.sh
#   SKIP_RELOAD=1   跳过 hot_reload.sh

set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

mkdir -p logs
SUMMARY_LOG="${ROOT}/logs/run_all_e2e.summary.log"
: > "$SUMMARY_LOG"

# 待跑脚本清单（name | path | env-skip-flag）
# 注意：变量名不能用 PATH（会覆盖 shell 找命令的环境变量），用 SCRIPT_PATH。
declare -a SCRIPTS=(
    "replay_to_html|e2e/replay_to_html.sh|SKIP_REPLAY"
    "evidence_export|e2e/evidence_export.sh|SKIP_EVIDENCE"
    "hot_reload|e2e/hot_reload.sh|SKIP_RELOAD"
)

echo "==========================================="
echo "  e2e: 三套脚本串接 (task #37)"
echo "  工作目录: $ROOT"
echo "  开始时间: $(date '+%Y-%m-%d %H:%M:%S')"
echo "==========================================="
echo ""

PASS=0
FAIL=0
declare -a FAILED_NAMES=()
declare -a FAILED_CODES=()
declare -a PASSED_NAMES=()
declare -a PASSED_TIMES=()

for entry in "${SCRIPTS[@]}"; do
    IFS='|' read -r NAME SCRIPT_PATH SKIP_VAR <<< "$entry"
    if [ "${!SKIP_VAR:-0}" = "1" ]; then
        echo "[skip] $NAME (因 $SKIP_VAR=1)"
        echo "[skip] $NAME ($SKIP_VAR=1)" >> "$SUMMARY_LOG"
        continue
    fi
    if [ ! -x "$SCRIPT_PATH" ]; then
        echo "FAIL: $SCRIPT_PATH 不可执行 (chmod +x 后重试)"
        FAILED_NAMES+=("$NAME")
        FAILED_CODES+=("EXE")
        FAIL=$((FAIL + 1))
        break
    fi
    echo "[run]  $NAME ..."
    T0=$(date +%s)
    set +e
    bash "$SCRIPT_PATH"
    EXIT=$?
    set -e
    T1=$(date +%s)
    ELAPSED=$(( T1 - T0 ))
    if [ "$EXIT" -ne 0 ]; then
        echo "[fail] $NAME exit_code=$EXIT elapsed=${ELAPSED}s"
        echo "[fail] $NAME exit_code=$EXIT elapsed=${ELAPSED}s" >> "$SUMMARY_LOG"
        FAILED_NAMES+=("$NAME")
        FAILED_CODES+=("$EXIT")
        FAIL=$((FAIL + 1))
        # 串接：任一失败立即整体失败
        break
    fi
    echo "[pass] $NAME exit_code=0 elapsed=${ELAPSED}s"
    echo "[pass] $NAME exit_code=0 elapsed=${ELAPSED}s" >> "$SUMMARY_LOG"
    PASSED_NAMES+=("$NAME")
    PASSED_TIMES+=("$ELAPSED")
    PASS=$((PASS + 1))
    echo ""
done

echo "==========================================="
echo "  e2e: 三套脚本串接结果汇总"
echo "  结束时间: $(date '+%Y-%m-%d %H:%M:%S')"
echo "  通过数:   $PASS"
echo "  失败数:   $FAIL"
if [ "$FAIL" -gt 0 ]; then
    echo "  失败清单:"
    for i in "${!FAILED_NAMES[@]}"; do
        echo "    - ${FAILED_NAMES[$i]} (exit=${FAILED_CODES[$i]})"
    done
fi
if [ "$PASS" -gt 0 ]; then
    echo "  通过清单 + 耗时:"
    for i in "${!PASSED_NAMES[@]}"; do
        echo "    - ${PASSED_NAMES[$i]} (${PASSED_TIMES[$i]}s)"
    done
fi
echo "  详细汇总: $SUMMARY_LOG"
echo "==========================================="

# 写一份更结构化的 TSV 摘要，便于机器解析（CI 用）
SUMMARY_TSV="${ROOT}/logs/run_all_e2e.summary.tsv"
{
    echo -e "script\tstatus\telapsed_sec"
    for i in "${!PASSED_NAMES[@]}"; do
        echo -e "${PASSED_NAMES[$i]}\tPASS\t${PASSED_TIMES[$i]}"
    done
    for i in "${!FAILED_NAMES[@]}"; do
        echo -e "${FAILED_NAMES[$i]}\tFAIL\t${FAILED_CODES[$i]}"
    done
} > "$SUMMARY_TSV"

if [ "$FAIL" -gt 0 ]; then
    exit 1
fi
exit 0
