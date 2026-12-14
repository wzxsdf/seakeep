# testdata/golden/

金样本：从真实流量录制并脱敏的请求/流样本，作为解析器与转发逻辑的回归基线。

规则（AGENTS.md · T1.8）：

1. 首批样本在 T1.8 由真实 Claude Code 经网关录制产生；
2. 样本入库必须**人工批准**；`-update` 产生的 diff 必须出现在 PR 里；
3. 入库前必须通过脱敏与密钥扫描（`sk-ant-…`、`Bearer …`、私钥块、JWT、AWS access key）；
4. 每个样本附一行来源说明（什么客户端、什么场景、哪天录制）。

## 首批样本（T1.8，2026-12-14，人方批准后入库）

来源：真实 Claude Code（GLM 经智谱 BigModel Anthropic 兼容端点）经 `seakeep serve`
录制；提示词/身份字段已脱敏（占位符见文件内 `<REDACTED-*>`）；密钥经录制器 Redact
+ 人工扫描双保险（零命中）。

| 文件 | 内容 | 用途 |
| - | - | - |
| `glm53-docsum-short-20261214.sse` | 完整流式响应（33 事件：1 ping、1 文本块、message_stop） | 解析器/装配器回归基线 |
| `glm53-docsum-long-20261214.sse` | 完整流式响应（303 事件：2 内容块 295 delta、ping、message_stop） | 同上，长流形态 |
| `bigmodel-403-forbidden-20261214.json` | BigModel 403 错误体（非标准 Anthropic 信封，无 `type` 外层） | C7 上游错误透传的现实参照 |
| `claude-code-request-skeleton-20261214.json` | 真实请求体骨架（77 KB：system 提示词 + tools 全集 + 脱敏后的用户消息/身份字段） | C5/C8/C9/C12/C13 请求形态基线 |
