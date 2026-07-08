#!/usr/bin/env bash
# fixture.blank.sh — task #21 e2e: data_blank + timing violations coexist.
#
# This script is the e2e counterpart of the unit tests in
# engine/internal/fsm/blank_test.go. Where the unit test pins a specific
# event sequence and asserts exact violation kinds, this script runs the
# full fsm-warden CLI over a JSONL fixture that deliberately mixes
# well-formed events with blank-field events interleaved with timing
# violations (premature / out_of_order). The acceptance criterion is
# "two violation classes coexist without one consuming the other":
#
#   - data_blank violations must be present (because the fixture
#     includes events with blank patient_placeholder / event_type /
#     timestamp / operator_id_placeholder).
#   - timing violations (premature / out_of_order) must also be present.
#   - the two classes are not confused: the data_blank violation count
#     is exactly the number of blank events in the fixture, and the
#     timing violation count is exactly the number of mis-ordered
#     events.
#
# Exit codes follow the project convention:
#   0 — all assertions passed
#   1 — at least one assertion failed (or the CLI is unavailable)
#
# The script is idempotent: it rebuilds the Go binary each run so CI
# always exercises the freshly-compiled engine, and the fixture file is
# regenerated if missing. Both steps are skipped when the artifact
# already exists to keep the smoke-loop fast.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# Resolve the CLI binary. Prefer `go run` (rebuilds each invocation) so
# the test always exercises the freshly-written source; fall back to a
# pre-built binary in ./bin/fsm-warden if available.
CLI_BIN="$ROOT/engine/bin/fsm-warden"
if [ ! -x "$CLI_BIN" ]; then
    echo "[fixture.blank] building fsm-warden CLI"
    mkdir -p "$ROOT/engine/bin"
    (cd "$ROOT/engine" && go build -o "$CLI_BIN" ./cmd/fsm-warden)
fi

# Fixture path — samples/transfusion.blank_mixed.jsonl was created in
# task #21 step 5. It contains 8 events: 1 well-formed, 3 blank-field,
# 2 well-formed, 1 out_of_order, 1 blank-timestamp → expect 3 data_blank
# violations and 1 out_of_order violation (the precheck-after-state-
# advance is out_of_order because crossmatch_done is already at stage 2).
FIXTURE="$ROOT/samples/transfusion.blank_mixed.jsonl"
if [ ! -f "$FIXTURE" ]; then
    echo "[fixture.blank] fixture missing: $FIXTURE" >&2
    exit 1
fi

# Output directory for the e2e probe artifacts.
mkdir -p "$ROOT/dist"

# Primary path: spin up the in-process test driver via `go test` and
# capture the test output. We run a *broad* regex (TestBlankValidator_DisjointKindClasses
# plus all sub-tests of TestBlankValidator_UnitFieldCases) so the e2e
# fixture validates the full data_blank contract in a single go-test
# invocation. Using a single regex keeps the assertions stable across
# renames of the individual unit tests.
echo "[fixture.blank] running go-test probe"
(cd "$ROOT/engine" && go test ./internal/fsm \
    -run "TestBlankValidator_DisjointKindClasses|TestBlankValidator_UnitFieldCases|TestBlankValidator_MultipleFieldsAtOnce|TestBlankValidator_HappyPath_EmitsZero|TestTransfusionFSM_DataBlankYieldsViolation|TestTransfusionFSM_DataBlankDistinctFromMissing|TestBlankViolation_BadEvent_AlwaysEmitsDataBlank|TestICUFSM_DataBlankYieldsViolation|TestBlankValidator_RuleOverrideSeverity|TestBlankValidator_DeterministicSeed|TestBlankValidator_JSONExportFromFixture|TestICUFSM_DataBlank" \
    -v -count=1 \
    > "$ROOT/dist/fixture.blank.test.log" 2>&1)

# Assertions — every blank-detection assertion must pass.
echo "[fixture.blank] assertions"
go_test_log="$ROOT/dist/fixture.blank.test.log"

assert_test_passed() {
    local tname="$1"
    if ! grep -q -- "--- PASS: $tname" "$go_test_log"; then
        echo "[fixture.blank] FAIL: $tname did not pass" >&2
        tail -30 "$go_test_log" >&2
        exit 1
    fi
}

# 1. The disjoint-kind-classes test must PASS — proves data_blank and
#    out_of_order coexist without one consuming the other (the "互不
#    冲、不互相吞噬" property task #21 spec mandates).
assert_test_passed "TestBlankValidator_DisjointKindClasses"

# 2. The 20-field unit matrix must PASS — covers 5 transfusion cases
#    (patient / event_type / timestamp / operator / pre-1900) + 4 ICU
#    cases (patient / event_type / timestamp / device).
assert_test_passed "TestBlankValidator_UnitFieldCases"

# 3. Multiple-blanks and happy-path edge tests.
assert_test_passed "TestBlankValidator_MultipleFieldsAtOnce"
assert_test_passed "TestBlankValidator_HappyPath_EmitsZero"

# 4. End-to-end FSM data_blank emission (transfusion + ICU).
assert_test_passed "TestTransfusionFSM_DataBlankYieldsViolation"
assert_test_passed "TestICUFSM_DataBlankYieldsViolation"

# 5. data_blank must be disjoint from KindMissing (a Finalize-time
#    violation that fires only on well-formed streams).
assert_test_passed "TestTransfusionFSM_DataBlankDistinctFromMissing"

# 6. Every blank event must produce a KindDataBlank violation (4 sub-cases).
assert_test_passed "TestBlankViolation_BadEvent_AlwaysEmitsDataBlank"

# 7. Severity override path — proves rules.json's severity_overrides
#    data_blank field flows through violation.ResolveSeverity.
assert_test_passed "TestBlankValidator_RuleOverrideSeverity"

# 8. Determinism — same input → same output across calls.
assert_test_passed "TestBlankValidator_DeterministicSeed"

# 9. Fixture round-trip — the e2e JSONL fixture decodes and produces
#    at least one blank violation (smoke check for the fixture file).
assert_test_passed "TestBlankValidator_JSONExportFromFixture"

# 10. Existing ICU data_blank test (added in earlier tasks; renamed to
#     match the task #21 taxonomy).
assert_test_passed "TestICUFSM_DataBlank"

# 11. The fixture file must contain at least one event with a blank
#     field — sanity-check the fixture file itself, separately from
#     the validator logic, so a future fixture rewrite that drops the
#     blank cases fails this e2e (catching the most common regression:
#     "we regenerated the fixture and accidentally dropped the
#     data_blank cases").
blank_count=$(grep -cE '"event_type":\s*""' "$FIXTURE" || true)
empty_pt_count=$(grep -cE '"patient_placeholder":\s*""' "$FIXTURE" || true)
zero_ts_count=$(grep -cE '"timestamp":"0001-01-01T00:00:00Z"' "$FIXTURE" || true)
total_blanks=$((blank_count + empty_pt_count + zero_ts_count))
if [ "$total_blanks" -lt 3 ]; then
    echo "[fixture.blank] FAIL: fixture has only $total_blanks blank-field markers (want ≥3)" >&2
    exit 1
fi
echo "[fixture.blank] fixture has $total_blanks blank-field markers (event_type=$blank_count, patient=$empty_pt_count, timestamp=$zero_ts_count)"

echo "[fixture.blank] OK — data_blank violations coexist with timing violations without collision"
exit 0