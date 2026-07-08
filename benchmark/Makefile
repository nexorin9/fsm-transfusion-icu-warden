# M4 benchmark convenience Makefile
# This Makefile is included from the project root Makefile (via
# `make bench`). It can also be run standalone:
#
#     make -C benchmark bench
#
# Targets:
#   bench   — full benchmark run, output to fsm_vs_baseline.json
#   unit    — run the Python unit tests
#   clean   — remove local benchmark fixtures
#
# Variables (override on the command line):
#   SEED         — benchmark random seed (default 20260708)
#   PER_KIND     — samples per kind (default 50)
#   FSM_CLI      — path to the fsm-warden binary (default /tmp/fsm-warden)
#   OUT          — output JSON path (default $(CURDIR)/fsm_vs_baseline.json)

SEED     ?= 20260708
PER_KIND ?= 50
FSM_CLI  ?= /tmp/fsm-warden
OUT      ?= $(CURDIR)/fsm_vs_baseline.json

IN       := /tmp/bench.in.jsonl
PLANS    := /tmp/bench.plans.json

.PHONY: bench unit clean

bench:
	@test -x "$(FSM_CLI)" || (echo "build the CLI first: go build -o $(FSM_CLI) ./cmd/fsm-warden (run from engine/)" && exit 1)
	@echo "[1/3] generating fixture (per_kind=$(PER_KIND), seed=$(SEED)) ..."
	@PROJECT_ROOT="$$(cd $(CURDIR)/.. && pwd)" && \
		cd "$$PROJECT_ROOT/engine" && \
		go run ./cmd/smoke-inject -out $(IN) -plans $(PLANS) -per-kind $(PER_KIND) -seed $(SEED) >/dev/null
	@echo "[2/3] running benchmark (fsm vs baseline) ..."
	@PROJECT_ROOT="$$(cd $(CURDIR)/.. && pwd)" && \
		cd "$$PROJECT_ROOT" && \
		python3 benchmark/run_benchmark.py \
			--in $(IN) --plans $(PLANS) --fsm-cli $(FSM_CLI) \
			--out $(OUT) --seed $(SEED)
	@echo "[3/3] done. See $(OUT) for the report."

unit:
	@PROJECT_ROOT="$$(cd $(CURDIR)/.. && pwd)" && cd "$$PROJECT_ROOT" && python3 benchmark/benchmark_test.py

clean:
	@rm -f $(IN) $(PLANS) $(OUT)
