#!/usr/bin/env bash
# e2e/fixture.ingest.sh
#
# Task #2 step 5: end-to-end ingest check on the canonical sample files.
#
# - Builds the ingest-cli binary from engine/cmd/ingest-cli.
# - Runs it on samples/transfusion.normal.jsonl and samples/icu.normal.jsonl.
# - Asserts the output line is "events=N bad=0 lines=N" for both files.
# - Writes a per-fixture transcript under logs/ so the Phase 7 cleanup
#   target can be confirmed.
#
# Exit code 0 = pass. Non-zero = fail (the e2e harness checks this).

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

mkdir -p logs
LOG="$ROOT/logs/fixture.ingest.log"
BAD_LOG="$ROOT/logs/fixture.ingest.bad_lines.log"

# 1. Build the binary. `go build` is invoked from engine/ so the go.mod
# is found; the output is dropped into the project-root dist/.
echo "[1/4] 构建 ingest-cli ..." | tee -a "$LOG"
( cd "$ROOT/engine" && go build -o "$ROOT/dist/ingest-cli" ./cmd/ingest-cli/ ) 2>&1 | tee -a "$LOG"

# 2. Run on transfusion normal sample.
echo "[2/4] 跑 samples/transfusion.normal.jsonl ..." | tee -a "$LOG"
T_OUT="$("$ROOT/dist/ingest-cli" -in "$ROOT/samples/transfusion.normal.jsonl" -bad-log "$BAD_LOG" 2>&1)"
echo "    $T_OUT" | tee -a "$LOG"
if ! echo "$T_OUT" | grep -Eq '^events=[0-9]+ bad=0 lines=[0-9]+$'; then
  echo "FAIL: transfusion output not in expected shape" >&2
  exit 1
fi
T_EVENTS=$(echo "$T_OUT" | sed -E 's/^events=([0-9]+).*/\1/')
if [ "$T_EVENTS" -lt 30 ]; then
  echo "FAIL: transfusion events=$T_EVENTS < 30 (spec requires ≥30)" >&2
  exit 1
fi

# 3. Run on ICU normal sample.
echo "[3/4] 跑 samples/icu.normal.jsonl ..." | tee -a "$LOG"
I_OUT="$("$ROOT/dist/ingest-cli" -in "$ROOT/samples/icu.normal.jsonl" -bad-log "$BAD_LOG" 2>&1)"
echo "    $I_OUT" | tee -a "$LOG"
if ! echo "$I_OUT" | grep -Eq '^events=[0-9]+ bad=0 lines=[0-9]+$'; then
  echo "FAIL: icu output not in expected shape" >&2
  exit 1
fi
I_EVENTS=$(echo "$I_OUT" | sed -E 's/^events=([0-9]+).*/\1/')
if [ "$I_EVENTS" -lt 30 ]; then
  echo "FAIL: icu events=$I_EVENTS < 30 (spec requires ≥30)" >&2
  exit 1
fi

# 4. Summary.
echo "[4/4] PASS · transfusion events=$T_EVENTS, icu events=$I_EVENTS" | tee -a "$LOG"
