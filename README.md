# fsm-transfusion-icu-warden

> 输血 / ICU 临床事件流 FSM 安全分析器（State Machine Warden）——把 LangSec「数据格式即安全边界」从软件安全推广到中国医院 CIS 临床事件流安全。

## 项目简介

`fsm-transfusion-icu-warden` 是一个**确定性有限状态机（FSM）引擎** + **漏洞归因器** + **飞检证据包导出器**。它消费输血核对与 ICU 监护的脱敏事件流，**显式规约**合法事件顺序集，把"超前 / 缺失 / 错序 / 时间戳漂移 / 数据空白"等事件顺序漏洞在**录入瞬间**或**事后回放瞬间**被显式检出，归因到「**流程漏洞**」而非「人为错误」，并以时序图可视化 + 飞检证据包交付给输血科 / ICU 护士长 / 质控科 / 信息科。

### 核心差异化

- **核心路径不依赖 LLM**：FSM 引擎（Go）= 计算密集 + 表驱动 + 显式状态迁移 closure 表；LLM 仅在**临床翻译层**（Python 翻译层，offline mock 兜底）作为可插拔 adapter。
- **新闻机制落模块**：锚定 LangSec *Seventy Years of Parsing*「数据格式即安全边界」「输入格式错误可致业务逻辑失效」——输血核对 / ICU 监护的事件顺序错误 = 业务逻辑失效的临床版本（同构块：输入格式校验 → 业务逻辑映射 → 异常输出检测）。
- **3 类核心模块**（≥ 40% 任务数）：M2 FSM 引擎内核（≈35% 任务）+ M3 漏洞归因器（≈12% 任务）+ M4 红队样本注入器（≈8% 任务）。

## 干系人与触发场景

| 角色 | 触发时刻 | 关心问题 |
|------|----------|----------|
| **输血科** | 月度质控 / 飞检前 | 输血核对事件流是否有"配血未完成先发血 / 双人核对缺签"等顺序漏洞 |
| **ICU 护士长** | 周复盘 / 不良事件追溯 | ICU 监护事件流中"采样超前 / 报警缺失"是否能在事后被结构化检出 |
| **质控科** | 飞检材料准备 | 事件漏洞归因 + 留痕 + 证据包能否 5 分钟内导出 |
| **信息科** | 规则版本迭代 | FSM 规则 JSON 是否支持热加载、省份版本可插拔、可灰度 |

- **事中**：HIS/CIS 输血模块发出事件时，FSM 引擎在事件 logger 下游实时消费，顺序违规立即标红并写入拦截记录（旁路消费，**不反向**写入 HIS）。
- **事后**：质控员 / 输血科拉取昨日 / 上周事件流 CSV/JSONL，跑 `fsm-warden replay --domain transfusion|icu`，输出漏洞归因表 + 时序图 HTML + 飞检证据包 JSON-LD。

## 最小数据契约（脱敏占位）

```json
// 输血事件（transfusion）
{
  "patient_placeholder": "<P-EXAMPLE-001>",
  "abo": "A", "rh": "+",
  "lot_id": "<EXAMPLE_LOT>",
  "event_type": "precheck|blood_issued|transfusion_start|double_sign|transfusion_end",
  "timestamp": "2026-07-01T08:30:00+08:00",
  "operator_id_placeholder": "<OP-001>",
  "device_id_placeholder": "<DEV-001>"
}

// ICU 事件（icu）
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

## 核心模块

| 模块 | 子模块 / 职责 | 栈 |
|------|---------------|------|
| **M1 事件流归一化** | schema 适配器（多厂商字段命名归一）+ JSONL 流式 decoder + 热加载 | Go |
| **M2 FSM 引擎内核** | 输血 + ICU 双域 + 嵌套子 FSM（双人核对 / alert 升级）+ 跨域切换 + 非法顺序显式拒绝 + 时间戳漂移 + 数据空白 | Go（核心） |
| **M3 漏洞归因器** | 5 类漏洞分类（premature / missing / out_of_order / timestamp_drift / data_blank）+ 严重度 0-3 + 归因链生成 | Go |
| **M4 红队样本注入器** | 自动生成 3-5 类漏洞样本 + 复合注入 + baseline benchmark | Go + Python |
| **M5 时序图可视化** | React Flow 时序图 + Mermaid 静态兜底 + 鼠标悬浮归因链 + 点击事件 violation 详情面板 | Node 20 + TS 5（主） + Mermaid（兜底） |
| **M6 飞检证据包导出** | JSON-LD + 时序图 PDF + SM3 哈希链 + ZIP | Go |
| **M7 规则热加载** | fsnotify + 省份版本可插拔 + WORM journal | Go |
| **M8 临床翻译层** | FSM → 三句话骨架 + 可读性自评 + offline mock 兜底 | Python 3.11 |
| **M9 CLI 入口** | `fsm-warden replay / inject / evidence / rules` + 一键 `make demo` | Go + Makefile |

## 依赖说明

- **Go 1.22+**：核心 FSM 引擎、CLI、规则加载、JSON-LD、SM3 哈希链
- **Node 20+ / TypeScript 5+**：时序图可视化（Vite + React Flow）
- **Python 3.11+**（**可选**，offline mock 模式无需安装任何依赖）：临床翻译层 LLM adapter
- **Make**：一键 demo 串接（`make demo` / `make test` / `make e2e` / `make build`）
- **Chromium**（**可选**，仅截图用）：`docs/screenshot-timeline.png`

### 关键三方库

| 库 | 用途 | 是否必需 |
|----|------|----------|
| `github.com/spf13/cobra` | CLI 子命令路由 | 是 |
| `github.com/tjfoc/gmsm` | SM3 哈希链 | 是 |
| `github.com/piprate/jsonld` | JSON-LD 1.1 序列化 | 是 |
| `github.com/signintech/gopdf` | 时序图 PDF 渲染 | 是 |
| `github.com/fsnotify/fsnotify` | 规则热加载 | 是 |
| `react-flow` / `mermaid` | 时序图可视化 | 是 |
| `pydantic` / `jinja2` | Python 翻译层 | 仅 LLM 模式 |

## 演示闭环（5 分钟）

```bash
# 1. 安装依赖
make install

# 2. 生成脱敏样本（注入 3 类漏洞）
make seed

# 3. 跑输血事件流回放 + 漏洞归因 + 时序图
make replay

# 4. 生成 M5 时序图（dist/timeline.json + dist/timeline.html + web/dist/ 同步）
make render

# 5. 导出飞检证据包
make evidence

# 6. 验证（grep 漏洞数与 spec MVP 一致）
make verify
```

或一条命令 `make demo` 串接 install + seed + replay + render + evidence + verify。

### M5 时序图（Mermaid 兜底 + React Flow SPA）

```bash
# 生成时序图产物（4 个文件）
make render
# 或：
./fsm-warden render --in samples/transfusion.normal.jsonl --domain transfusion \
    --rules rules/transfusion.default.json

# 启动 React Flow SPA（开发模式，Vite + HMR）
cd web && npm run dev
# 浏览器打开 http://localhost:5173/

# 或静态构建（无需 Node runtime）
cd web && npm run build && npm run preview
# 浏览器打开 http://localhost:5173/

# 离线查看 Mermaid sequence diagram fallback（不依赖 Node / 任何服务）
open dist/timeline.html
```

`dist/timeline.json` 是 React Flow SPA 的入口数据（HTTP fetch），同时也是 spec.md MVP 验收故事 4「时序图可视化」的事实产物。`dist/timeline.html` 是 Mermaid sequence-diagram 兜底（不依赖 Node / 网络，可在飞检现场邮件发送后打开）。

## 项目结构

```
fsm-transfusion-icu-warden/
├── README.md                ← 本文件
├── qrcode.jpg               ← 公众号二维码
├── .gitignore
├── Makefile                 ← make demo / make test / make e2e / make build
├── rules/                   ← FSM 规则 JSON（含 schema_adapter/）
├── samples/                 ← 脱敏事件流样本（normal + violations）
├── engine/                  ← Go 引擎（M1-M7, M9）
│   ├── cmd/fsm-warden/      ← CLI 入口
│   └── internal/            ← {ingest, fsm, violation, inject, evidence, rules, render}
├── web/                     ← Node 可视化层（M5）
├── llm/                     ← Python 翻译层（M8）
├── benchmark/               ← 与 baseline 对比 + 跑分报告
├── e2e/                     ← 端到端 shell 脚本
├── dist/                    ← Vite 构建产物 + demo 截图
├── docs/                    ← README 引用截图
└── tests/                   ← 跨栈 fixture 与单元测试
```

## 反拟真纪律

- 不写真实住院号 / 患者姓名 / 真实批号 / 真实效期；统一占位 `<P-EXAMPLE-001>` / `<EXAMPLE_LOT>` / `<OP-001>` / `<DEV-001>`。
- 不写诊断建议；M8 翻译层仅"事件顺序 + 漏洞归因"，不进入临床决策。
- 不反向写入 HIS / CIS / 输血信息系统 / ICU 监护；旁路消费 + 留痕 + 导出。

## 不做（避免空耗）

- 不做实时阈值报警（迈瑞 / Philips 中央监护站已有）——本项目专注**事后回放 + 漏洞归因**。
- 不做血型匹配 / 配血决策（Haemonetics / Terumo 已有）。
- 不做患者档案 / 用药全流程（HIS / LIS 已有）。
- 不重写 FSM 引擎外壳（`looplab/fsm` / `stateless` 已成熟）——本项目只构建"事件 → 状态"映射层与临床规则语义。

## 验收故事

完整 MVP 验收故事见 `spec.md`（事中拦截 / ICU 旁路 / 红队注入 / 时序图 / 飞检证据包 / 规则热加载 / 省份版本可插拔 共 7 条）。

## 时序图演示

`make demo` 会用注入样本（`samples/injected.jsonl`，849 事件 / 402 漏洞）生成静态时序图 `dist/timeline.html`（不依赖 Node，可离线/飞检现场打开）。下图为该页的 headless 截图：漏洞事件以粉色 `rect` 区块高亮，页首汇总各类漏洞计数与严重度（`s2 premature ×50` / `s2 out_of_order ×50` / `s3 missing ×302`），图底 Note 给出中文可读的归因链。事件量较大时，静态图仅绘制漏洞优先的前 60 条（完整计数以页首汇总与 `dist/timeline.json` 为准，交互式全量视图见 React Flow SPA `web/`）。

![时序图](docs/screenshot-timeline.png)

复现命令：

```bash
make render                                       # 生成 dist/timeline.{json,html}
# 方式 A：用 web/screenshot.py 脚本（playwright 优先，Chrome headless 兜底）
cd web && python3 screenshot.py --viewport 1400x2400 \
    --out ../docs/screenshot-timeline.png
python3 screenshot_test.py                        # 验收：size > 10KB & 尺寸 ≥ 1280×720
# 方式 B：直接 Google Chrome headless（无 Python 依赖）
"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
  --headless=new --disable-gpu --window-size=1400,2400 --virtual-time-budget=7000 \
  --screenshot="$PWD/docs/screenshot-timeline.png" "file://$PWD/dist/timeline.html"
```

`playwright.config.ts`（项目根）为 Node `@playwright/test` 预留 e2e 截图入口（viewport 1280×720 / headless / 截图输出 `docs/`），与 `web/screenshot.py` 共用同一份截图契约。当前 round 默认走 Python 脚本路径以避免拉取 Playwright Node 浏览器二进制。

## 基准跑分

M4 红队 benchmark 在 **3 类漏洞 × 50 条 = 150 个脱敏样本**（seed
`20260708`）上跑 FSM 引擎与「护士长人工复核」baseline（同批事件同
ground truth）。**spec.md MVP 验收故事 3 要求 `FSM_recall ≥ 0.9`，
实测 `FSM_recall = 1.0000` 通过**。详细方法学、TL;DR 柱状图与文件索
引见 [`benchmark/README.md`](benchmark/README.md)；本节给出门面数字
与可复现命令。

### 关键数字

| Detector                | Precision | Recall   | F1       | time (ms) |
|-------------------------|----------:|---------:|---------:|----------:|
| **FSM 引擎**（Go CLI）  | **1.0000** | **1.0000** | **1.0000** |   9.67 |
| Baseline（护士长人工）  |   0.7306  |   0.9400  |   0.8222  |   1.39    |

**0.18 F1 差距**（FSM 1.00 vs baseline 0.82）= M4 工作交付的 ROI：
FSM 把"疲劳人工复核"的高误报-低精度的尾部分布，替换为 0 误报 /
100% 召回的确定性归一。

### 可视化（自动生成）

![FSM vs baseline](benchmark/fsm_vs_baseline.svg)

> 上图由 [`benchmark/report.py`](benchmark/report.py) 从
> `benchmark/fsm_vs_baseline.json` 自动生成（matplotlib Agg
> backend，offline，no JavaScript）。Markdown 备份见
> [`benchmark/fsm_vs_baseline_report.md`](benchmark/fsm_vs_baseline_report.md)。

### 可复现命令

```bash
# 一键跑通（推荐）
make bench

# 或分四步（debug / 自定义）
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

固化注入样本（**3 类 × 50 条 = 150 条**，sample_id ↔ encounter_id
配对可复现）位于
[`samples/transfusion.injected.jsonl`](samples/transfusion.injected.jsonl)
与其 plan 同伴
`samples/transfusion.injected.jsonl.plans.json`，可与计划跑分（PGY /
飞检准备）直接复用。

> benchmark runner 在 `FSM_recall < 0.9` 时 **exit code 2**（CI
> 友好），详见 `benchmark/README.md` §3 与
> `benchmark/benchmark_test.py` 的 acceptance gate。

## 严重度分级

FSM 漏洞归因器为 **5 类漏洞** 提供 **0–3 四级严重度**。前端 React Flow、JSON-LD evidence、飞检证据包、benchmark 报告统一消费这一张表，**M3 模块即单一事实源**（`engine/internal/violation/severity.go`）。

### 默认分级表

| Kind（英文）       | Kind（中文） | Severity 默认 | 设计依据 |
|-------------------|-------------|-------------|----------|
| `premature`       | 超前        | **2** (important) | 流程缺口，审计可查 |
| `out_of_order`    | 错序        | **2** (important) | 流程缺口，审计可查 |
| `missing`         | 缺失        | **3** (flying)     | **飞检重点**——最常被点名的项 |
| `timestamp_drift` | 时间漂移    | **1** (notice)     | 时钟噪声，需曝光但不警报 |
| `data_blank`      | 数据空白    | **1** (notice)     | 数据质量，非流程缺口本身 |
| `unknown_event`   | 未识别事件  | **0** (hint)       | 厂商字段改名等运营提示 |

> **0 = hint** 仅为运营提示；**1 = notice** 关注但无需立即响应；**2 = important** 流程缺口，审计留痕；**3 = flying** 飞检重点。

### 规则 JSON 覆盖示例

`rules/<domain>.default.json` 顶层可声明 `severity_overrides`（task #20+ 引入）或老式 `severity` map，按 `kind → 0..3` 覆盖默认表。**`severity_overrides` 优先**，便于地方医院在 v1.1 升级中分阶段迁移：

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

上例把 `missing` 从飞检重点 3 降为 important 2（**仅当广东省规则同意不视为飞检重点时**才这么改），把 `data_blank` 从 1 提到 2。`timestamp_drift` 在两层都写 1，效果相同。`premature` / `out_of_order` 没在 `severity_overrides` 中声明，沿用 `severity` 内的 2，最终也回退到默认表 2。

### 边界保护

- **超界值裁剪**：规则作者手写 `"missing": 4` 或 `"data_blank": -1` 时，引擎在 `OverrideFromRules` 解码时**裁剪到 0..3**，避免 React Flow 图例配色与实际严重度脱钩。
- **未知 kind 静默丢弃**：`"rate_limit": 2` 这种引擎尚未识别的 kind 不会破坏加载；同文件中的已知 kind 仍生效。
- **空文件回退**：`severity_overrides` / `severity` 都缺失时，`ResolveSeverity` 回退到默认表；**绝不为零**（不会把"无规则"误判为 hint）。
- **JSON 解析失败**：仍返回 error（不静默吞），调用方可写日志后回退默认；不破坏飞检留痕。

### 代码入口

- 默认表：`engine/internal/violation/severity.go` → `DefaultSeverity(k Kind) Severity`
- 解析 + 覆盖：`OverrideFromRules(rulesJSON []byte) (OverrideMap, error)`
- 解析入口：`ResolveSeverity(k Kind, overrides OverrideMap) Severity`（覆盖优先、缺则默认）
- 单元测试：`engine/internal/violation/severity_test.go`（5 类 × 1 样 + 边界 6 项 + 真实规则文件 e2e）

## License

MIT

---

## 关注我们

欢迎扫码关注公众号，获取项目更新与交流加群：

![关注我们](qrcode.jpg)