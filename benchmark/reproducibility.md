# Reproducibility notes

The M4 benchmark is fully deterministic given a fixed seed, but the
*numeric* results still drift across Go / Python versions and CPU
architectures. This file pins the environment that produced the
canonical numbers in `README.md` so a reviewer can re-run and see
the same precision/recall.

## Toolchain

| Component         | Version used in canonical run          | Notes |
|-------------------|----------------------------------------|-------|
| Go                | `go1.22.x` (Homebrew)                  | The engine has zero third-party Go deps; `go.mod` pins `go 1.22`. |
| Python            | `Python 3.10.20` (Homebrew)            | Baseline + benchmark + tests; no `pip install` needed. |
| **matplotlib**    | `3.10.x`（only `report.py` SVG 报告）  | `Agg` backend，no display/X server；CJK 字体走 `Hiragino Sans GB` / `Heiti TC` / `Noto Sans CJK SC` 自动挑选。 |
| **numpy**         | `1.26.x`（only `deterministic_seed.py` / 测试）| 固定随机性；不参与 FSM / baseline 主路径。 |
| OS                | macOS 14.x (arm64)                     | Linux x86_64 should give identical *precision/recall* (deterministic); `time_ms` differs. |
| Architecture      | Apple M-series (arm64)                 | Same. |

## Third-party dependencies

The benchmark runner has **zero** third-party Python
dependencies for `baseline_sim.py` / `run_benchmark.py` /
`benchmark_test.py`. The only standard-library modules used are:
`argparse`, `json`, `os`, `random`, `statistics`, `subprocess`,
`sys`, `time`, `unittest`, `tempfile`.

`report.py`（**SVG / markdown 报告生成**）唯一新增依赖：
- `matplotlib>=3.5`（CI 标准环境一般已装；如未装请 `pip install matplotlib`）

The Go engine also has zero third-party Go dependencies
(`go.mod` lists only the `github.com/fsm-warden/engine` module
itself).

## Re-running the canonical benchmark

From the project root (`fsm-transfusion-icu-warden/`):

```bash
# 1. Build the Go CLI
go build -o /tmp/fsm-warden ./engine/cmd/fsm-warden

# 2. Generate the fixture (3 kinds × 50 samples = 150, seed 20260708)
go run ./engine/cmd/smoke-inject \
    -out /tmp/bench.in.jsonl \
    -plans /tmp/bench.plans.json \
    -per-kind 50 -seed 20260708

# 3. Run the benchmark
python3 benchmark/run_benchmark.py \
    --in /tmp/bench.in.jsonl \
    --plans /tmp/bench.plans.json \
    --fsm-cli /tmp/fsm-warden \
    --out benchmark/fsm_vs_baseline.json \
    --seed 20260708

# 4. Regenerate the SVG + markdown report
python3 benchmark/report.py \
    --in benchmark/fsm_vs_baseline.json \
    --svg benchmark/fsm_vs_baseline.svg \
    --md benchmark/fsm_vs_baseline_report.md
```

`fsm_vs_baseline.json` is byte-stable (modulo `time_ms`).
`fsm_vs_baseline.svg` is byte-stable up to the embedded `<dc:date>`
metadata (timestamp). The numeric labels and bar geometry are
deterministic for the same `fsm_vs_baseline.json` content. CI
should `diff` the JSON against a checked-in reference to catch
regressions *before* the precision/recall numbers drift.

## Why not pin Python exactly?

The Python parts of the benchmark (`baseline_sim.py`,
`run_benchmark.py`, `benchmark_test.py`) use only stable
standard-library surface area. Any CPython 3.9+ should produce
the same precision/recall. We pin 3.10 only because that is the
Homebrew default on the development machine; reviewers on other
versions should see identical results.

## Why not pin Go exactly?

The Go code uses only the standard library (no `go.sum` entries).
`go.mod` requires `go 1.22`; any 1.22.x or 1.23.x toolchain should
work. Newer 1.2x versions may add deprecation warnings but will
not change the runtime behaviour.
