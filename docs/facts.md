# facts.md · 已核实的协议事实

> 规则（AGENTS.md）：核实了一个协议事实就写进来，带**日期与来源**。
> 易变或本次未能取证的问题先登记在「待复核清单」，动到相关代码前必须复核，
> 并把结论升级为「事实」。

## 事实

| 日期 | 事实 | 来源 |
| 2026-12-14 | 真实 Claude Code（GLM/BigModel 上游）经网关时**发送** `x-claude-code-session-id`（UUID 格式）、**不发送** `x-client-request-id` 与 `x-claude-code-prompt-id`（OTel 未开启，无 `traceparent`）；请求路径 `/v1/messages?beta=true`，流式响应 `text/event-stream; charset=utf-8` 原样透传 | T1.8 录制取证（testdata/golden 同源录制，7 请求） |
| 2026-12-14 | 智谱 BigModel 的 Anthropic 兼容端点在 403 时返回**非标准信封** `{"error":{"type":"forbidden","message":"…"}}`（无 Anthropic 的 `{"type":"error","error":{…}}` 外层）——C7「错误体原样透传」正是为这类上游差异设计，网关不包壳 | T1.8 录制取证（golden `bigmodel-403-forbidden-20261214.json`） |
| 2026-12-20 | 智谱 BigModel 的 Anthropic 兼容端点（`glm-5.3`，流式）usage 的分布与官方不同：`message_start.usage` 为 `{"input_tokens": 0, "output_tokens": 0}`（输入不在首事件），真实用量到 `message_delta.usage` 才出现——`input_tokens`、`output_tokens`、`cache_read_input_tokens`，并带官方流事件没有的 `server_tool_use`、`service_tier` 字段；**没有** `cache_creation_input_tokens`，也没有 `cache_creation` 细分对象。事件序列 `message_start → ping → content_block_* … → message_delta → message_stop`（每流 1 个 ping）。含义：网关侧采集 usage 必须合并 `message_start` 与 `message_delta`（非零字段覆盖），且缓存写字段可能整体缺失（计价时按 0，不臆造）。非流式形态未取证 | T1.8 金样本复读（`testdata/golden/glm53-docsum-{short,long}-20261214.sse`，2 条真实流，人已批准入库） |
| 2026-12-20 | 真实 Claude Code 请求体的 `metadata` 除 `user_id` 外还带独立字段：`session_id`（UUID）、`account_uuid`（样本中为空串）、`device_id`（64 位十六进制）、`cc_entrypoint`（样本值 `sdk-cli`）。**仅 1 个会话的观察，非官方契约**；`user_id` 在样本里已被人工脱敏，其内嵌格式本仓库未取证 | T1.8 金样本复读（`testdata/golden/claude-code-request-skeleton-20261214.json`） |
| 2026-12-21 | Anthropic prompt caching 官方参数（T2.5b 配置表与 TTL 判定的依据）：`cache_control` 断点**每请求至多 4 个**（显式断点与顶层自动缓存共享额度，超限 400）；缓存前缀层级 `tools → system → messages`；**默认 TTL 5 分钟、可选 1 小时**（`cache_control.ttl`），**生命周期从写入/读取该条目的请求开始计时、命中即免费刷新**（生成响应的耗时也计入 TTL——「从响应结束算 5 分钟」是常见误读）；写价 **1.25×**（5m）/ **2×**（1h）基础输入价、读价标准 **0.1×**（逐模型例外：Fable/Mythos 5.1–5.2 = 0.025×、Opus/Sonnet 5.5 = 0.05×）；**最小可缓存长度逐模型不同（512–4096 tokens）**，低于下限**不报错、静默不缓存**（usage 两项缓存字段同时为 0 可作判据）；断点回看窗口 20 块。对 hint 判定的含义：网关只见收尾时刻间隔——它超 TTL 是「真过期」的充分不必要条件（不误报、可能漏报） | [官方 Prompt caching 文档](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)（当日取证） |

| - | - | --- |
| 2026-12-08 | 网关兼容性契约 C1–C14 全部条目（[01 §3](01-设计构想.md#3-规范性依据网关兼容性契约)） | code.claude.com《LLM gateway compatibility guide》 |
| 2026-12-08 | Anthropic 协议事实（[01 §5](01-设计构想.md#5-核心抽象统一事件模型)：流事件序列、delta 类型、usage 结构、错误分类、SDK v2 行为） | anthropic-sdk-go v2 源码（commit 2026-12-07） |
| 2026-12-08 | 客户端看门狗数值（[01 §6.3](01-设计构想.md)）与客户端重试参数（[01 §6.4](01-设计构想.md)） | 同上指南 + Claude Code 文档 |
| 2026-12-08 | 关联键与 `CLAUDE_CODE_PROPAGATE_TRACEPARENT`（[01 §8.2](01-设计构想.md)） | 同上 |
| 2026-12-08 | 竞品 star 数与许可证（[01 §2](01-设计构想.md)、[04](04-参考资料索引.md)） | GitHub API |
| 2026-12-09 | Go 最新稳定版 **1.27.5**（[02 §1](02-实施计划.md#1-前提假设) 原写 1.27.4，已更正；安装包 SHA256 已对照官方清单校验） | go.dev / golang.google.cn `/dl/?mode=json` |
| 2026-12-09 | WHATWG event stream 解析算法要点（T1.1 的 `internal/sse` 按此实现）：行终结符为 LF、CRLF（算一个）或孤立 CR；`:` 开头为注释行；字段按第一个 `:` 切分，值只剥**一个**前导空格；空行触发分发，且**先**把 id 缓冲提交为 last event ID **再**判 data 为空——只有 `event:` 没有 `data:` 的帧被抑制，但其 id 对后续事件生效；每个 `data:` 行追加值 + `\n`，分发时去掉末尾一个 `\n`（所以 `data:\n\n` 产生 data 为空串的事件）；`id` 值含 NUL 则整行忽略、空值重置；`event`/`id` 后者覆盖前者；EOF 时只丢弃未终结的 pending 数据，已终结的行照常处理；流开头剥至多一个 UTF-8 BOM | WHATWG HTML Standard §server-sent-events（parsing-an-event-stream、dispatchMessage 两节原文） |
| 2026-12-09 | SDK v2（v2.19.0）对 `ping` 的处理：通用流包装层 `ssestream.Stream[T].Next()` 在事件分发处**显式丢弃**——`case "ping": continue`（空事件名同样跳过；流内 `error` 事件转成 API 错误并**终止流迭代**）。联合类型 `MessageStreamEventUnion.AsAny()` 的 switch 只列六种类型，`ping` 会落到返回 nil——但这不是实际消费路径：ping 在更早的通用层已被跳过，消费方永远见不到它。含义：客户端（Claude Code 经 SDK）对 ping 完全无感；网关侧归一化把它记为独立保活事件（可统计），转发字节原样（T1.2 `internal/protocol/anthropic` 的 `StreamPing` 与此对齐） | anthropic-sdk-go v2 源码 `packages/ssestream/ssestream.go`（`Stream.Next` 事件分发）与 `message.go`（`MessageStreamEventUnion`），本地模块缓存 v2.19.0 |
| 2026-12-28 | 上游限流的计数口径（待复核 3 复核，T3.6b）：Anthropic Messages API 限流为**每模型三维分列——RPM / ITPM（input tokens per minute）/ OTPM（output tokens per minute）**，不存在单一合并 TPM；OTPM 只计模型实时生成的 token（`max_tokens` 设大无数额劣势）。**Cache-aware ITPM（官方原文引证）**：「Prompt cache read tokens no longer count against your Input Tokens Per Minute (ITPM) limit for Claude 3.7 Sonnet」「Cache-aware ITPM limits are available for Claude 3.7 Sonnet on the Anthropic API」——cache **read** 不计 ITPM（3.7 Sonnet 起）；未缓存 `input_tokens` 计入；官方 2M ITPM × 80% cache 命中示例给出「等效 10M 总输入/分钟」。**cache write（`cache_creation_input_tokens`）是否计 ITPM**：官方限流页在本会话网络环境不可达（`platform.claude.com/docs/en/api/rate-limits` 307 → app-unavailable-in-region，镜像循环重定向），社区对此存在歧义（Reddit r/ClaudeCode 专帖）——**保持待复核**。**对本实现的影响（如实声明）**：T3.6b 的 TPM 预扣-结算是**单一合并桶**（`Reserve` 预扣估算、`Settle` 按 usage 五类合计冲正）——与上游「ITPM/OTPM 分列 + cache read 不计 ITPM」口径**不一致**：本网关把 cache read 也计入占用，方向保守（宁高估勿低估，语义是「本机 token 预算」而非「上游限流仿真」）；精确对齐上游口径（ITPM/OTPM 双桶 + cache-aware）随配置治理 [issue #32](https://github.com/wzxsdf/seakeep/issues/32) 一并考虑 | claude.com 官方资源页（Token-saving updates on the Anthropic API，原文两句逐字引证）；platform.claude.com 限流文档（搜索摘要引证——本网络不可达原文，已如实标注）；Reddit r/ClaudeCode `1vejlfo`（cache write 歧义佐证） |
| 2027-01-01 | **OTLP/JSON 的 bytes 字段编码：规范是 hex，protojson 是 base64——两者分歧，SDK 双向自洽**（T4.1a 探针实锤）：① `protojson.Marshal` 对 `trace_id` 输出 base64（`{1,2,3}` → `"AQID"`），`Unmarshal` 亦按 base64 解码；② OTLP JSON **规范**写的是 hex；③ OpenTelemetry Go SDK 的 `http/json` exporter 走 protojson → 输出 base64——因此「SDK exporter ↔ 本接收端」的 JSON 往返**双向自洽**；④ 后果：按规范发 hex id 的第三方 JSON 客户端会被本实现错读（ids 变形）——待真实需要时再在 decode 层加 hex 兜底（先自洽、如实不猜）；T4.1a 的测试与冒烟用 base64 形态 | 本仓探针（`protojson.Marshal` 输出逐字引证 + `SpansFrom` 还原输出）+ OpenTelemetry Go SDK exporter 实测 |
| 2027-01-03 | **W3C Trace Context 的 `traceparent` 语法（T4.2 解析器立据）**：`traceparent = version "-" trace-id "-" parent-id "-" trace-flags`；version = 2HEXDIGLC（本文档假定 00；**version ff 无效**）；trace-id = 32 位**小写** hex、全零无效；parent-id = 16 位小写 hex、全零无效；trace-flags = 2 位 hex（仅最低位 sampled 有定义，其余必须置零）；version 00 的良构值恰 55 字符。**无效必须忽略**（MUST ignore → 重启 trace）——网关侧兑现为请求级 root（T4.2 口径 3）。规范对未来版本（01–fe）允许 ≥55 字符时尽力解析前三字段，本实现按批准口径**收紧到 version 00**（Claude Code SDK 现实只发 00；收紧决定记 T4.2 证据节） | [W3C Trace Context 1.1 TR](https://www.w3.org/TR/trace-context/)（当日取证，ABNF 与 MUST 条款逐字核对） |

完整依据见 [04-参考资料索引](04-参考资料索引.md)。

## 待复核清单（来自 [01 §16](01-设计构想.md#16-事实基线与待复核清单)，动代码前先复核）

1. ~~经自定义 base URL 时，Claude Code 是否发送 `x-client-request-id`；会话头与 OTel `session.id` 是否同值~~ **第一半已核实（2026-12-14，T1.8 录制取证）**：`x-client-request-id` 与 `x-claude-code-prompt-id` **不发送**，`x-claude-code-session-id` 发送（UUID）；**第二半（与 OTel `session.id`/`prompt.id` 同值比对）挂 T2.x**——需 OTel 侧数据，本任务环境未开启 OTel（无 `traceparent`）。取证方法：`seakeep serve --record-content` 录制真实会话，查录制行白名单头字段。
2. ~~SDK v2 对 `ping` 事件的解码处理方式（联合类型里没有 ping）。~~ ✅ 已核实（2026-12-09，见上表；结论：通用流包装层显式丢弃，联合类型本就不含它）。
3. ~~上游 TPM 的计数口径（哪些 token 计入）。→ T3.6，查官方限流文档。~~ **已复核（2026-12-28，见上表；结论：三维分列 RPM/ITPM/OTPM + cache read 不计 ITPM（官方引证）；cache write 计入与否官方页区域屏蔽无法直接核实——保持待复核子项；本网关 T3.6b 为单一合并桶（保守方向），差异已声明并挂配置治理 #32）。**
4. ~~各家 `cache_control` 断点数量上限、最小可缓存前缀、价格倍率。~~ **Anthropic 官方已结账（2026-12-21，见上表事实；配置表 `internal/hub/cachehealth/profiles.go`）**。其余各家（Anthropic 兼容端点）随接入逐家取证：BigModel 已知 usage 无 `cache_creation` 细分（2026-12-20 事实），TTL 取值差异未取证——`check --direct`（T6）的实测结果是剩余部分的自然产出。
5. OpenAI Chat Completions 流式响应是否需要 `stream_options.include_usage` 才带 usage。→ 做 OpenAI 适配层时。
6. Codex、Gemini CLI 的 OTel 配置入口（本次其文档不可达）。→ M4。
7. LiteLLM 价格 JSON 的许可条款（GitHub 显示 NOASSERTION）。→ 未核实前不随二进制分发，只支持用户本地导入。
8. MCP Go SDK Streamable HTTP handler 的确切 API。→ T5.5。
9. 国内模型的 Anthropic 兼容端点在事件序列、usage、ping、`count_tokens` 上的实际差异。→ `check --direct` 的实测结果本身就是产出。
10. 真实 Claude Code 能否以 `seakeep mock` 为上游正常运行。这是「真实客户端 + 假上游」零 token 成本端到端实验的前提。→ T3.11 的 E4 之前验证。
11. 请求头 `x-claude-code-session-id` 与请求体 `metadata.session_id` 是否同值；`metadata.user_id` 的内嵌格式（社区说法为 `…_account_<uuid>_session_<uuid>`，未取证）。→ T2.4a：代码两级都取并用 `session_source` 标注来源，不依赖二者同值；同值比对需人的一次真实会话（录制行有头字段，`--record-content` 有 `metadata`）。
