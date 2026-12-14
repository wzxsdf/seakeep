# facts.md · 已核实的协议事实

> 规则（AGENTS.md）：核实了一个协议事实就写进来，带**日期与来源**。
> 易变或本次未能取证的问题先登记在「待复核清单」，动到相关代码前必须复核，
> 并把结论升级为「事实」。

## 事实

| 日期 | 事实 | 来源 |
| 2026-12-14 | 真实 Claude Code（GLM/BigModel 上游）经网关时**发送** `x-claude-code-session-id`（UUID 格式）、**不发送** `x-client-request-id` 与 `x-claude-code-prompt-id`（OTel 未开启，无 `traceparent`）；请求路径 `/v1/messages?beta=true`，流式响应 `text/event-stream; charset=utf-8` 原样透传 | T1.8 录制取证（testdata/golden 同源录制，7 请求） |
| 2026-12-14 | 智谱 BigModel 的 Anthropic 兼容端点在 403 时返回**非标准信封** `{"error":{"type":"forbidden","message":"…"}}`（无 Anthropic 的 `{"type":"error","error":{…}}` 外层）——C7「错误体原样透传」正是为这类上游差异设计，网关不包壳 | T1.8 录制取证（golden `bigmodel-403-forbidden-20261214.json`） |

| - | - | --- |
| 2026-12-08 | 网关兼容性契约 C1–C14 全部条目（[01 §3](01-设计构想.md#3-规范性依据网关兼容性契约)） | code.claude.com《LLM gateway compatibility guide》 |
| 2026-12-08 | Anthropic 协议事实（[01 §5](01-设计构想.md#5-核心抽象统一事件模型)：流事件序列、delta 类型、usage 结构、错误分类、SDK v2 行为） | anthropic-sdk-go v2 源码（commit 2026-12-07） |
| 2026-12-08 | 客户端看门狗数值（[01 §6.3](01-设计构想.md)）与客户端重试参数（[01 §6.4](01-设计构想.md)） | 同上指南 + Claude Code 文档 |
| 2026-12-08 | 关联键与 `CLAUDE_CODE_PROPAGATE_TRACEPARENT`（[01 §8.2](01-设计构想.md)） | 同上 |
| 2026-12-08 | 竞品 star 数与许可证（[01 §2](01-设计构想.md)、[04](04-参考资料索引.md)） | GitHub API |
| 2026-12-09 | Go 最新稳定版 **1.27.5**（[02 §1](02-实施计划.md#1-前提假设) 原写 1.27.4，已更正；安装包 SHA256 已对照官方清单校验） | go.dev / golang.google.cn `/dl/?mode=json` |
| 2026-12-09 | WHATWG event stream 解析算法要点（T1.1 的 `internal/sse` 按此实现）：行终结符为 LF、CRLF（算一个）或孤立 CR；`:` 开头为注释行；字段按第一个 `:` 切分，值只剥**一个**前导空格；空行触发分发，且**先**把 id 缓冲提交为 last event ID **再**判 data 为空——只有 `event:` 没有 `data:` 的帧被抑制，但其 id 对后续事件生效；每个 `data:` 行追加值 + `\n`，分发时去掉末尾一个 `\n`（所以 `data:\n\n` 产生 data 为空串的事件）；`id` 值含 NUL 则整行忽略、空值重置；`event`/`id` 后者覆盖前者；EOF 时只丢弃未终结的 pending 数据，已终结的行照常处理；流开头剥至多一个 UTF-8 BOM | WHATWG HTML Standard §server-sent-events（parsing-an-event-stream、dispatchMessage 两节原文） |
| 2026-12-09 | SDK v2（v2.19.0）对 `ping` 的处理：通用流包装层 `ssestream.Stream[T].Next()` 在事件分发处**显式丢弃**——`case "ping": continue`（空事件名同样跳过；流内 `error` 事件转成 API 错误并**终止流迭代**）。联合类型 `MessageStreamEventUnion.AsAny()` 的 switch 只列六种类型，`ping` 会落到返回 nil——但这不是实际消费路径：ping 在更早的通用层已被跳过，消费方永远见不到它。含义：客户端（Claude Code 经 SDK）对 ping 完全无感；网关侧归一化把它记为独立保活事件（可统计），转发字节原样（T1.2 `internal/protocol/anthropic` 的 `StreamPing` 与此对齐） | anthropic-sdk-go v2 源码 `packages/ssestream/ssestream.go`（`Stream.Next` 事件分发）与 `message.go`（`MessageStreamEventUnion`），本地模块缓存 v2.19.0 |

完整依据见 [04-参考资料索引](04-参考资料索引.md)。

## 待复核清单（来自 [01 §16](01-设计构想.md#16-事实基线与待复核清单)，动代码前先复核）

1. ~~经自定义 base URL 时，Claude Code 是否发送 `x-client-request-id`；会话头与 OTel `session.id` 是否同值~~ **第一半已核实（2026-12-14，T1.8 录制取证）**：`x-client-request-id` 与 `x-claude-code-prompt-id` **不发送**，`x-claude-code-session-id` 发送（UUID）；**第二半（与 OTel `session.id`/`prompt.id` 同值比对）挂 T2.x**——需 OTel 侧数据，本任务环境未开启 OTel（无 `traceparent`）。取证方法：`seakeep serve --record-content` 录制真实会话，查录制行白名单头字段。
2. ~~SDK v2 对 `ping` 事件的解码处理方式（联合类型里没有 ping）。~~ ✅ 已核实（2026-12-09，见上表；结论：通用流包装层显式丢弃，联合类型本就不含它）。
3. 上游 TPM 的计数口径（哪些 token 计入）。→ T3.6，查官方限流文档。
4. 各家 `cache_control` 断点数量上限、最小可缓存前缀、价格倍率。→ T2.5，查官方文档，做成可配置表而非硬编码。
5. OpenAI Chat Completions 流式响应是否需要 `stream_options.include_usage` 才带 usage。→ 做 OpenAI 适配层时。
6. Codex、Gemini CLI 的 OTel 配置入口（本次其文档不可达）。→ M4。
7. LiteLLM 价格 JSON 的许可条款（GitHub 显示 NOASSERTION）。→ 未核实前不随二进制分发，只支持用户本地导入。
8. MCP Go SDK Streamable HTTP handler 的确切 API。→ T5.5。
9. 国内模型的 Anthropic 兼容端点在事件序列、usage、ping、`count_tokens` 上的实际差异。→ `check --direct` 的实测结果本身就是产出。
10. 真实 Claude Code 能否以 `seakeep mock` 为上游正常运行。这是「真实客户端 + 假上游」零 token 成本端到端实验的前提。→ T3.11 的 E4 之前验证。
