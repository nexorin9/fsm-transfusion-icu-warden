#!/usr/bin/env bash
# e2e/fixture.sm3_verify.sh — task #32 e2e: SM3 哈希链逐条校验 + 回放验证
#
# 端到端验证「evidence 导出 → SM3 链 verify → 篡改检测」
#   1. 准备 10 条脱敏事件流（injected.jsonl 复用，≥10 条）
#   2. 跑 fsm-warden evidence，导出 evidence.jsonld.zip
#   3. 跑 fsm-warden evidence verify，期望 exit code = 0
#   4. 解 ZIP → 篡改 sm3_chain.txt 中间一条（flipping 1 byte）
#   5. 重新打包 → 跑 verify，期望 exit code ≠ 0
#   6. 验证 metadata.json chain_hash 与 sm3_chain.txt 末位 hash 一致
#   7. 期望：篡改一定被 SM3 链检出（mid-tamper 比 first/last 更难被旁路）
#
# 跑法：bash e2e/fixture.sm3_verify.sh
# 退出码：0 通过；非 0 失败
# 与 evidence_export.sh 的差异：
#   - 篡改 sm3_chain.txt（哈希链本体）而不是 events.jsonld（数据层）
#   - 覆盖 task #32 哈希链"逐条校验 + 回放验证"的语义
#   - 验证 metadata.chain_hash 与 chain 末位 hash 一致（额外一致性）

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

ERR_LOG="${ROOT}/logs/e2e.sm3_verify.stderr.log"
mkdir -p "${ROOT}/logs"
: > "$ERR_LOG"

on_err() {
    local exit_code=$?
    local step_name=$1
    local lineno=$2
    echo "" >&2
    echo "========================================" >&2
    echo "e2e/fixture.sm3_verify.sh 失败" >&2
    echo "  步骤 : $step_name" >&2
    echo "  行号 : $lineno" >&2
    echo "  退出码: $exit_code" >&2
    echo "  stderr (前 10 行):" >&2
    tail -n 10 "$ERR_LOG" 2>/dev/null >&2 || echo "  (无)" >&2
    echo "========================================" >&2
    exit "$exit_code"
}

echo "==========================================="
echo "  e2e: SM3 哈希链逐条校验 (task #32)"
echo "  工作目录: $ROOT"
echo "==========================================="
echo ""

# ---------- 步骤 1：准备事件流 ----------
trap 'on_err "1/7 准备事件流" $LINENO' ERR
echo "[1/7] 准备脱敏事件流 samples/injected.jsonl ..."
mkdir -p samples
(cd engine && go run ./cmd/fsm-warden inject \
    --domain transfusion \
    --kinds premature,missing,out_of_order \
    --n 5 \
    --out ../samples/injected.jsonl) 2>>"$ERR_LOG" 1>/dev/null
N=$(wc -l < samples/injected.jsonl | tr -d ' ')
[ "$N" -ge 10 ] || { echo "FAIL: 事件流过少 ($N, 期望 ≥10)"; exit 1; }
echo "    -> samples/injected.jsonl = $N 条"
echo ""

# ---------- 步骤 2：evidence 导出 ----------
trap 'on_err "2/7 evidence 导出" $LINENO' ERR
echo "[2/7] fsm-warden evidence --out evidence.jsonld.zip ..."
(cd engine && go run ./cmd/fsm-warden evidence \
    --in ../samples/injected.jsonl \
    --domain transfusion \
    --operator OP-AUDIT-SM3-007 \
    --device WS-INFO-SM3-04 \
    --out ../evidence.jsonld.zip) 2>>"$ERR_LOG"
[ -s evidence.jsonld.zip ] || { echo "FAIL: evidence.jsonld.zip 未生成"; exit 1; }
ZIP_SIZE=$(stat -f %z evidence.jsonld.zip 2>/dev/null || stat -c %s evidence.jsonld.zip)
echo "    -> evidence.jsonld.zip = $((ZIP_SIZE / 1024)) KB"
echo ""

# ---------- 步骤 3：clean verify（期望 exit code = 0）----------
trap 'on_err "3/7 clean verify" $LINENO' ERR
echo "[3/7] fsm-warden evidence verify (clean, 期望 exit code = 0) ..."
(cd engine && go run ./cmd/fsm-warden evidence verify \
    --in ../evidence.jsonld.zip) 2>>"$ERR_LOG"
echo "    -> SM3 链 OK (clean)"
echo ""

# ---------- 步骤 4：metadata.chain_hash ↔ chain 末位 hash 一致性校验 ----------
trap 'on_err "4/7 一致性校验" $LINENO' ERR
echo "[4/7] 验证 metadata.chain_hash 与 sm3_chain.txt 末位 hash 一致 ..."
python3 -c "
import zipfile, json, sys
with zipfile.ZipFile('evidence.jsonld.zip') as zf:
    meta = json.loads(zf.read('metadata.json'))
    chain_text = zf.read('sm3_chain.txt').decode('utf-8')
chain_lines = [l for l in chain_text.splitlines() if l.strip()]
last_entry = json.loads(chain_lines[-1])
assert last_entry['hash'] == meta['chain_hash'], (
    f'chain 末位 hash ({last_entry[\"hash\"][:16]}...) != metadata.chain_hash ({meta[\"chain_hash\"][:16]}...)')
print(f'    metadata.chain_hash: {meta[\"chain_hash\"][:16]}...')
print(f'    chain 末位 hash:     {last_entry[\"hash\"][:16]}...')
print(f'    chain entries:       {len(chain_lines)} (events={meta[\"event_count\"]})')
" 2>>"$ERR_LOG"
echo "    -> 一致性 OK"
echo ""

# ---------- 步骤 5：篡改 sm3_chain.txt 中间一条 ----------
trap 'on_err "5/7 篡改 chain 中间一条" $LINENO' ERR
echo "[5/7] 篡改 sm3_chain.txt 中间一条的 canonical_input ..."
TAMPERED="${ROOT}/evidence.sm3_tampered.zip"
# 中间位置：N 条事件 → 选第 max(1, N//2) 条
MID_IDX=$(( N / 2 ))
[ "$MID_IDX" -ge 1 ] || MID_IDX=1
echo "    目标条目 (1-based): $MID_IDX"
python3 -c "
import zipfile, json, sys
src = 'evidence.jsonld.zip'
dst = 'evidence.sm3_tampered.zip'
target_idx = $MID_IDX  # 1-based

with zipfile.ZipFile(src, 'r') as zin:
    files = {}
    for item in zin.infolist():
        files[item.filename] = zin.read(item.filename)

# Parse sm3_chain.txt, flip 1 byte in canonical_input of target entry.
chain_text = files['sm3_chain.txt'].decode('utf-8')
chain_lines = [l for l in chain_text.splitlines() if l.strip()]
target_0 = target_idx - 1
entry = json.loads(chain_lines[target_0])
canon = entry['canonical_input']
assert len(canon) > 5, 'canonical too short'
pos = len(canon) // 2
# byte^0x20 flips case bit (ASCII) — keeps JSON valid.
tampered_canon = canon[:pos] + chr(ord(canon[pos]) ^ 0x20) + canon[pos+1:]
entry['canonical_input'] = tampered_canon
chain_lines[target_0] = json.dumps(entry, ensure_ascii=False)
new_chain = '\n'.join(chain_lines) + '\n'
files['sm3_chain.txt'] = new_chain.encode('utf-8')

with zipfile.ZipFile(dst, 'w', zipfile.ZIP_STORED) as zout:
    for name, data in files.items():
        zout.writestr(name, data)

print(f'    篡改条目 index={target_idx} (event_index={entry[\"event_index\"]})')
print(f'    原始 canonical 中位: 0x{ord(canon[pos]):02x}')
print(f'    篡改后 canonical 中位: 0x{ord(tampered_canon[pos]):02x}')
" 2>>"$ERR_LOG"
TAMPERED_SIZE=$(stat -f %z "$TAMPERED" 2>/dev/null || stat -c %s "$TAMPERED")
echo "    -> $TAMPERED = $((TAMPERED_SIZE / 1024)) KB"
echo ""

# ---------- 步骤 6：verify 篡改后的包（期望 exit code ≠ 0）----------
echo "[6/7] fsm-warden evidence verify (tampered, 期望 exit code ≠ 0) ..."
# 临时 disable ERR trap 避免 verify 的非 0 退出码触发 on_err。
trap - ERR
set +e
(cd engine && go run ./cmd/fsm-warden evidence verify \
    --in ../evidence.sm3_tampered.zip) 2>>"$ERR_LOG"
VERIFY_EXIT=$?
set -e
trap 'on_err "6/7 verify tampered" $LINENO' ERR

if [ "$VERIFY_EXIT" -eq 0 ]; then
    echo "FAIL: 篡改后 verify 仍报 OK，SM3 链未生效"
    exit 1
fi
echo "    -> 篡改被 SM3 链检出 (verify exit code = $VERIFY_EXIT, 期望 != 0)"
echo ""

# ---------- 步骤 7：清理 + 报告 ----------
trap 'on_err "7/7 清理" $LINENO' ERR
echo "[7/7] 清理临时文件 ..."
rm -f evidence.sm3_tampered.zip
echo "    -> evidence.sm3_tampered.zip 已删除"
echo ""

echo "==========================================="
echo "  ✓ e2e/fixture.sm3_verify.sh 验收通过"
echo "    evidence.jsonld.zip = $((ZIP_SIZE / 1024)) KB"
echo "    事件流 = $N 条 → chain = $N entries"
echo "    clean verify:  exit code = 0"
echo "    tamper verify: exit code = $VERIFY_EXIT (期望 != 0)"
echo "    metadata.chain_hash ↔ chain 末位 hash: 一致"
echo "==========================================="
