// Package telemetry 是遥测总线：连接 gateway 与 hub 的唯一中介（ADR-0008）。
//
// 职责：进程内有界事件总线（满了丢弃并计数，绝不阻塞请求——AGENTS.md
// 不可协商项 3）；Prometheus 指标（/metrics：requests_total、
// request_duration_ms、ttft_ms、attempts、stream_truncated_total、
// tokens_total、bus_dropped_total）；slog JSON 结构化日志。
//
// 边界：gateway 与 hub 都只 import 本包，彼此互不 import（AGENTS.md 依赖方向）；
// 指标标签禁止放入提示词、密钥、任意高基数字段（基数爆炸）。
//
// 计划任务：T2.1。
package telemetry
