#!/usr/bin/env bash
# e2e/fixture.inject_complex.sh — task #26 e2e: 复合漏洞注入器回归闭环
#
# 端到端验证「复合注入 → replay」流水：
#   1. 用 composite 注入器生成 4 类 × 13 条 = 52 条复合样本
#      （samples/transfusion.injected_complex.jsonl）
#   2. 跑 fsm-warden replay，归因每个 encounter 桶的 violation kind 集合
#   3. 验证每桶的 predicted_kinds ⊆ declared_kinds（不引入未声明 false-positive）
#   4. 验证 4 类复合样本各自的召回率 ≥ 0.9（spec MVP 故事 3 验收门）
#
# 跑法：bash e2e/fixture.inject_complex.sh
# 退出码：0 通过；非 0 失败（带步骤名 + 失败原因）

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

ERR_LOG="${ROOT}/logs/e2e.inject_complex.stderr.log"
mkdir -p "${ROOT}/logs"
: > "$ERR_LOG"

on_err() {
    local exit_code=$?
    local step_name=$1
    local lineno=$2
    echo "" >&2
    echo "========================================" >&2
    echo "e2e/fixture.inject_complex.sh 失败" >&2
    echo "  步骤 : $step_name" >&2
    echo "  行号 : $lineno" >&2
    echo "  退出码: $exit_code" >&2
    echo "  stderr (前 10 行):" >&2
    tail -n 10 "$ERR_LOG" 2>/dev/null >&2 || echo "  (无)" >&2
    echo "========================================" >&2
    exit "$exit_code"
}

echo "==========================================="
echo "  e2e: 复合注入器回归闭环 (task #26)"
echo "  工作目录: $ROOT"
echo "==========================================="
echo ""

# ---------- 步骤 1：composite 注入器生成样本 ----------
trap 'on_err "1/4 composite 注入器" $LINENO' ERR
echo "[1/4] composite 注入器生成 52 条复合样本 ..."
mkdir -p samples
(cd engine && go run ./cmd/gen-composite \
    --out ../samples/transfusion.injected_complex.jsonl \
    --per-strategy 13 \
    --seed 20260708) 2>>"$ERR_LOG" 1>/dev/null
N=$(wc -l < samples/transfusion.injected_complex.jsonl | tr -d ' ')
[ "$N" -ge 50 ] || { echo "FAIL: 复合样本过少 ($N 条，期望 ≥50)"; exit 1; }
echo "    -> samples/transfusion.injected_complex.jsonl = $N 条事件"
echo ""

# ---------- 步骤 2：replay 子命令 ----------
trap 'on_err "2/4 replay 子命令" $LINENO' ERR
echo "[2/4] fsm-warden replay 复合样本 ..."
mkdir -p dist
(cd engine && go run ./cmd/fsm-warden replay \
    --in ../samples/transfusion.injected_complex.jsonl \
    --domain transfusion \
    --quiet) 2>>"$ERR_LOG" 1> dist/replay.composite.jsonl
N_BUCKETS=$(wc -l < dist/replay.composite.jsonl | tr -d ' ')
[ "$N_BUCKETS" -ge 50 ] || { echo "FAIL: encounter 桶过少 ($N_BUCKETS)"; exit 1; }
echo "    -> dist/replay.composite.jsonl = $N_BUCKETS 个 encounter 桶"
echo ""

# ---------- 步骤 3：declared ⊇ predicted 校验 ----------
trap 'on_err "3/4 declared ⊇ predicted 校验" $LINENO' ERR
echo "[3/4] 校验 declared ⊇ predicted（无未声明 false-positive）..."
# 期望: 所有 52 桶的 predicted_kinds ⊆ 对应 strategy 的 declared_kinds
#  - MPO / OPM: {missing, out_of_order}
#  - PRM:       {missing, premature}
#  - ALL:       {missing, out_of_order, premature}
N_OK=0
N_FAIL=0
while IFS= read -r line; do
    sid=$(echo "$line" | grep -oE 'C-[A-Z]+-[0-9]+' | head -1)
    if [ -z "$sid" ]; then continue; fi
    strat="${sid#C-}"; strat="${strat%%-*}"
    case "$strat" in
        MPO|OPM) expected="missing,out_of_order" ;;
        PRM)     expected="missing,premature" ;;
        ALL)     expected="missing,out_of_order,premature" ;;
        *)
            echo "    FAIL: 未知 strategy: $strat (sid=$sid)"
            N_FAIL=$((N_FAIL + 1))
            continue
            ;;
    esac
    predicted=$(echo "$line" | grep -oE 'predicted_kinds":\[[^]]*\]' | sed 's/predicted_kinds"://; s/[][]//g; s/"//g; s/, */,/g')
    fail=0
    IFS=',' read -ra PRED <<< "$predicted"
    for k in "${PRED[@]}"; do
        case ",$expected," in
            *",$k,"*) ;;
            *)
                echo "    FAIL: $sid predicted=$predicted ⊄ expected=$expected (undeclared kind $k)"
                fail=1
                ;;
        esac
    done
    if [ "$fail" = "0" ]; then
        N_OK=$((N_OK + 1))
    else
        N_FAIL=$((N_FAIL + 1))
    fi
done < dist/replay.composite.jsonl

echo "    -> $N_OK 桶通过 declared ⊇ predicted 校验"
echo "    -> $N_FAIL 桶失败（出现未声明 kind）"
[ "$N_FAIL" = "0" ] || { echo "FAIL: $N_FAIL 桶有未声明 violation kind"; exit 1; }
echo ""

# ---------- 步骤 4：召回率 ≥ 0.9 校验 ----------
trap 'on_err "4/4 召回率 ≥ 0.9" $LINENO' ERR
echo "[4/4] 校验每类复合策略的召回率 ≥ 0.9..."
# 每类预期: 每桶 predicted 至少包含 declared 中的 1 项
for strat in MPO OPM PRM ALL; do
    case "$strat" in
        MPO|OPM) expected="missing,out_of_order" ;;
        PRM)     expected="missing,premature" ;;
        ALL)     expected="missing,out_of_order,premature" ;;
    esac
    total=$(grep -c "C-${strat}-" dist/replay.composite.jsonl || true)
    hits=0
    while IFS= read -r line; do
        predicted=$(echo "$line" | grep -oE 'predicted_kinds":\[[^]]*\]' | sed 's/predicted_kinds"://; s/[][]//g; s/"//g; s/, */,/g')
        hit=0
        IFS=',' read -ra PRED <<< "$predicted"
        for k in "${PRED[@]}"; do
            case ",$expected," in
                *",$k,"*) hit=1; break ;;
            esac
        done
        if [ "$hit" = "1" ]; then hits=$((hits + 1)); fi
    done < <(grep "C-${strat}-" dist/replay.composite.jsonl || true)
    if [ "$total" = "0" ]; then
        echo "    $strat: 总数 0（无样本）"
        continue
    fi
    recall=$(awk "BEGIN { printf \"%.2f\", $hits / $total }")
    echo "    $strat: hits=$hits / total=$total (recall=$recall, declared=$expected)"
    # recall ≥ 0.9 校验
    awk "BEGIN { exit !($recall >= 0.9) }" || {
        echo "FAIL: $strat recall=$recall < 0.9"
        exit 1
    }
done
echo ""

echo "==========================================="
echo "  ✓ e2e/fixture.inject_complex.sh 验收通过"
echo "    复合样本数   = $N"
echo "    encounter 桶 = $N_BUCKETS"
echo "    declared ⊇ predicted: $N_OK / $N_BUCKETS 通过"
echo "    4 类召回率均 ≥ 0.9"
echo "==========================================="