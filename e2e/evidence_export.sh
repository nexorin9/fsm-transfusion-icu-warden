#!/usr/bin/env bash
# e2e/evidence_export.sh — task #13 e2e: 覆盖 spec.md MVP 验收故事 5
#
# 端到端验证「evidence 导出 → SM3 链校验 → ZIP 内 4 文件齐全」
#   1. 准备事件流（复用 samples/injected.jsonl）
#   2. 跑 fsm-warden evidence，导出 evidence.jsonld.zip
#   3. 用 unzip -l 验证 ZIP 内 4 个文件齐全：
#         events.jsonld / timeline.pdf / sm3_chain.txt / metadata.json
#   4. 用 fsm-warden evidence verify 重新跑 SM3 链校验（应 exit code = 0）
#   5. 验证 metadata.json 含 rule_version / province_id / chain_hash
#   6. 篡改 1 条事件后再 verify，期望 exit code ≠ 0（篡改可检测）
#
# 跑法：bash e2e/evidence_export.sh
# 退出码：0 通过；非 0 失败

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

ERR_LOG="${ROOT}/logs/e2e.evidence_export.stderr.log"
mkdir -p "${ROOT}/logs"
: > "$ERR_LOG"

on_err() {
    local exit_code=$?
    local step_name=$1
    local lineno=$2
    echo "" >&2
    echo "========================================" >&2
    echo "e2e/evidence_export.sh 失败" >&2
    echo "  步骤 : $step_name" >&2
    echo "  行号 : $lineno" >&2
    echo "  退出码: $exit_code" >&2
    echo "  stderr (前 10 行):" >&2
    tail -n 10 "$ERR_LOG" 2>/dev/null >&2 || echo "  (无)" >&2
    echo "========================================" >&2
    exit "$exit_code"
}

echo "==========================================="
echo "  e2e: evidence 导出 + SM3 校验 (task #13)"
echo "  工作目录: $ROOT"
echo "==========================================="
echo ""

# ---------- 步骤 1：准备事件流 ----------
trap 'on_err "1/6 准备事件流" $LINENO' ERR
echo "[1/6] 准备脱敏事件流 samples/injected.jsonl ..."
if [ ! -s samples/injected.jsonl ]; then
    mkdir -p samples
    (cd engine && go run ./cmd/fsm-warden inject \
        --domain transfusion \
        --kinds premature,missing,out_of_order \
        --n 5 \
        --out ../samples/injected.jsonl) 2>>"$ERR_LOG" 1>/dev/null
fi
N=$(wc -l < samples/injected.jsonl | tr -d ' ')
[ "$N" -ge 15 ] || { echo "FAIL: 事件流过少 ($N)"; exit 1; }
echo "    -> samples/injected.jsonl = $N 条"
echo ""

# ---------- 步骤 2：evidence 导出 ----------
trap 'on_err "2/6 evidence 导出" $LINENO' ERR
echo "[2/6] fsm-warden evidence --out evidence.jsonld.zip ..."
(cd engine && go run ./cmd/fsm-warden evidence \
    --in ../samples/injected.jsonl \
    --domain transfusion \
    --operator OP-AUDIT-007 \
    --device WS-INFO-04 \
    --out ../evidence.jsonld.zip) 2>>"$ERR_LOG"
[ -s evidence.jsonld.zip ] || { echo "FAIL: evidence.jsonld.zip 未生成"; exit 1; }
ZIP_SIZE=$(stat -f %z evidence.jsonld.zip 2>/dev/null || stat -c %s evidence.jsonld.zip)
echo "    -> evidence.jsonld.zip = $((ZIP_SIZE / 1024)) KB"
echo ""

# ---------- 步骤 3：验证 ZIP 内 4 文件齐全 ----------
trap 'on_err "3/6 验证 ZIP 4 文件" $LINENO' ERR
echo "[3/6] 验证 ZIP 内 4 个文件齐全 ..."
# 用 python zipfile（系统自带）来列文件，避免依赖 unzip。
LIST=$(python3 -c "
import zipfile, sys
with zipfile.ZipFile('evidence.jsonld.zip') as zf:
    for n in zf.namelist():
        print(n)
")
for required in events.jsonld timeline.pdf sm3_chain.txt metadata.json; do
    if ! echo "$LIST" | grep -qx "$required"; then
        echo "FAIL: ZIP 缺少 $required"
        echo "实际包含: $LIST"
        exit 1
    fi
done
echo "    -> events.jsonld / timeline.pdf / sm3_chain.txt / metadata.json 全部齐全"
echo ""

# ---------- 步骤 4：SM3 链校验 ----------
trap 'on_err "4/6 SM3 链校验" $LINENO' ERR
echo "[4/6] fsm-warden evidence verify ..."
(cd engine && go run ./cmd/fsm-warden evidence verify \
    --in ../evidence.jsonld.zip --quiet) 2>>"$ERR_LOG"
echo "    -> SM3 链 OK (events / chain_entries 全部对齐)"
echo ""

# ---------- 步骤 5：metadata.json 内容核对 ----------
trap 'on_err "5/6 metadata.json 内容核对" $LINENO' ERR
echo "[5/6] 验证 metadata.json 含 rule_version / province_id / chain_hash ..."
TMPDIR=$(mktemp -d)
python3 -c "
import zipfile, json, sys
with zipfile.ZipFile('evidence.jsonld.zip') as zf:
    meta = json.loads(zf.read('metadata.json'))
for k in ('schema_version', 'rule_version', 'province_id', 'chain_hash',
          'event_count', 'violation_count', 'chain_entries'):
    if k not in meta:
        print(f'FAIL: metadata.json 缺少字段 {k}', file=sys.stderr)
        sys.exit(1)
print(f'    schema_version: {meta[\"schema_version\"]}')
print(f'    rule_version:   {meta[\"rule_version\"]}')
print(f'    province_id:    {meta[\"province_id\"]}')
print(f'    event_count:    {meta[\"event_count\"]}')
print(f'    violation_count:{meta[\"violation_count\"]}')
print(f'    chain_entries:  {meta[\"chain_entries\"]}')
print(f'    chain_hash[:16]:{meta[\"chain_hash\"][:16]}...')
" 2>>"$ERR_LOG"
echo "    -> 7 个必备字段全部存在"
echo ""

# ---------- 步骤 6：篡改检测 ----------
trap 'on_err "6/6 篡改检测" $LINENO' ERR
echo "[6/6] 篡改 events.jsonld 中间一条事件 → verify 期望失败 ..."
TAMPERED="${ROOT}/evidence.tampered.zip"
python3 -c "
import zipfile, shutil, os
src = 'evidence.jsonld.zip'
dst = 'evidence.tampered.zip'
with zipfile.ZipFile(src, 'r') as zin:
    with zipfile.ZipFile(dst, 'w', zipfile.ZIP_STORED) as zout:
        for item in zin.infolist():
            data = zin.read(item.filename)
            if item.filename == 'events.jsonld':
                # 篡改 events.jsonld 中间一条事件的 fsm:event_canonical 字段。
                # 该字段是 SM3 链的 hash 输入；改 1 字符即可让 chain 校验失败。
                # 注意：必须保证改动后 JSON 仍合法（不能加 \\ 等转义字符），
                # 否则 verify 在 JSON 解析阶段就 fail 了，看不到 SM3 链的效果。
                # 这里把 canonical JSON 里某个数字位的 1 改成 2。
                idx = data.find(b'\"fsm:event_canonical\"', 200)
                if idx > 0:
                    val_start = data.find(b': \"', idx) + 3
                    # 找到 canonical JSON 中的第一个 '1' 字符（通常在 line_no / event_index）
                    canonical = data[val_start:]
                    first_one = canonical.find(b'1')
                    if first_one > 0:
                        # 改 byte 但保持字符串合法：把 '1' 改成 '2'
                        data = data[:val_start + first_one] + b'2' + data[val_start + first_one + 1:]
            zout.writestr(item, data)
"
# verify 篡改后的包应失败。直接在脚本里 disable ERR trap (临时)
# 来避免 verify 的非 0 退出码触发 on_err。
trap - ERR
set +e
(cd engine && go run ./cmd/fsm-warden evidence verify \
    --in ../evidence.tampered.zip --quiet) 2>>"$ERR_LOG"
VERIFY_EXIT=$?
set -e
# 重新挂回 on_err
trap 'on_err "6/6 篡改检测" $LINENO' ERR
rm -f evidence.tampered.zip
if [ "$VERIFY_EXIT" -eq 0 ]; then
    echo "FAIL: 篡改后 verify 仍报 OK，SM3 链未生效"
    exit 1
fi
echo "    -> 篡改被 SM3 链检出 (verify exit code = $VERIFY_EXIT, 期望 != 0)"
echo ""

echo "==========================================="
echo "  ✓ e2e/evidence_export.sh 验收通过"
echo "    evidence.jsonld.zip = $((ZIP_SIZE / 1024)) KB"
echo "    4 文件齐全: events.jsonld / timeline.pdf / sm3_chain.txt / metadata.json"
echo "    SM3 链校验: OK"
echo "    篡改检测: 已检出"
echo "==========================================="
