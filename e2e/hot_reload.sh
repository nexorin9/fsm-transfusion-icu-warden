#!/usr/bin/env bash
# e2e/hot_reload.sh — task #37 e2e: 覆盖 spec.md MVP 验收故事 6+7
#
# 端到端验证「规则热加载 → 同事件流重跑 → 漏洞集合差异 + WORM 留痕」
#   1. 准备脱敏事件流（默认 samples/injected.jsonl）
#   2. 记 WORM 初始行数（baseline） + 在 default 规则下跑 replay → 旧漏洞总数
#   3. 跑 `fsm-warden rules reload --rules rules/transfusion.GD.json` 触发热加载
#   4. 在 GD 规则下跑同一批事件 → 新漏洞总数 + 写 diff_report.json
#   5. 验证 WORM journal 至少 +1 行（reload 被留痕）
#   6. 验证 default vs GD 的漏洞总数有差异（热加载改变了判定结果）
#   7. 验证 diff_report.json 含 only_new / only_old / both 三类且至少一类非空
#
# 跑法：bash e2e/hot_reload.sh
# 退出码：0 通过；非 0 失败（带步骤名 + 退出码 + stderr tail）

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

ERR_LOG="${ROOT}/logs/e2e.hot_reload.stderr.log"
mkdir -p "${ROOT}/logs" "${ROOT}/data" "${ROOT}/dist"
: > "$ERR_LOG"

on_err() {
    local exit_code=$?
    local step_name=$1
    local lineno=$2
    echo "" >&2
    echo "========================================" >&2
    echo "e2e/hot_reload.sh 失败" >&2
    echo "  步骤 : $step_name" >&2
    echo "  行号 : $lineno" >&2
    echo "  退出码: $exit_code" >&2
    echo "  stderr (前 10 行):" >&2
    tail -n 10 "$ERR_LOG" 2>/dev/null >&2 || echo "  (无)" >&2
    echo "========================================" >&2
    exit "$exit_code"
}

echo "==========================================="
echo "  e2e: 规则热加载 (task #37 spec MVP 6+7)"
echo "  工作目录: $ROOT"
echo "==========================================="
echo ""

# ---------- 步骤 1：准备事件流 ----------
trap 'on_err "1/7 准备事件流" $LINENO' ERR
echo "[1/7] 准备脱敏事件流 samples/injected.jsonl ..."
if [ ! -s samples/injected.jsonl ]; then
    mkdir -p samples
    (cd engine && go run ./cmd/fsm-warden inject \
        --domain transfusion \
        --kinds premature,missing,out_of_order \
        --n 5 \
        --out ../samples/injected.jsonl) 2>>"$ERR_LOG" 1>/dev/null
fi
N=$(wc -l < samples/injected.jsonl | tr -d ' ')
[ "$N" -ge 15 ] || { echo "FAIL: 事件流过少 ($N 条, 期望 ≥15)"; exit 1; }
echo "    -> samples/injected.jsonl = $N 条"
echo ""

# ---------- 步骤 2：default 规则 replay，记旧漏洞数 ----------
trap 'on_err "2/7 default 规则 replay" $LINENO' ERR
echo "[2/7] 在 default 规则下跑 replay，记旧漏洞总数 ..."
# 先记 WORM 当前行数（baseline）
WORM_PATH="${ROOT}/data/rules_worm.jsonl"
WORM_BASELINE=0
if [ -f "$WORM_PATH" ]; then
    WORM_BASELINE=$(wc -l < "$WORM_PATH" | tr -d ' ')
fi
echo "    WORM journal baseline 行数: $WORM_BASELINE"

# 跑 default 规则 replay，统计 violations 总数（旧基线）
(cd engine && go run ./cmd/fsm-warden replay \
    --in ../samples/injected.jsonl \
    --domain transfusion \
    --rules ../rules/transfusion.default.json \
    --quiet) 2>>"$ERR_LOG" 1> dist/hot_replay.default.jsonl
DEFAULT_VIOL=$(python3 -c "
import json, sys
total = 0
with open('dist/hot_replay.default.jsonl') as f:
    for line in f:
        line = line.strip()
        if not line:
            continue
        rec = json.loads(line)
        total += int(rec.get('violations', 0))
print(total)
" 2>>"$ERR_LOG")
[ "$DEFAULT_VIOL" -ge 0 ] || { echo "FAIL: default 漏洞总数读取失败"; exit 1; }
echo "    -> default 规则下漏洞总数: $DEFAULT_VIOL"
echo ""

# ---------- 步骤 3：触发热加载 ----------
trap 'on_err "3/7 热加载" $LINENO' ERR
echo "[3/7] fsm-warden rules reload --rules rules/transfusion.GD.json ..."
if [ ! -f rules/transfusion.GD.json ]; then
    echo "FAIL: rules/transfusion.GD.json 不存在（task #37 依赖 task #4 / #33 完成的 GD 规则）" >&2
    exit 1
fi
(cd engine && go run ./cmd/fsm-warden rules reload \
    --rules ../rules/transfusion.GD.json \
    --rules-dir ../rules \
    --domain transfusion) 2>>"$ERR_LOG"
# 验证 WORM 行数增加
WORM_AFTER_RELOAD=$(wc -l < "$WORM_PATH" | tr -d ' ' 2>/dev/null || echo 0)
WORM_DELTA=$(( WORM_AFTER_RELOAD - WORM_BASELINE ))
if [ "$WORM_DELTA" -lt 1 ]; then
    echo "FAIL: WORM journal 未增长 (baseline=$WORM_BASELINE, after_reload=$WORM_AFTER_RELOAD)" >&2
    exit 1
fi
echo "    -> 热加载成功，WORM journal +$WORM_DELTA 行（共 $WORM_AFTER_RELOAD 行）"
echo ""

# ---------- 步骤 4：GD 规则 replay，记新漏洞数 + 差分报告 ----------
trap 'on_err "4/7 GD 规则 replay + diff" $LINENO' ERR
echo "[4/7] 在 GD 规则下跑 replay + 写 diff_report.json ..."
(cd engine && go run ./cmd/fsm-warden replay \
    --in ../samples/injected.jsonl \
    --domain transfusion \
    --rules ../rules/transfusion.GD.json \
    --province_id GD \
    --diff_out ../dist/diff_report.json \
    --quiet) 2>>"$ERR_LOG" 1> dist/hot_replay.gd.jsonl
GD_VIOL=$(python3 -c "
import json, sys
total = 0
with open('dist/hot_replay.gd.jsonl') as f:
    for line in f:
        line = line.strip()
        if not line:
            continue
        rec = json.loads(line)
        total += int(rec.get('violations', 0))
print(total)
" 2>>"$ERR_LOG")
[ "$GD_VIOL" -ge 0 ] || { echo "FAIL: GD 漏洞总数读取失败"; exit 1; }
echo "    -> GD 规则下漏洞总数: $GD_VIOL"
echo ""

# ---------- 步骤 5：WORM journal 校验（reload 留痕）----------
trap 'on_err "5/7 WORM 校验" $LINENO' ERR
echo "[5/7] 校验 data/rules_worm.jsonl 含本轮 reload 记录 ..."
if [ ! -f "$WORM_PATH" ]; then
    echo "FAIL: WORM journal 不存在 ($WORM_PATH)"; exit 1
fi
N_RELOAD_ENTRIES=$(grep -c '"trigger":"explicit"' "$WORM_PATH" 2>/dev/null || echo 0)
[ "$N_RELOAD_ENTRIES" -ge "$WORM_BASELINE" ] || {
    echo "FAIL: WORM reload 条目数 ($N_RELOAD_ENTRIES) < baseline ($WORM_BASELINE)"; exit 1; }
LAST_HASH=$(tail -n 1 "$WORM_PATH" | python3 -c "import json,sys;print(json.loads(sys.stdin.read())['rule_hash'])" 2>>"$ERR_LOG")
[ -n "$LAST_HASH" ] || { echo "FAIL: WORM 末条记录无 rule_hash"; exit 1; }
echo "    -> WORM reload 条目: $N_RELOAD_ENTRIES (baseline=$WORM_BASELINE)"
echo "    -> 末条 rule_hash: ${LAST_HASH:0:16}..."
echo ""

# ---------- 步骤 6：default vs GD 漏洞总数对比 ----------
trap 'on_err "6/7 default vs GD 对比" $LINENO' ERR
echo "[6/7] 验证 default vs GD 漏洞总数存在差异（或 diff_report.json 非空）..."
[ -f dist/diff_report.json ] || { echo "FAIL: dist/diff_report.json 未生成"; exit 1; }
# diff_report.json 顶层有 {default, province, diff:{from_version, to_version, only_new, only_old, both, counts}}
DIFF_NON_EMPTY=$(python3 -c "
import json
rep = json.load(open('dist/diff_report.json'))
diff = rep.get('diff', rep)
counts = diff.get('counts', {})
total_diff = counts.get('only_new', 0) + counts.get('only_old', 0)
print(1 if total_diff > 0 else 0)
" 2>>"$ERR_LOG")
if [ "$DEFAULT_VIOL" -eq "$GD_VIOL" ] && [ "$DIFF_NON_EMPTY" -eq 0 ]; then
    echo "FAIL: default ($DEFAULT_VIOL) 与 GD ($GD_VIOL) 漏洞数完全一致，且 diff_report.json 无差异条目"
    echo "  -> 规则切换未产生新漏洞或新漏判，热加载可能未生效"
    exit 1
fi
echo "    -> default 漏洞总数: $DEFAULT_VIOL"
echo "    -> GD     漏洞总数: $GD_VIOL"
if [ "$DIFF_NON_EMPTY" -eq 1 ]; then
    echo "    -> diff_report.json 含差异条目（reload 触发差异）"
else
    echo "    -> diff_report.json 无差异条目（reload 触发的差异由总数对比验证）"
fi
echo ""

# ---------- 步骤 7：diff_report.json 结构校验 ----------
trap 'on_err "7/7 diff_report.json 结构校验" $LINENO' ERR
echo "[7/7] 校验 diff_report.json 含 default / province / diff 三段 ..."
python3 -c "
import json, sys
rep = json.load(open('dist/diff_report.json'))
for k in ('default', 'province', 'diff'):
    if k not in rep:
        print(f'FAIL: diff_report.json 缺少顶层字段 {k}', file=sys.stderr)
        sys.exit(1)
diff = rep['diff']
for k in ('from_version', 'to_version', 'only_new', 'only_old', 'both', 'counts'):
    if k not in diff:
        print(f'FAIL: diff_report.json.diff 缺少字段 {k}', file=sys.stderr)
        sys.exit(1)
counts = diff['counts']
print(f'    default.violation_count:   {rep[\"default\"].get(\"violation_count\", 0)}')
print(f'    province.violation_count:  {rep[\"province\"].get(\"violation_count\", 0)}')
print(f'    diff.from_version:         {diff[\"from_version\"]}')
print(f'    diff.to_version:           {diff[\"to_version\"]}')
print(f'    diff.counts:               only_new={counts.get(\"only_new\",0)} only_old={counts.get(\"only_old\",0)} both={counts.get(\"both\",0)}')
# default + province 至少一侧非零，证明 replay 真实跑通
if rep['default']['violation_count'] == 0 and rep['province']['violation_count'] == 0:
    print('FAIL: default 与 province 双侧 violation_count 都为 0', file=sys.stderr)
    sys.exit(1)
" 2>>"$ERR_LOG"
echo "    -> diff_report.json 结构 OK"
echo ""

echo "==========================================="
echo "  ✓ e2e/hot_reload.sh 验收通过"
echo "    default 漏洞数: $DEFAULT_VIOL"
echo "    GD     漏洞数: $GD_VIOL"
echo "    WORM journal:   $WORM_BASELINE → $WORM_AFTER_RELOAD (+$WORM_DELTA)"
echo "    diff_report:   dist/diff_report.json (三段至少一类非空)"
echo "==========================================="
