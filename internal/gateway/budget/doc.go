// Package budget 实现会话与全局花费预算（设计 §6.7）。
//
// 职责：按会话（client_fingerprint / session_id）与全局累计成本，
// 超额时的默认策略是**拒绝**（403 + Anthropic 形状 permission_error +
// x-should-retry: false，避免客户端无谓重试）；可配置为 warn 只告警（ADR-0010）。
//
// 边界：成本计算委托 internal/pricing；预算状态在内存中，重启归零——
// 这是单机工具的明示取舍，不做持久化账本。
//
// 计划任务：T3.8。
package budget
