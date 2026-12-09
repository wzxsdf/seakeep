# 契约覆盖表

> 来源：[01 §3 的兼容性契约 C1–C14](01-设计构想.md#3-规范性依据网关兼容性契约)。
> 规则（AGENTS.md）：每条契约要么有对应的 `TestContract_*` 测试（测试名必须真实存在，
> `make check-docs` 校验），要么明确标注「待实现 + 计划任务」；不得删除或跳过已有测试。

| 契约 | 一句话 | 测试名 | 状态 |
| - | - | - | - |
| C1 | 端点与路径匹配：`/v1/messages`（忽略 `?beta=true`）、可选 `count_tokens`、`/v1/models`、容忍 `HEAD /api/hello` | 待实现 | 计划（T1.6） |
| C2 | 不缓冲流：事件产生后立即转发 | 待实现 | 计划（T1.5/T1.6） |
| C3 | 完整有序事件序列，直到 `message_delta` + `message_stop` | 待实现 | 计划（T1.6） |
| C4 | SSE `ping` 原样透传（保活依赖它） | 待实现 | 计划（T1.6） |
| C5 | `anthropic-*` 头按开放集合逐字透传（`anthropic-version`、`anthropic-beta` 等，不做白名单过滤） | 待实现 | 计划（T1.6） |
| C6 | 响应头：`content-type`、`retry-after` 整数秒、`x-should-retry`、`anthropic-ratelimit-*` 全量保留 | 待实现 | 计划（T1.6） |
| C7 | 上游错误体原样透传、状态码不变（客户端靠错误措辞决定回退策略） | 待实现 | 计划（T1.6） |
| C8 | `system` 数组与各处 `cache_control` 标记原样保留（不合并、不重排） | 待实现 | 计划（T1.6） |
| C9 | 默认不改写请求体（哪怕「为了检查」） | 待实现 | 计划（T1.6） |
| C10 | 网关自身错误必须是 Anthropic 形状 JSON，绝不能是 HTML | 待实现 | 计划（T1.6/T4.6） |
| C11 | 网关超时必须短于客户端看门狗（字节级/事件级） | 待实现 | 计划（T3.3/T4.6） |
| C12 | 读取身份与提示头（`x-claude-code-session-id`、`x-client-request-id`、`traceparent` 等） | 待实现 | 计划（T1.6） |
| C13 | `metadata.user_id` 是 JSON 字符串，不得拒绝（可能含 `fallback_check`） | 待实现 | 计划（T1.6） |
| C14 | `application/vnd.amazon.eventstream`（Bedrock）不解析、原样透传 | 待实现 | 计划（T1.6） |

维护方式：T1.6 落地时把「待实现」替换为真实测试名；此后每次新增/改名
`TestContract_*` 必须同步本表（`make check-docs` 会双向校验）。
