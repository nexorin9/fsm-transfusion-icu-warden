#!/usr/bin/env bash
# benchmark/run_full_bench.sh — task #14 跑分脚本
#
# 跑 transfusion.normal 1000 条 + violations 200 条，输出 FSM 与 baseline 的
# 召回 / 精确 / F1 / 时间对比，并把结果写到
# benchmark/fsm_vs_baseline.json。脚本在末尾断言 FSM_recall ≥ 0.9（spec
# MVP 验收故事 3 的硬性条件）。
#
# 跑法：
#   bash benchmark/run_full_bench.sh                    # 全默认
#   FSM_CLI=/path/to/binary bash benchmark/run_full_bench.sh
#   SEED=20260708 PER_KIND=100 bash benchmark/run_full_bench.sh
#
# 退出码：FSM_recall < 0.9 时为 2；其它失败为 1。
set -euo pipefail

# --- 可覆盖变量（默认与 spec 任务一致） ---------------------------------
SEED="${SEED:-20260708}"
PER_KIND="${PER_KIND:-100}"        # 每类漏洞样本数；合计 3*PER_KIND 条 violations
FSM_CLI="${FSM_CLI:-/tmp/fsm-warden}"
NORMAL_LIMIT="${NORMAL_LIMIT:-1000}"  # 截取 normal 流的条数
OUT="${OUT:-$(cd "$(dirname "$0")" && pwd)/fsm_vs_baseline.json}"
PROJ_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMP_DIR="$(mktemp -d -t fsm-full-bench.XXXXXX)"
trap 'rm -rf "$TMP_DIR"' EXIT

log() { printf "[run_full_bench] %s\n" "$*"; }
fail() { printf "[run_full_bench][FAIL] %s\n" "$*" >&2; exit 1; }

cd "$PROJ_ROOT"

# 1. 准备 FSM CLI -------------------------------------------------------
if [ ! -x "$FSM_CLI" ]; then
  log "FSM_CLI $FSM_CLI 不存在，尝试 go build ..."
  (cd engine && go build -o "$FSM_CLI" ./cmd/fsm-warden) || fail "go build 失败"
fi

# 2. 生成 violations fixture（3 类 × PER_KIND 条样本，合计 ≥ 3*PER_KIND） --
log "[1/4] 生成 violations fixture（per_kind=$PER_KIND, seed=$SEED）..."
$FSM_CLI inject \
  --domain transfusion \
  --kinds premature,missing,out_of_order \
  --n "$PER_KIND" \
  --seed "$SEED" \
  --out "$TMP_DIR/violations.jsonl" \
  --quiet
VIOLATION_LINES=$(wc -l < "$TMP_DIR/violations.jsonl" | tr -d ' ')
log "    violations.jsonl 行数 = $VIOLATION_LINES"

# 3. 截取 normal 流（≥ NORMAL_LIMIT 条，spec 要求 ≥1000） ---------------
log "[2/4] 截取 normal 流（limit=$NORMAL_LIMIT）..."
head -n "$NORMAL_LIMIT" samples/transfusion.normal.jsonl > "$TMP_DIR/normal.jsonl"
NORMAL_LINES=$(wc -l < "$TMP_DIR/normal.jsonl" | tr -d ' ')
log "    normal.jsonl 行数 = $NORMAL_LINES"
[ "$NORMAL_LINES" -ge "$NORMAL_LIMIT" ] || fail "normal 不足 $NORMAL_LIMIT 行（实际 $NORMAL_LINES）"

# 4. 合并 → 跑分（直接走 run_benchmark.py） -----------------------------
log "[3/4] 合并 normal + violations 并跑 benchmark ..."
cat "$TMP_DIR/normal.jsonl" "$TMP_DIR/violations.jsonl" > "$TMP_DIR/in.jsonl"

# 构造 plans：3 类 × PER_KIND 条声明（与 inject 的种子一致）
# 注意：inject 生成的 encounter_id 形如 "ENCD-EX-INJ-S-<kind>-<NNN>"，
# 而 run_benchmark.load_plans 会自动在 sample_id 前加 "ENCD-EX-INJ-" 前缀。
# 所以 plan.sample_id 必须写 "S-<kind>-<NNN>" 才能正确对齐。
python3 - <<PY > "$TMP_DIR/plans.json"
import json
kinds = ["premature", "missing", "out_of_order"]
per_kind = $PER_KIND
plans = []
for k in kinds:
    for i in range(per_kind):
        plans.append({"sample_id": f"S-{k}-{i+1:03d}", "declared_kind": k})
print(json.dumps(plans, ensure_ascii=False))
PY

python3 benchmark/run_benchmark.py \
  --in "$TMP_DIR/in.jsonl" \
  --plans "$TMP_DIR/plans.json" \
  --fsm-cli "$FSM_CLI" \
  --out "$OUT" \
  --seed "$SEED"

# 5. 打印 + 断言 --------------------------------------------------------
log "[4/4] 结果："
python3 - <<PY
import json, sys
with open("$OUT", "r", encoding="utf-8") as fh:
    r = json.load(fh)
print(json.dumps(r, ensure_ascii=False, indent=2))
recall = r["fsm"]["recall"]
threshold = 0.9
if recall < threshold:
    print(f"FSM_recall={recall} < {threshold} threshold — REJECTED", file=sys.stderr)
    sys.exit(2)
print(f"FSM_recall={recall} ≥ {threshold} threshold — OK")
PY

log "✓ 全流程跑通：results @ $OUT"
exit 0
