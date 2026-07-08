#!/usr/bin/env bash
# e2e/fixture.adapter_multivendor.sh
#
# Task #16 acceptance: extend fixture.adapter.sh (vendor_a vs
# vendor_b) to also cover vendor_c — Chinese keys + full-width
# ASCII values. Three vendor flavours must collapse to byte-
# identical canonical JSONL for the same business events.
#
# Strategy:
#   1. Generate vendor_c samples from canonical (one-time).
#   2. For each domain × each vendor, run canonical-dump with the
#      vendor's adapter and write dist/<domain>.canonical.<vendor>.jsonl.
#   3. Diff the three canonical JSONLs per domain — they must match.
#   4. Re-run the Go unit test (adapter_multivendor_test.go) so the
#      e2e harness sees a "go test" line it can grep.
#
# Exit code 0 = pass. Non-zero = fail.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

mkdir -p dist logs
LOG="$ROOT/logs/fixture.adapter_multivendor.log"
BAD_LOG="$ROOT/logs/fixture.adapter_multivendor.bad_lines.log"
: > "$LOG"
: > "$BAD_LOG"

VENDORS=(a b c)
DOMAINS=(transfusion icu)

dump_vendor() {
  local vendor="$1"
  local domain="$2"
  local in_path="$ROOT/samples/${domain}.vendor_${vendor}.jsonl"
  local adapter="$ROOT/rules/schema_adapter/vendor_${vendor}.json"
  local out_path="$ROOT/dist/${domain}.canonical.${vendor}.jsonl"

  if [ ! -f "$in_path" ]; then
    echo "FAIL: missing sample $in_path" >&2
    exit 1
  fi
  if [ ! -f "$adapter" ]; then
    echo "FAIL: missing adapter $adapter" >&2
    exit 1
  fi

  if ! "$ROOT/dist/canonical-dump" \
      -in "$in_path" -adapter "$adapter" -out "$out_path" 2>>"$LOG"; then
    echo "FAIL: canonical-dump vendor=$vendor domain=$domain" >&2
    exit 1
  fi
  local n
  n="$(wc -l <"$out_path")"
  echo "    vendor=$vendor domain=$domain canonical→ $out_path ($n lines)" \
    | tee -a "$LOG"
}

# 1. Generate all three vendor samples (idempotent, byte-aligned).
echo "[1/5] 生成 vendor_a / vendor_b / vendor_c samples (同一 canonical 源) ..." | tee -a "$LOG"
if ! python3 "$ROOT/samples/_gen_vendor_all.py" 2>>"$LOG" | tee -a "$LOG"; then
  echo "FAIL: vendor sample generation" >&2
  exit 1
fi

# 2. Build canonical-dump binary (small Go tool that runs an adapter
#    and writes the canonical JSONL out).
echo "[2/5] 构建 canonical-dump ..." | tee -a "$LOG"
( cd "$ROOT/engine" && go build -o "$ROOT/dist/canonical-dump" ./cmd/canonical-dump/ ) 2>&1 | tee -a "$LOG"

# 3. Run all 3 vendors × 2 domains through canonical-dump.
echo "[3/5] 跑 3 vendors × 2 domains = 6 次 canonical-dump ..." | tee -a "$LOG"
for v in "${VENDORS[@]}"; do
  for d in "${DOMAINS[@]}"; do
    dump_vendor "$v" "$d"
  done
done

# 4. Diff: for each domain, the three canonical outputs must be
#    byte-identical (LangSec: same business event → same parse tree).
echo "[4/5] diff 三个 canonical 输出 · 应字节相等 ..." | tee -a "$LOG"
for d in "${DOMAINS[@]}"; do
  a_path="$ROOT/dist/${d}.canonical.a.jsonl"
  b_path="$ROOT/dist/${d}.canonical.b.jsonl"
  c_path="$ROOT/dist/${d}.canonical.c.jsonl"

  # Lines must match in count first — cheap sanity check.
  a_n="$(wc -l <"$a_path")"
  b_n="$(wc -l <"$b_path")"
  c_n="$(wc -l <"$c_path")"
  if [ "$a_n" != "$b_n" ] || [ "$a_n" != "$c_n" ]; then
    echo "FAIL: $d line count differs (a=$a_n b=$b_n c=$c_n)" >&2
    exit 1
  fi
  if [ "$a_n" -lt 10 ]; then
    echo "FAIL: $d sample count too low ($a_n < 10)" >&2
    exit 1
  fi

  # Full byte diff. -q to suppress the (potentially huge) diff body;
  # we only need the exit code.
  if ! diff -q "$a_path" "$b_path" >/dev/null 2>&1; then
    echo "FAIL: $d canonical differs across vendor_a vs vendor_b" >&2
    diff "$a_path" "$b_path" | head -20 >&2
    exit 1
  fi
  if ! diff -q "$b_path" "$c_path" >/dev/null 2>&1; then
    echo "FAIL: $d canonical differs across vendor_b vs vendor_c" >&2
    diff "$b_path" "$c_path" | head -20 >&2
    exit 1
  fi
  echo "    $d · vendor_a == vendor_b == vendor_c · $a_n 行字节相等" \
    | tee -a "$LOG"
done

# 5. Run the Go unit test (the real arbiter). Re-run here so the e2e
#    harness sees a "go test" line it can grep in CI logs.
echo "[5/5] 跑 Go unit tests (adapter multivendor) ..." | tee -a "$LOG"
( cd "$ROOT/engine" && go test -count=1 ./internal/ingest/... -run 'MultiVendor' ) 2>&1 | tee -a "$LOG"

echo "[5/5] PASS · 3 vendors (camelCase / PascalCase / 中文键+全角) 归一到同一 canonical" | tee -a "$LOG"