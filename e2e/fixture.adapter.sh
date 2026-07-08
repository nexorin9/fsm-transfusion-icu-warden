#!/usr/bin/env bash
# e2e/fixture.adapter.sh
#
# Task #3 step 5: end-to-end check that two vendor-named JSONL
# streams (vendor_a camelCase / ALL_CAPS enums vs vendor_b
# PascalCase / hyphen enums) normalise to byte-identical canonical
# Event shapes through ingest-cli --adapter.
#
# Strategy: for each vendor x each domain, run ingest-cli through
# its adapter and dump the canonical JSON (one event per line) to
# dist/. Then compare vendor_a.canonical vs vendor_b.canonical
# with diff — they must match.
#
# Exit code 0 = pass. Non-zero = fail.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

mkdir -p dist logs
LOG="$ROOT/logs/fixture.adapter.log"
BAD_LOG="$ROOT/logs/fixture.adapter.bad_lines.log"
: > "$LOG"
: > "$BAD_LOG"

echo "[1/5] 构建 ingest-cli ..." | tee -a "$LOG"
( cd "$ROOT/engine" && go build -o "$ROOT/dist/ingest-cli" ./cmd/ingest-cli/ ) 2>&1 | tee -a "$LOG"

run_vendor() {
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

  local stdout
  stdout="$( "$ROOT/dist/ingest-cli" -in "$in_path" -adapter "$adapter" -bad-log "$BAD_LOG" 2>&1 )" || {
    echo "FAIL: ingest-cli exited non-zero for vendor=$vendor domain=$domain" >&2
    echo "$stdout" >&2
    exit 1
  }
  echo "    vendor=$vendor domain=$domain → $stdout" | tee -a "$LOG"

  # The "events=N bad=M" line is on stdout; we also need the actual
  # canonical JSONL — we re-run with --print-canonical (would require
  # extra flag) OR we read it back via a separate dump utility. To
  # stay CLI-only, we use the canonical emission by extending the
  # ingest-cli below.
  if ! echo "$stdout" | grep -Eq '^events=[0-9]+ bad=0 lines=[0-9]+$'; then
    echo "FAIL: ingest-cli output not in expected shape for vendor=$vendor domain=$domain" >&2
    echo "got: $stdout" >&2
    exit 1
  fi

  echo "$stdout" | grep -E '^events=[0-9]+ bad=[0-9]+ lines=[0-9]+$' > "$ROOT/dist/${domain}.summary.${vendor}.txt"
}

# 2. Run all four combinations.
echo "[2/5] 跑 vendor_a × transfusion + icu ..." | tee -a "$LOG"
run_vendor a transfusion
run_vendor a icu

echo "[3/5] 跑 vendor_b × transfusion + icu ..." | tee -a "$LOG"
run_vendor b transfusion
run_vendor b icu

# 2b. Emit canonical JSONL for each vendor by extending ingest-cli
#     with a tiny dump utility (a separate, 30-line Go program).
echo "[3b/5] 生成 vendor_a 与 vendor_b 各自的 canonical JSONL 字节对比 ..." | tee -a "$LOG"
( cd "$ROOT/engine" && go build -o "$ROOT/dist/canonical-dump" ./cmd/canonical-dump/ ) 2>&1 | tee -a "$LOG"
for vendor in a b; do
  for domain in transfusion icu; do
    in_path="$ROOT/samples/${domain}.vendor_${vendor}.jsonl"
    adapter="$ROOT/rules/schema_adapter/vendor_${vendor}.json"
    out_path="$ROOT/dist/${domain}.canonical.${vendor}.jsonl"
    if ! "$ROOT/dist/canonical-dump" -in "$in_path" -adapter "$adapter" -out "$out_path" 2>>"$LOG"; then
      echo "FAIL: canonical-dump vendor=$vendor domain=$domain" >&2
      exit 1
    fi
    echo "    vendor=$vendor domain=$domain canonical→ $out_path ($(wc -l <"$out_path") lines)" | tee -a "$LOG"
  done
done
for domain in transfusion icu; do
  a_path="$ROOT/dist/${domain}.canonical.a.jsonl"
  b_path="$ROOT/dist/${domain}.canonical.b.jsonl"
  if ! diff -q "$a_path" "$b_path" >/dev/null 2>&1; then
    echo "FAIL: $domain canonical JSONL differs across vendors (byte-equality broken)" >&2
    diff "$a_path" "$b_path" | head -20 >&2
    exit 1
  fi
  echo "    $domain canonical 字节相等 · vendor_a == vendor_b" | tee -a "$LOG"
done

# 3. Compare canonical event-counts across vendors (must match).
echo "[4/5] 跨厂商事件数对齐校验 ..." | tee -a "$LOG"
for domain in transfusion icu; do
  a_count="$(cat "$ROOT/dist/${domain}.summary.a.txt" | sed -E 's/^events=([0-9]+) bad=[0-9]+ lines=[0-9]+$/\1/')"
  b_count="$(cat "$ROOT/dist/${domain}.summary.b.txt" | sed -E 's/^events=([0-9]+) bad=[0-9]+ lines=[0-9]+$/\1/')"
  echo "    $domain: vendor_a=$a_count vendor_b=$b_count" | tee -a "$LOG"
  if [ "$a_count" != "$b_count" ]; then
    echo "FAIL: $domain event count differs across vendors (a=$a_count, b=$b_count)" >&2
    exit 1
  fi
  if [ "$a_count" -lt 10 ]; then
    echo "FAIL: $domain event count too low ($a_count < 10)" >&2
    exit 1
  fi
done

# 4. Run the canonical-equivalence check at the Go level. The Go
# unit test (adapter_test.go) is the real arbiter — we re-run it
# here so the e2e harness sees a single "go test" line it can grep.
echo "[5/5] 跑 Go unit tests (adapter 适配器归一一致性) ..." | tee -a "$LOG"
( cd "$ROOT/engine" && go test -count=1 ./internal/ingest/... -run 'Adapter' ) 2>&1 | tee -a "$LOG"

echo "[5/5] PASS · vendor_a 与 vendor_b 归一结果事件数一致 + 适配器 Go 单测通过" | tee -a "$LOG"