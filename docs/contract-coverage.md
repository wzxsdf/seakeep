# 契约覆盖表

> 来源：[01 §3 的兼容性契约 C1–C14](01-设计构想.md#3-规范性依据网关兼容性契约)。
> 规则（AGENTS.md）：每条契约要么有对应的 `TestContract_*` 测试（测试名必须真实存在，
> `make check-docs` 校验），要么明确标注「待实现 + 计划任务」；不得删除或跳过已有测试。

| 契约 | 一句话 | 测试名 | 状态 |
| - | - | - | - |
| C1 | 端点与路径匹配：`/v1/messages`（忽略 `?beta=true`）、可选 `count_tokens`、`/v1/models`、容忍 `HEAD /api/hello` | `TestContract_C1_PathAndQueryVerbatim` | ✅ 代理层 v0.1（路径/查询原样 + HEAD 容忍）；端点供给待 serve 接线后补全 |
| C2 | 不缓冲流：事件产生后立即转发 | `TestContract_C2_StreamNotBuffered` | ✅ v0.1 |
| C3 | 完整有序事件序列，直到 `message_delta` + `message_stop` | `TestContract_C3_EventSequenceComplete` | ✅ v0.1（含截断不伪造） |
| C4 | SSE `ping` 原样透传（保活依赖它） | `TestContract_C4_PingVerbatim` | ✅ v0.1 |
| C5 | `anthropic-*` 头按开放集合逐字透传（`anthropic-version`、`anthropic-beta` 等，不做白名单过滤） | `TestContract_C5_AnthropicHeadersOpenSet` | ✅ v0.1（多值 beta 逐条） |
| C6 | 响应头：`content-type`、`retry-after` 整数秒、`x-should-retry`、`anthropic-ratelimit-*` 全量保留 | `TestContract_C6_ResponseHeadersPreserved` | ✅ v0.1 |
| C7 | 上游错误体原样透传、状态码不变（客户端靠错误措辞决定回退策略） | `TestContract_C7_UpstreamErrorVerbatim` | ✅ v0.1 |
| C8 | `system` 数组与各处 `cache_control` 标记原样保留（不合并、不重排） | `TestContract_C8_SystemArrayAndCacheControl` | ✅ v0.1 |
| C9 | 默认不改写请求体（哪怕「为了检查」） | `TestContract_C9_RequestBodyUntouched` | ✅ v0.1 |
| C10 | 网关自身错误必须是 Anthropic 形状 JSON，绝不能是 HTML | `TestContract_C10_GatewayErrorShape` | ✅ v0.1（网关自身 413/400/502；T4.6 补 check 子命令形态） |
| C11 | 网关超时必须短于客户端看门狗（字节级/事件级） | `TestContract_C11_TimeoutsBelowClientWatchdog` | ✅ T3.3a（装配期校验：stream_idle >= 看门狗拒绝；serve flag 可调基准） |
| C12 | 读取身份与提示头（`x-claude-code-session-id`、`x-client-request-id`、`traceparent` 等） | `TestContract_C12_IdentityHeadersForwarded` | ✅ v0.1（v0.1 不消费但绝不剥除） |
| C13 | `metadata.user_id` 是 JSON 字符串，不得拒绝（可能含 `fallback_check`） | `TestContract_C13_MetadataUserIDNeverRejected` | ✅ v0.1 |
| C14 | `application/vnd.amazon.eventstream`（Bedrock）不解析、原样透传 | `TestContract_C14_BedrockEventstreamPassthrough` | ✅ v0.1 |

维护方式：每次新增/改名 `TestContract_*` 必须同步本表（`make check-docs` 双向校验）。

2026-12-13 T1.6 落地：C1–C10、C12–C14 固化为 13 条测试（`internal/gateway/core/contract_test.go`，
黑盒直打 `Proxy.ServeHTTP`）；变异测试抽样 3/3 抓到——丢 `anthropic-beta` 值 → C5 红、
`system` 数组合并字符串 → C8 红、`retry-after` 改 HTTP 日期 → C6 红（原始输出见 PR）。
