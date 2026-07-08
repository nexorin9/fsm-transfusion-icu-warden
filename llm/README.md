# fsm-warden 临床翻译层（persona_lib）

把 Go FSM 引擎产出的 **violation 归因** 翻译为 **三句话中文沟通稿**，
供输血科 / ICU 护士长直接复制到值班群或病案首页附注。

## 模块组成

| 文件 | 角色 |
|------|------|
| `persona.py` | 5 类漏洞 × 3 句话模板骨架 + 受控 prompt 构造 + 同义改写 + 关键词保留校验 |
| `schema.py` | pydantic 数据契约 `ViolationRecord`（与 Go `violation.Violation` 字段对齐） |
| `adapters.py` | `MockAdapter`（offline 默认）/ `OllamaAdapter`（本地 7B）/ `APIAdapter`（OpenAI-compatible） |
| `readability.py` | 中文段落可读性自评（句长 / 标点密度 / 术语密度，三维 1-5 分） |
| `persona_test.py` | 5 类 × 3 条 = 15 条脱敏 fixture；MockAdapter 端到端 + 可读性 + 降级路径 |
| `pyproject.toml` | 项目元数据 + 依赖（pydantic / jinja2 / requests） |
| `requirements.txt` | 运行期依赖清单（pip install -r） |

## 三句话定长结构

每条违规的沟通稿固定为：

1. **事实句** —— 什么事件、什么患者、什么位置
2. **归因句** —— attribution_chain 的关键词嵌入
3. **建议句** —— 角色 + 行动 + 不含新增事实

## 受控 prompt（防事实丢失）

`build_controlled_prompt(record)` 强制 5 条硬约束：

1. 只改语气与同义替换，禁止新增 / 删减 / 改变事实
2. 保留原始归因链中所有关键词
3. 严格三句话结构，中文句号「。」结尾
4. 不输出英文、Markdown、表情或代码块
5. 不使用法律 / 医学诊断 / 刑侦隐喻

`assert_keywords_preserved(record, llm_output)` 在出口端校验，缺关键词
则降级为 MockAdapter 输出 + 写入 evidence `degrade_reason`。

## 快速上手

```python
from persona_lib import (
    ViolationRecord, MockAdapter,
    render_skeleton, build_controlled_prompt,
)

# 1. 从 Go 引擎 JSON-LD / dist/timeline.json 解析
record = ViolationRecord.model_validate_json(go_engine_line)

# 2. 离线默认（offline mock）
adapter = MockAdapter()
text = adapter.rewrite(
    render_skeleton(record),
    build_controlled_prompt(record),
    record,
).text
print(text)
```

## Adapter 三档切换

| 环境变量 | 行为 |
|----------|------|
| `FSM_WARDEN_LLM_BACKEND=mock` | 强制走 MockAdapter（默认） |
| `FSM_WARDEN_LLM_BACKEND=ollama` + `FSM_WARDEN_OLLAMA_URL` / `FSM_WARDEN_OLLAMA_MODEL` | 走本地 Ollama |
| `FSM_WARDEN_LLM_BACKEND=api` + `FSM_WARDEN_API_BASE_URL` / `FSM_WARDEN_API_KEY` / `FSM_WARDEN_API_MODEL` | 走 OpenAI-compatible API |
| 仅设置 `FSM_WARDEN_API_KEY`（无显式 backend） | 自动选择 APIAdapter |

任意一档失败 → 自动降级为 MockAdapter + 写 `degrade_reason`（不抛错）。

## 安装与运行

```bash
cd fsm-transfusion-icu-warden/llm
pip install -r requirements.txt
pytest persona_test.py -v
```

## 验收门

- ✅ MockAdapter 模式三维度可读性均 ≥ 3，平均 ≥ 3
- ✅ 5 类 × 3 条 = 15 条 fixture 关键词保留
- ✅ Ollama / API 在离线/缺 key 时降级路径可验证
- ✅ 受控 prompt 包含 4 条硬约束关键词
