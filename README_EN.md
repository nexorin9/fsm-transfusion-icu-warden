# fsm-transfusion-icu-warden

> Transfusion / ICU clinical event-stream FSM security analyzer (State Machine Warden) — extending LangSec's "data format as the security boundary" from software security to the clinical event-stream security of Chinese hospital CIS.

## Project Overview

`fsm-transfusion-icu-warden` is a **deterministic finite-state machine (FSM) engine** + **vulnerability attributer** + **flying-inspection evidence pack exporter**. It consumes desensitized event streams from transfusion verification and ICU monitoring, **explicitly specifies** the set of legal event sequences, and surfaces sequence vulnerabilities such as "premature / missing / out-of-order / timestamp drift / data blank" at the moment of **ingestion** or during **post-hoc replay**, attributing them to **process vulnerabilities** rather than "human errors". Results are delivered to the transfusion department / ICU head nurse / quality control office / IT department as timeline visualizations plus a flying-inspection evidence pack.

### Core Differentiation

- **Core path is LLM-free**: The FSM engine (Go) is compute-intensive, table-driven, and built on an explicit state-transition closure table. The LLM appears only in the **clinical translation layer** (Python translation layer, with an offline mock fallback) as a pluggable adapter.
- **News mechanism mapped to a module**: Anchored to LangSec's *Seventy Years of Parsing* — "data format as the security boundary" and "malformed input can break business logic". Sequence errors in transfusion verification / ICU monitoring are the clinical analogue of business-logic breakage (isomorphic block: input format validation → business-logic mapping → abnormal output detection).
- **3 core modules** (≥ 40% of tasks): M2 FSM engine core (≈35% of tasks) + M3 vulnerability attributer (≈12% of tasks) + M4 red-team sample injector (≈8% of tasks).

## Stakeholders and Trigger Scenarios

| Role | Trigger Moment | Concern |
|------|----------------|---------|
| **Transfusion Department** | Monthly QC / pre-flight-check | Whether the transfusion-verification event stream has sequence vulnerabilities such as "blood issued before crossmatch complete / double-person verification missing signatures" |
| **ICU Head Nurse** | Weekly review / adverse-event tracing | Whether "premature sampling / missing alerts" in the ICU monitoring event stream can be detected structurally after the fact |
| **Quality Control Office** | Flying-inspection material preparation | Whether vulnerability attribution + audit trail + evidence pack can be exported within 5 minutes |
| **IT Department** | Rule-version iteration | Whether the FSM rules JSON supports hot reload, province-specific pluggability, and gray release |

- **Real-time**: When the HIS/CIS transfusion module emits an event, the FSM engine consumes it downstream of the event logger in real time, immediately flagging sequence violations in red and writing them to an interception log (bypass consumption, **does not** write back into HIS).
- **Post-hoc**: A QC officer or transfusion staff pulls yesterday's / last week's event stream CSV/JSONL, runs `fsm-warden replay --domain transfusion|icu`, and gets a vulnerability attribution table + timeline HTML + flying-inspection evidence pack in JSON-LD.

## Minimal Data Contract (Desensitized Placeholders)

```json
// Transfusion event (transfusion)
{
  "patient_placeholder": "<P-EXAMPLE-001>",
  "abo": "A", "rh": "+",
  "lot_id": "<EXAMPLE_LOT>",
  "event_type": "precheck|blood_issued|transfusion_start|double_sign|transfusion_end",
  "timestamp": "2026-07-01T08:30:00+08:00",
  "operator_id_placeholder": "<OP-001>",
  "device_id_placeholder": "<DEV-001>"
}

// ICU event (icu)
{
  "patient_placeholder": "<P-EXAMPLE-001>",
  "sample_type": "vital_sign|lab_sample|alert",
  "vital_sign": "hr|map|spo2|...",
  "value": 78,
  "device_id": "<DEV-002>",
  "sampling_time": "2026-07-01T08:35:00+08:00",
  "alert_flag": false
}
```

## Core Modules

| Module | Sub-modules / Responsibilities | Stack |
|--------|-------------------------------|-------|
| **M1 Event-Stream Normalization** | Schema adapter (multi-vendor field-name normalization) + JSONL streaming decoder + hot reload | Go |
| **M2 FSM Engine Core** | Transfusion + ICU dual domains + nested sub-FSMs (double verification / alert escalation) + cross-domain switching + explicit rejection of illegal sequences + timestamp drift + data blank | Go (core) |
| **M3 Vulnerability Attributer** | 5 vulnerability categories (premature / missing / out_of_order / timestamp_drift / data_blank) + severity 0-3 + attribution-chain generation | Go |
| **M4 Red-Team Sample Injector** | Auto-generation of 3-5 categories of vulnerability samples + compound injection + baseline benchmark | Go + Python |
| **M5 Timeline Visualization** | React Flow timeline + Mermaid static fallback + hover-to-show attribution chain + click-to-show violation detail panel | Node 20 + TS 5 (primary) + Mermaid (fallback) |
| **M6 Flying-Inspection Evidence Pack Export** | JSON-LD + timeline PDF + SM3 hash chain + ZIP | Go |
| **M7 Rule Hot Reload** | fsnotify + province-version pluggability + WORM journal | Go |
| **M8 Clinical Translation Layer** | FSM → three-sentence skeleton + readability self-evaluation + offline mock fallback | Python 3.11 |
| **M9 CLI Entry** | `fsm-warden replay / inject / evidence / rules` + one-shot `make demo` | Go + Makefile |

## Dependencies

- **Go 1.22+**: Core FSM engine, CLI, rule loading, JSON-LD, SM3 hash chain
- **Node 20+ / TypeScript 5+**: Timeline visualization (Vite + React Flow)
- **Python 3.11+** (**optional**, the offline-mock mode requires no install): Clinical translation layer LLM adapter
- **Make**: One-shot demo chaining (`make demo` / `make test` / `make e2e` / `make build`)
- **Chromium** (**optional**, screenshot only): `docs/screenshot-timeline.png`

### Key Third-Party Libraries

| Library | Purpose | Required |
|---------|---------|----------|
| `github.com/spf13/cobra` | CLI subcommand routing | Yes |
| `github.com/tjfoc/gmsm` | SM3 hash chain | Yes |
| `github.com/piprate/jsonld` | JSON-LD 1.1 serialization | Yes |
| `github.com/signintech/gopdf` | Timeline PDF rendering | Yes |
| `github.com/fsnotify/fsnotify` | Rule hot reload | Yes |
| `react-flow` / `mermaid` | Timeline visualization | Yes |
| `pydantic` / `jinja2` | Python translation layer | LLM mode only |

## Demo Loop (5 minutes)

```bash
# 1. Install dependencies
make install

# 2. Generate desensitized samples (inject 3 categories of vulnerabilities)
make seed

# 3. Run transfusion event-stream replay + vulnerability attribution + timeline
make replay

# 4. Generate M5 timeline (dist/timeline.json + dist/timeline.html + web/dist/ sync)
make render

# 5. Export flying-inspection evidence pack
make evidence

# 6. Verify (grep vulnerability counts match spec MVP)
make verify
```

Or a single command `make demo` chains install + seed + replay + render + evidence + verify.

### M5 Timeline (Mermaid Fallback + React Flow SPA)

```bash
# Generate timeline artifacts (4 files)
make render
# Or:
./fsm-warden render --in samples/transfusion.normal.jsonl --domain transfusion \
    --rules rules/transfusion.default.json

# Start React Flow SPA (dev mode, Vite + HMR)
cd web && npm run dev
# Open http://localhost:5173/ in the browser

# Or static build (no Node runtime required)
cd web && npm run build && npm run preview
# Open http://localhost:5173/ in the browser

# View the Mermaid sequence-diagram fallback offline (no Node / no service required)
open dist/timeline.html
```

`dist/timeline.json` is the entry data for the React Flow SPA (HTTP fetch), and is also the deliverable for spec.md MVP acceptance story 4 "timeline visualization". `dist/timeline.html` is the Mermaid sequence-diagram fallback (no Node / no network required — can be emailed and opened on the flying-inspection site).

## Project Structure

```
fsm-transfusion-icu-warden/
├── README.md                ← This file
├── qrcode.jpg               ← Official account QR code
├── .gitignore
├── Makefile                 ← make demo / make test / make e2e / make build
├── rules/                   ← FSM rules JSON (including schema_adapter/)
├── samples/                 ← Desensitized event-stream samples (normal + violations)
├── engine/                  ← Go engine (M1-M7, M9)
│   ├── cmd/fsm-warden/      ← CLI entry
│   └── internal/            ← {ingest, fsm, violation, inject, evidence, rules, render}
├── web/                     ← Node visualization layer (M5)
├── llm/                     ← Python translation layer (M8)
├── benchmark/               ← Baseline comparison + scoring report
├── e2e/                     ← End-to-end shell scripts
├── dist/                    ← Vite build artifacts + demo screenshots
├── docs/                    ← Screenshots referenced in README
└── tests/                   ← Cross-stack fixtures and unit tests
```

## Anti-Realistic-Data Discipline

- No real admission numbers / patient names / real lot IDs / real expiry dates; unified placeholders `<P-EXAMPLE-001>` / `<EXAMPLE_LOT>` / `<OP-001>` / `<DEV-001>`.
- No diagnostic recommendations; the M8 translation layer only covers "event order + vulnerability attribution" and does not enter clinical decision-making.
- No write-back into HIS / CIS / transfusion information system / ICU monitoring; bypass consumption + audit trail + export.

## What This Project Does NOT Do (avoid wasted effort)

- No real-time threshold alarming (Mindray / Philips central monitoring stations already cover this) — this project focuses on **post-hoc replay + vulnerability attribution**.
- No blood-type matching / crossmatch decisions (Haemonetics / Terumo already cover this).
- No patient records / full medication workflow (HIS / LIS already cover this).
- No rewriting of FSM engine shells (`looplab/fsm` / `stateless` are mature) — this project only builds the "event → state" mapping layer and the clinical-rule semantics.

## Acceptance Stories

The complete MVP acceptance stories are in `spec.md` (real-time interception / ICU bypass / red-team injection / timeline visualization / flying-inspection evidence pack / rule hot reload / province-version pluggability — 7 in total).

## Timeline Demo

`make demo` uses the injected sample (`samples/injected.jsonl`, 849 events / 402 vulnerabilities) to generate a static timeline at `dist/timeline.html` (no Node dependency, can be opened offline / on the flying-inspection site). The image below is a headless screenshot of that page: vulnerable events are highlighted as pink `rect` blocks, and the page header summarizes vulnerability counts and severities (`s2 premature ×50` / `s2 out_of_order ×50` / `s3 missing ×302`), with a Chinese-readable attribution chain in the Note at the bottom. When the event volume is large, the static diagram only draws the top 60 priority violations (full counts come from the page-header summary and `dist/timeline.json`; for the interactive full view, see the React Flow SPA at `web/`).

![Timeline](docs/screenshot-timeline.png)

Reproduction commands:

```bash
make render                                       # Generate dist/timeline.{json,html}
# Method A: Use the web/screenshot.py script (playwright preferred, Chrome headless fallback)
cd web && python3 screenshot.py --viewport 1400x2400 \
    --out ../docs/screenshot-timeline.png
python3 screenshot_test.py                        # Acceptance: size > 10KB & resolution ≥ 1280×720
# Method B: Direct Google Chrome headless (no Python dependency)
"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
  --headless=new --disable-gpu --window-size=1400,2400 --virtual-time-budget=7000 \
  --screenshot="$PWD/docs/screenshot-timeline.png" "file://$PWD/dist/timeline.html"
```

`playwright.config.ts` (project root) reserves the Node `@playwright/test` e2e screenshot entry (viewport 1280×720 / headless / screenshot output to `docs/`), sharing the same screenshot contract as `web/screenshot.py`. The current round defaults to the Python script path to avoid pulling the Playwright Node browser binaries.

## Benchmark

The M4 red-team benchmark runs the FSM engine against a "head-nurse manual review" baseline (same batch of events, same ground truth) on **3 vulnerability categories × 50 samples = 150 desensitized samples** (seed `20260708`). **spec.md MVP acceptance story 3 requires `FSM_recall ≥ 0.9`; the measured `FSM_recall = 1.0000` passes**. For the detailed methodology, the TL;DR bar chart, and the file index, see [`benchmark/README.md`](benchmark/README.md); this section only gives the headline numbers and reproducible commands.

### Key Numbers

| Detector                | Precision | Recall   | F1       | time (ms) |
|-------------------------|----------:|---------:|---------:|----------:|
| **FSM Engine** (Go CLI) | **1.0000** | **1.0000** | **1.0000** |   9.67 |
| Baseline (head-nurse manual) |   0.7306  |   0.9400  |   0.8222  |   1.39    |

The **0.18 F1 gap** (FSM 1.00 vs baseline 0.82) is the ROI of the M4 deliverable: FSM replaces the high-false-positive / low-precision tail of fatigued manual review with a deterministic normalization of 0 false positives / 100% recall.

### Visualization (auto-generated)

![FSM vs baseline](benchmark/fsm_vs_baseline.svg)

> The chart above is auto-generated by [`benchmark/report.py`](benchmark/report.py) from `benchmark/fsm_vs_baseline.json` (matplotlib Agg backend, offline, no JavaScript). The Markdown backup is in [`benchmark/fsm_vs_baseline_report.md`](benchmark/fsm_vs_baseline_report.md).

### Reproducible Commands

```bash
# One-shot (recommended)
make bench

# Or four separate steps (debug / customize)
go build -o /tmp/fsm-warden ./engine/cmd/fsm-warden
go run ./engine/cmd/smoke-inject \
  -out /tmp/bench.in.jsonl -plans /tmp/bench.plans.json \
  -per-kind 50 -seed 20260708
python3 benchmark/run_benchmark.py \
  --in /tmp/bench.in.jsonl --plans /tmp/bench.plans.json \
  --fsm-cli /tmp/fsm-warden \
  --out benchmark/fsm_vs_baseline.json --seed 20260708
python3 benchmark/report.py \
  --in benchmark/fsm_vs_baseline.json \
  --svg benchmark/fsm_vs_baseline.svg \
  --md benchmark/fsm_vs_baseline_report.md
```

The frozen injected samples (**3 categories × 50 samples = 150**, sample_id ↔ encounter_id pairing reproducible) live at [`samples/transfusion.injected.jsonl`](samples/transfusion.injected.jsonl) along with their plan companion `samples/transfusion.injected.jsonl.plans.json`, ready to be reused for planned scoring (PGY / flying-inspection prep).

> The benchmark runner exits with **exit code 2** when `FSM_recall < 0.9` (CI-friendly); see `benchmark/README.md` §3 and the acceptance gate in `benchmark/benchmark_test.py`.

## Severity Grading

The FSM vulnerability attributer provides **0–3 four-level severities** for the **5 vulnerability categories**. The React Flow frontend, JSON-LD evidence, flying-inspection evidence pack, and benchmark report all consume this single table, with **M3 as the single source of truth** (`engine/internal/violation/severity.go`).

### Default Grading Table

| Kind (English)    | Kind (Chinese) | Severity Default | Design Rationale |
|-------------------|----------------|------------------|------------------|
| `premature`       | 超前 (Premature) | **2** (important) | Process gap, auditable |
| `out_of_order`    | 错序 (Out of Order) | **2** (important) | Process gap, auditable |
| `missing`         | 缺失 (Missing) | **3** (flying)     | **Flying-inspection focus** — the most frequently called-out item |
| `timestamp_drift` | 时间漂移 (Timestamp Drift) | **1** (notice)     | Clock noise — needs exposure but not alerting |
| `data_blank`      | 数据空白 (Data Blank) | **1** (notice)     | Data quality, not a process gap per se |
| `unknown_event`   | 未识别事件 (Unknown Event) | **0** (hint)       | Operational hint, e.g. vendor field renamed |

> **0 = hint** is operational only; **1 = notice** is worth attention but not requiring immediate response; **2 = important** is a process gap with audit trail; **3 = flying** is a flying-inspection focus.

### Rules JSON Override Example

`rules/<domain>.default.json` can declare `severity_overrides` (introduced at task #20+) or the legacy `severity` map at the top level, overriding the default table by `kind → 0..3`. **`severity_overrides` takes priority**, making it easy for regional hospitals to migrate in phases during the v1.1 upgrade:

```json
{
  "domain": "transfusion",
  "province_id": "GD",
  "version": "v1",
  "severity": {
    "missing":      3,
    "premature":    2,
    "out_of_order": 2,
    "timestamp_drift": 1,
    "data_blank":   1
  },
  "severity_overrides": {
    "missing":      2,
    "data_blank":   2,
    "timestamp_drift": 1
  }
}
```

The example above downgrades `missing` from flying-inspection focus 3 to important 2 (**only when the Guangdong provincial rules agree that it should no longer be a flying-inspection focus**), and raises `data_blank` from 1 to 2. `timestamp_drift` is written as 1 in both layers, with the same effect. `premature` / `out_of_order` are not declared in `severity_overrides`, so they fall back to 2 in `severity` and ultimately to 2 in the default table.

### Boundary Protection

- **Out-of-range value clipping**: When a rule author manually writes `"missing": 4` or `"data_blank": -1`, the engine **clips to 0..3** during `OverrideFromRules` decoding to prevent the React Flow legend colors from drifting away from the actual severities.
- **Unknown kinds silently dropped**: A kind that the engine does not yet recognize, e.g. `"rate_limit": 2`, will not break loading; known kinds in the same file still take effect.
- **Empty-file fallback**: When both `severity_overrides` and `severity` are missing, `ResolveSeverity` falls back to the default table; **never zero** (does not mistake "no rules" for hint).
- **JSON parse failure**: Still returns an error (not silently swallowed); the caller can log and fall back to the default, without breaking the flying-inspection audit trail.

### Code Entry Points

- Default table: `engine/internal/violation/severity.go` → `DefaultSeverity(k Kind) Severity`
- Parse + override: `OverrideFromRules(rulesJSON []byte) (OverrideMap, error)`
- Resolution entry: `ResolveSeverity(k Kind, overrides OverrideMap) Severity` (override first, default as fallback)
- Unit tests: `engine/internal/violation/severity_test.go` (5 categories × 1 sample + 6 boundary cases + real rules-file e2e)

## License

MIT

---

## Follow Us

Scan the QR code to follow our official account for updates and community access:

![Follow Us](qrcode.jpg)