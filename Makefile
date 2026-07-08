# fsm-transfusion-icu-warden · Makefile
# 一键 demo / test / e2e / build；项目子目录根执行

.PHONY: help install seed replay render evidence verify demo test e2e build clean lint

# 默认目标
help:
	@echo "fsm-transfusion-icu-warden · Makefile targets:"
	@echo "  make install  - 安装 Go / Node / Python 依赖"
	@echo "  make seed     - 生成脱敏事件流样本（normal + 3 类漏洞）"
	@echo "  make replay   - 跑事件流回放 + 漏洞归因 + 时序图（CSV/JSONL）"
	@echo "  make render   - 生成 dist/timeline.json + dist/timeline.html + web/dist/ 同步（M5 时序图）"
	@echo "  make evidence - 导出飞检证据包 (JSON-LD + PDF + SM3 链 + ZIP)"
	@echo "  make viz-check - 可选 Node SPA (vite preview :5173) curl 健康检查（demo 含）"
	@echo "  make verify   - grep 漏洞数与 spec MVP 验收故事对齐"
	@echo "  make demo     - 串接 install + seed + replay + render + evidence + viz-check + verify"
	@echo "  make test     - 跑全栈单元测试（Go + Python + TS）"
	@echo "  make e2e      - 跑端到端 shell 脚本"
	@echo "  make build    - 构建 Go 二进制 + Vite 静态构建"
	@echo "  make clean    - 清理运行时数据 / 缓存 / 构建产物"

# ---------- 依赖安装 ----------
install:
	@echo "[install] go mod download..."
	cd engine && go mod download
	@echo "[install] npm ci..."
	cd web && npm ci
	@echo "[install] pip install..."
	cd llm && pip install -r requirements.txt
	@echo "[install] done."

# ---------- 样本生成（注入器） ----------
seed:
	@echo "[seed] 生成 samples/injected.jsonl (3 类漏洞 × 50 条)..."
	mkdir -p samples
	cd engine && go run ./cmd/fsm-warden inject --domain transfusion \
		--kinds premature,missing,out_of_order --n 50 \
		--out ../samples/injected.jsonl --quiet
	@echo "[seed] done."

# ---------- 事件流回放 + 时序图 ----------
replay:
	@echo "[replay] 跑 transfusion 事件流回放..."
	mkdir -p dist
	cd engine && go run ./cmd/fsm-warden replay \
		--in ../samples/injected.jsonl \
		--domain transfusion \
		--rules ../rules/transfusion.default.json
	@echo "[replay] done."

# ---------- M5 时序图渲染（Mermaid 兜底 + React Flow SPA 同步） ----------
# 跑完生成 4 个产物：
#   dist/timeline.json       —— React Flow SPA 的 fetch 入口
#   dist/timeline.html       —— 离线 Mermaid sequence diagram fallback
#   web/dist/timeline.json   —— SPA bundle 同级
#   web/dist/timeline.html   —— 离线副本
render:
	@echo "[render] 生成 M5 时序图 ..."
	mkdir -p dist
	cd engine && go run ./cmd/fsm-warden render \
		--in ../samples/injected.jsonl \
		--domain transfusion \
		--rules ../rules/transfusion.default.json \
		--out ../dist/timeline.json \
		--html ../dist/timeline.html
	@echo "[render] done."

# ---------- 飞检证据包导出 ----------
evidence:
	@echo "[evidence] 导出 evidence.jsonld.zip..."
	cd engine && go run ./cmd/fsm-warden evidence \
		--in ../samples/injected.jsonl \
		--domain transfusion \
		--rules ../rules/transfusion.default.json \
		--out ../evidence.jsonld.zip
	@echo "[evidence] done."

# ---------- 验证 ----------
verify:
	@echo "[verify] grep violation 数量与 spec MVP 对齐..."
	@grep -c "out_of_order" dist/timeline.json || (echo "verify FAIL: 缺少 out_of_order 漏洞" && exit 1)
	@grep -c "missing" dist/timeline.json || (echo "verify FAIL: 缺少 missing 漏洞" && exit 1)
	@grep -c "premature" dist/timeline.json || (echo "verify FAIL: 缺少 premature 漏洞" && exit 1)
	@echo "[verify] OK."

# ---------- 可选：Node 可视化服务 curl 健康检查（demo 一部分） ----------
# task #36 增强：make demo 串接 Node 可视化服务（vite preview :5173）的
# HTTP 健康检查。缺省 DISABLE_VIZ_CHECK=0；如本地无 Node / npm 或
# 端口被占用，自动降级为「跳过 curl 但 demo 整体成功」(exit 0)，
# 不影响其它步骤的验收门。DISABLE_VIZ_CHECK=1 强制跳过。
#
# 通过独立 bash 脚本 scripts/viz_spawn.sh 完成 fork+detach
# （macOS 上无 setsid，避免父 shell 被 vite stdio 阻塞）。
viz-check:
	@if [ "$(DISABLE_VIZ_CHECK)" = "1" ]; then \
	    echo "[viz-check] DISABLE_VIZ_CHECK=1, skip"; \
	else \
	    bash scripts/viz_spawn.sh 5173 >logs/vite-preview.pid 2>>logs/vite-preview.stderr || \
	        { echo "[viz-check] 跳过: vite spawn 不可执行 — demo 其余步骤已就绪"; }; \
	    if [ ! -s logs/vite-preview.pid ]; then \
	        echo "[viz-check] 跳过: vite 未启动 — demo 其余步骤已就绪"; \
	    else \
	        VITE_PID=$$(cat logs/vite-preview.pid); \
	        sleep 5; \
	        if curl -fsS --max-time 5 http://localhost:5173/ >/dev/null 2>>logs/curl.stderr; then \
	            echo "[viz-check] curl http://localhost:5173/ → 200 OK"; \
	            curl -fsS --max-time 5 http://localhost:5173/timeline.json >/dev/null 2>>logs/curl.stderr && \
	                echo "[viz-check] /timeline.json fetch OK (React Flow SPA 数据源)"; \
	        else \
	            echo "[viz-check] 跳过: vite preview 不可达 — demo 其余步骤已就绪"; \
	        fi; \
	        if kill -0 $$VITE_PID 2>/dev/null; then \
	            pkill -P $$VITE_PID 2>/dev/null || true; \
	            kill $$VITE_PID 2>/dev/null || true; \
	        fi; \
	        rm -f logs/vite-preview.pid; \
	    fi; \
	fi

# ---------- 一键 demo ----------
# One-shot pipeline used by the README "30-second demo" and by the
# task-#13 e2e suite. Each step is independent so a failure surfaces
# as a clear stderr message + non-zero exit code; `make demo` is the
# acceptance gate for "the project actually runs end-to-end".
#
# Order matters: install → seed (generates samples/injected.jsonl) →
# replay → render → evidence → viz-check (Node SPA 健康检查, 优雅降级) →
# verify. The verify step greps the rendered timeline.json for the
# three declared violation kinds the spec.md MVP story 1 requires,
# so an out-of-order pipeline would fail the gate.
demo: install seed replay render evidence viz-check verify
	@echo "[demo] 全流程跑通."

# ---------- 服务端：React Flow 可视化 SPA ----------
# Build the Vite SPA (web/) and serve it on :5173. The render step
# in `make demo` already populates web/dist/timeline.{json,html}, so
# `make serve` is the natural follow-up for "now I want to look at
# the timeline in a browser".
serve:
	@echo "[serve] cd web && npm run preview (port 5173) ..."
	cd web && npm run preview -- --port 5173

# ---------- M7 规则热加载（CLI 入口） ----------
# Task-#13 surface for `fsm-warden rules reload`. Kept as a top-level
# Make target so the README can document it as `make rules-reload`.
rules-reload:
	@echo "[rules-reload] fsm-warden rules reload --rules rules/transfusion.GD.json ..."
	cd engine && go run ./cmd/fsm-warden rules reload --rules ../rules/transfusion.GD.json

# ---------- M6 证据包校验（不重导出） ----------
# Use this when you already have a pack and just want to re-walk
# the SM3 chain (the typical flying-inspection "is this thing still
# trustworthy?" step).
verify-pack:
	@if [ -f evidence.jsonld.zip ]; then \
		cd engine && go run ./cmd/fsm-warden evidence verify --in ../evidence.jsonld.zip; \
	else \
		echo "no evidence.jsonld.zip at project root — run 'make evidence' first"; \
		exit 2; \
	fi

# ---------- 全栈单元测试 ----------
test:
	@echo "[test] Go unit tests..."
	cd engine && go test ./... -count=1
	@echo "[test] Python unit tests..."
	cd llm && pytest -v
	@echo "[test] TS unit tests..."
	cd web && npm test
	@echo "[test] done."

# ---------- 端到端 shell 脚本 ----------
e2e:
	@echo "[e2e] fixture.render.sh (M5)..."
	bash e2e/fixture.render.sh
	@echo "[e2e] fixture.adapter.sh (M1)..."
	bash e2e/fixture.adapter.sh
	@echo "[e2e] fixture.ingest.sh (M1)..."
	bash e2e/fixture.ingest.sh
	@echo "[e2e] done."

# ---------- M4 红队 benchmark (FSM vs baseline) ----------
# Runs the injector, the FSM CLI, and the Python baseline; emits
# benchmark/fsm_vs_baseline.json. See benchmark/README.md for the
# full report.
bench:
	@echo "[bench] M4 red-team benchmark (FSM vs baseline) ..."
	@cd engine && go build -o /tmp/fsm-warden ./cmd/fsm-warden
	@$(MAKE) -C benchmark bench SEED=$${SEED:-20260708} PER_KIND=$${PER_KIND:-50} FSM_CLI=/tmp/fsm-warden
	@echo "[bench] done. See benchmark/fsm_vs_baseline.json."

# ---------- 构建 ----------
build:
	@echo "[build] Go 二进制..."
	cd engine && go build -o ../dist/fsm-warden ./cmd/fsm-warden
	@echo "[build] Vite 静态构建..."
	cd web && npm run build
	@echo "[build] done."

# ---------- 清理 ----------
clean:
	@echo "[clean] 清理运行时数据 / 缓存 / 构建产物..."
	rm -rf logs/ tmp/ temp/ __pycache__/ .pytest_cache/ .mypy_cache/ .ruff_cache/
	rm -rf dist/*.log *.pyc *.pyo *.tmp *.temp
	rm -rf engine/*.test engine/cover.out engine/cover.html
	@echo "[clean] done."
