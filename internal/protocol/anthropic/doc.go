// Package anthropic 是 Anthropic Messages 协议的适配层（设计 §5）。
//
// 职责：
//   - 只读解析请求体 → RequestMeta（model、stream、system/tools/messages 摘要、
//     cache_control 断点、metadata.user_id；其余字段只记存在性，保证「开放集合」）；
//   - 流归一化：SSE 事件 → 统一 StreamEvent；StreamAssembler 累积内容块、
//     校验工具入参 JSON、提取 usage 与 stop_reason、识别缺 message_stop 等异常；
//   - 错误分类：错误体、x-should-retry、retry-after、unified 配额头 → 错误类别（设计 §6.4）。
//
// 边界：绝不修改请求或响应的任何字节（ADR-0005 只读透传）；
// 不依赖 gateway/hub/telemetry；OpenAI 等第二个适配器按同一接口并列添加，不影响本包。
//
// 计划任务：T1.2。
package anthropic
