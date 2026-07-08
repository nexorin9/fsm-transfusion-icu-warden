#!/usr/bin/env bash
# e2e/fixture.render.sh — M5 时序图端到端验收
#
# 验证 fsm-warden render 子命令（任务 #9）能：
#   1. 从 samples/transfusion.normal.jsonl 读事件
#   2. 调用 FSM 引擎产出漏洞归因
#   3. 生成 dist/timeline.json（含完整 TimelineDocument）
#   4. 生成 dist/timeline.html（Mermaid sequence diagram fallback）
#   5. 同时复制到 web/dist/（供 React Flow SPA fetch）
#   6. 输出可在 web/dist/timeline.html 离线打开的 HTML
#
# 跑法：bash e2e/fixture.render.sh

set -eo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

FSMWARDEN_BIN="${FSMWARDEN_BIN:-./fsm-warden}"
if [ ! -x "$FSMWARDEN_BIN" ]; then
    # Auto-build via `go run` if no binary found — keeps the e2e
    # script runnable in fresh checkouts where `make build` has not
    # yet been invoked.
    echo "未找到 $FSMWARDEN_BIN；改用 go run ./cmd/fsm-warden (engine/)"
    FSMWARDEN_BIN="go_run_placeholder"
fi

echo "[1/6] 清理上轮产物 ..."
rm -f dist/timeline.json dist/timeline.html web/dist/timeline.json web/dist/timeline.html

echo "[2/6] fsm-warden render ..."
if [ "$FSMWARDEN_BIN" = "go_run_placeholder" ]; then
    (cd engine && go run ./cmd/fsm-warden render \
        --in ../samples/transfusion.normal.jsonl \
        --domain transfusion \
        --rules ../rules/transfusion.default.json \
        --out ../dist/timeline.json \
        --html ../dist/timeline.html)
else
    "$FSMWARDEN_BIN" render \
        --in samples/transfusion.normal.jsonl \
        --domain transfusion \
        --rules rules/transfusion.default.json \
        --out dist/timeline.json \
        --html dist/timeline.html
fi

echo "[3/6] 验证 dist/timeline.json 存在且合法 ..."
[ -f dist/timeline.json ] || { echo "FAIL: dist/timeline.json 不存在"; exit 1; }
SIZE=$(stat -f %z dist/timeline.json 2>/dev/null || stat -c %s dist/timeline.json)
[ "$SIZE" -gt 1024 ] || { echo "FAIL: dist/timeline.json 过小 ($SIZE bytes)"; exit 1; }

# JSON 必须含 TimelineDocument 顶层字段
for field in generated_at source rule_version province_id events violations; do
    grep -q "\"$field\"" dist/timeline.json || { echo "FAIL: 缺少字段 $field"; exit 1; }
done
EVENTS=$(grep -o '"line_no"' dist/timeline.json | wc -l | tr -d ' ')
VIOLATIONS=$(grep -o '"violation_kind"' dist/timeline.json | wc -l | tr -d ' ')
echo "    events=$EVENTS violations_tagged=$VIOLATIONS"

echo "[4/6] 验证 dist/timeline.html 存在 ..."
[ -f dist/timeline.html ] || { echo "FAIL: dist/timeline.html 不存在"; exit 1; }
HTML_SIZE=$(stat -f %z dist/timeline.html 2>/dev/null || stat -c %s dist/timeline.html)
[ "$HTML_SIZE" -gt 4096 ] || { echo "FAIL: dist/timeline.html 过小 ($HTML_SIZE bytes)"; exit 1; }
grep -q "sequenceDiagram" dist/timeline.html || { echo "FAIL: dist/timeline.html 不含 Mermaid sequenceDiagram"; exit 1; }
grep -q "classDef s0" dist/timeline.html || { echo "FAIL: 缺少 severity classDef"; exit 1; }
grep -q "classDef s3" dist/timeline.html || { echo "FAIL: 缺少 s3 (飞检) classDef"; exit 1; }
grep -q "mermaid" dist/timeline.html || { echo "FAIL: 缺少 mermaid 容器"; exit 1; }

echo "[5/6] 验证 web/dist/ 同步 ..."
[ -f web/dist/timeline.json ] || { echo "FAIL: web/dist/timeline.json 未生成"; exit 1; }
[ -f web/dist/timeline.html ] || { echo "FAIL: web/dist/timeline.html 未生成"; exit 1; }

echo "[6/6] 验证 React Flow SPA 构建产物 ..."
[ -f web/dist/index.html ] || { echo "FAIL: web/dist/index.html 不存在（请先 cd web && npm run build）"; exit 1; }
ASSETS=$(ls web/dist/assets/index-*.js 2>/dev/null | wc -l | tr -d ' ')
[ "$ASSETS" -ge 1 ] || { echo "FAIL: web/dist/assets/index-*.js 不存在"; exit 1; }
JS_SIZE=$(stat -f %z web/dist/assets/index-*.js 2>/dev/null || stat -c %s web/dist/assets/index-*.js)
[ "$JS_SIZE" -gt 102400 ] || { echo "FAIL: SPA bundle 过小 ($JS_SIZE bytes)"; exit 1; }

echo
echo "PASS · M5 时序图 e2e 验收通过"
echo "  dist/timeline.json     = $((SIZE / 1024)) KB"
echo "  dist/timeline.html     = $((HTML_SIZE / 1024)) KB"
echo "  web/dist/index.html    = $(stat -f %z web/dist/index.html 2>/dev/null || stat -c %s web/dist/index.html) bytes"
echo "  web/dist/assets/index-*.js = $((JS_SIZE / 1024)) KB"
echo "  events  = $EVENTS"
echo "  violations tagged on events = $VIOLATIONS"
echo
echo "启动 SPA: cd web && npm run preview"
echo "打开 dist/timeline.html 即可离线查看 Mermaid 兜底"