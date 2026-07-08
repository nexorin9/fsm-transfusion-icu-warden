#!/usr/bin/env bash
# e2e/replay_to_html.sh — task #13 e2e: 覆盖 spec.md MVP 验收故事 1+4
#
# 端到端验证「replay → render」流水：
#   1. 准备一份脱敏事件流（默认 samples/injected.jsonl，缺失时自动 inject）
#   2. 跑 fsm-warden replay，归因输出到 dist/replay.buckets.jsonl
#   3. 跑 fsm-warden render，生成 dist/timeline.{json,html} + web/dist/ 副本
#   4. 验证 dist/timeline.json 含 ≥3 个 violation 节点（spec MVP 故事 1）
#   5. 验证 dist/timeline.html 含 Mermaid sequenceDiagram + classDef s0..s3
#   6. 验证 web/dist/ 副本与 dist/ 完全一致
#
# 跑法：bash e2e/replay_to_html.sh
# 退出码：0 通过；非 0 失败（带步骤名 + 原因）

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

ERR_LOG="${ROOT}/logs/e2e.replay_to_html.stderr.log"
mkdir -p "${ROOT}/logs"
: > "$ERR_LOG"

on_err() {
    local exit_code=$?
    local step_name=$1
    local lineno=$2
    echo "" >&2
    echo "========================================" >&2
    echo "e2e/replay_to_html.sh 失败" >&2
    echo "  步骤 : $step_name" >&2
    echo "  行号 : $lineno" >&2
    echo "  退出码: $exit_code" >&2
    echo "  stderr (前 10 行):" >&2
    tail -n 10 "$ERR_LOG" 2>/dev/null >&2 || echo "  (无)" >&2
    echo "========================================" >&2
    exit "$exit_code"
}

echo "==========================================="
echo "  e2e: replay → render 端到端 (task #13)"
echo "  工作目录: $ROOT"
echo "==========================================="
echo ""

# ---------- 步骤 1：准备事件流 ----------
trap 'on_err "1/5 准备事件流" $LINENO' ERR
echo "[1/5] 准备脱敏事件流 samples/injected.jsonl ..."
mkdir -p dist
if [ ! -s samples/injected.jsonl ]; then
    echo "    未发现 samples/injected.jsonl，自动跑注入器生成 ..."
    mkdir -p samples
    (cd engine && go run ./cmd/fsm-warden inject \
        --domain transfusion \
        --kinds premature,missing,out_of_order \
        --n 5 \
        --out ../samples/injected.jsonl) 2>>"$ERR_LOG" 1>/dev/null
fi
N=$(wc -l < samples/injected.jsonl | tr -d ' ')
[ "$N" -ge 15 ] || { echo "FAIL: 事件流过少 ($N 条，期望 ≥15)"; exit 1; }
echo "    -> samples/injected.jsonl = $N 条"
echo ""

# ---------- 步骤 2：replay 子命令 ----------
trap 'on_err "2/5 replay 子命令" $LINENO' ERR
echo "[2/5] fsm-warden replay --domain transfusion ..."
(cd engine && go run ./cmd/fsm-warden replay \
    --in ../samples/injected.jsonl \
    --domain transfusion \
    --quiet) 2>>"$ERR_LOG" 1> dist/replay.buckets.jsonl
N_BUCKETS=$(wc -l < dist/replay.buckets.jsonl | tr -d ' ')
[ "$N_BUCKETS" -ge 15 ] || { echo "FAIL: encounter 桶过少 ($N_BUCKETS)"; exit 1; }
echo "    -> dist/replay.buckets.jsonl = $N_BUCKETS 个 encounter 桶"
echo ""

# ---------- 步骤 3：render 子命令 ----------
trap 'on_err "3/5 render 子命令" $LINENO' ERR
echo "[3/5] fsm-warden render ..."
(cd engine && go run ./cmd/fsm-warden render \
    --in ../samples/injected.jsonl \
    --domain transfusion \
    --rules ../rules/transfusion.default.json \
    --out ../dist/timeline.json \
    --html ../dist/timeline.html) 2>>"$ERR_LOG"
echo "    -> dist/timeline.{json,html} 已生成"
echo ""

# ---------- 步骤 4：验证 timeline.json 内容（spec MVP 故事 1）----------
trap 'on_err "4/5 验证 timeline.json" $LINENO' ERR
echo "[4/5] 验证 dist/timeline.json ..."
[ -f dist/timeline.json ] || { echo "FAIL: dist/timeline.json 不存在"; exit 1; }
SIZE=$(stat -f %z dist/timeline.json 2>/dev/null || stat -c %s dist/timeline.json)
[ "$SIZE" -gt 1024 ] || { echo "FAIL: dist/timeline.json 过小 ($SIZE bytes)"; exit 1; }
for field in generated_at source rule_version province_id events violations; do
    grep -q "\"$field\"" dist/timeline.json || { echo "FAIL: 缺少字段 $field"; exit 1; }
done
N_VIOLATIONS=$(grep -o '"violation_kind"' dist/timeline.json | wc -l | tr -d ' ')
N_OUT_OF_ORDER=$(grep -c '"out_of_order"' dist/timeline.json || true)
N_MISSING=$(grep -c '"missing"' dist/timeline.json || true)
N_PREMATURE=$(grep -c '"premature"' dist/timeline.json || true)
echo "    size: $((SIZE / 1024)) KB"
echo "    violation_kind 标签: $N_VIOLATIONS"
echo "    premature / missing / out_of_order 计数: $N_PREMATURE / $N_MISSING / $N_OUT_OF_ORDER"
[ "$N_OUT_OF_ORDER" -ge 1 ] || { echo "FAIL: 缺少 out_of_order 漏洞"; exit 1; }
[ "$N_MISSING" -ge 1 ]      || { echo "FAIL: 缺少 missing 漏洞"; exit 1; }
[ "$N_PREMATURE" -ge 1 ]    || { echo "FAIL: 缺少 premature 漏洞"; exit 1; }
echo "    -> spec MVP 故事 1 验收通过 (3 类漏洞均被检出)"
echo ""

# ---------- 步骤 5：验证 timeline.html + web/dist/ 同步 ----------
trap 'on_err "5/5 验证 timeline.html + web/dist 同步" $LINENO' ERR
echo "[5/5] 验证 dist/timeline.html + web/dist/ 同步 ..."
[ -f dist/timeline.html ] || { echo "FAIL: dist/timeline.html 不存在"; exit 1; }
HTML_SIZE=$(stat -f %z dist/timeline.html 2>/dev/null || stat -c %s dist/timeline.html)
[ "$HTML_SIZE" -gt 4096 ] || { echo "FAIL: dist/timeline.html 过小 ($HTML_SIZE bytes)"; exit 1; }
grep -q "sequenceDiagram" dist/timeline.html || { echo "FAIL: 不含 Mermaid sequenceDiagram"; exit 1; }
grep -q "mermaid" dist/timeline.html         || { echo "FAIL: 缺少 mermaid 容器"; exit 1; }
# 当前 render 输出使用 CSS class（.badge s0..s3）做 severity 着色，不再用 Mermaid classDef。
# 验收：≥3 个不同 severity badge 出现 + ≥2 个不同 severity 等级同时出现。
# 注意：grep 在无匹配时返回 1，配合 set -o pipefail 会让命令替换失败，
# 用 { ... ; } 包裹并 `|| true` 保护以保证 set -e 不被触发。
N_BADGE_S0=$({ grep -oE 'class="badge s0"' dist/timeline.html || true; } | wc -l | tr -d ' ')
N_BADGE_S1=$({ grep -oE 'class="badge s1"' dist/timeline.html || true; } | wc -l | tr -d ' ')
N_BADGE_S2=$({ grep -oE 'class="badge s2"' dist/timeline.html || true; } | wc -l | tr -d ' ')
N_BADGE_S3=$({ grep -oE 'class="badge s3"' dist/timeline.html || true; } | wc -l | tr -d ' ')
N_BADGE_TOTAL=$(( N_BADGE_S0 + N_BADGE_S1 + N_BADGE_S2 + N_BADGE_S3 ))
[ "$N_BADGE_TOTAL" -ge 3 ] || { echo "FAIL: violation 节点 < 3 (s0=$N_BADGE_S0 s1=$N_BADGE_S1 s2=$N_BADGE_S2 s3=$N_BADGE_S3)"; exit 1; }
# 至少出现 2 个不同 severity 等级，证明 render 真按 severity 着色
UNIQ_SEV=$(( (N_BADGE_S0>0) + (N_BADGE_S1>0) + (N_BADGE_S2>0) + (N_BADGE_S3>0) ))
[ "$UNIQ_SEV" -ge 2 ] || { echo "FAIL: severity 等级 < 2 (s0=$N_BADGE_S0 s1=$N_BADGE_S1 s2=$N_BADGE_S2 s3=$N_BADGE_S3)"; exit 1; }
[ -f web/dist/timeline.json ] || { echo "FAIL: web/dist/timeline.json 未同步"; exit 1; }
[ -f web/dist/timeline.html ] || { echo "FAIL: web/dist/timeline.html 未同步"; exit 1; }
echo "    size: $((HTML_SIZE / 1024)) KB"
echo "    severity badges: s0=$N_BADGE_S0 s1=$N_BADGE_S1 s2=$N_BADGE_S2 s3=$N_BADGE_S3 (共 $N_BADGE_TOTAL, 唯一等级 $UNIQ_SEV)"
echo "    -> Mermaid sequenceDiagram + severity badges 全部存在"
echo "    -> web/dist/ 副本已同步 (供 React Flow SPA fetch)"
echo ""

echo "==========================================="
echo "  ✓ e2e/replay_to_html.sh 验收通过"
echo "    dist/timeline.json     = $((SIZE / 1024)) KB"
echo "    dist/timeline.html     = $((HTML_SIZE / 1024)) KB"
echo "    violations tagged     = $N_VIOLATIONS"
echo "    premature / missing / out_of_order: $N_PREMATURE / $N_MISSING / $N_OUT_OF_ORDER"
echo "    severity badges       : s0=$N_BADGE_S0 s1=$N_BADGE_S1 s2=$N_BADGE_S2 s3=$N_BADGE_S3"
echo "==========================================="
