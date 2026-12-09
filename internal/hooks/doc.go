// Package hooks 接收 Claude Code 的 hooks HTTP 上报（设计 §8.1，ADR-0010）。
//
// 职责：POST /hooks/claude-code，接收 hook 事件（如 PreToolUse 的阻断决策），
// 校验并转入 telemetry 总线；延迟预算 < 5 ms，对 Agent 永远快速返回成功——
// hook 上报失败绝不能打断 Agent 的工作流（ADR-0010）。
//
// 边界：负载按「不可信输入」对待（大小上限 + JSON 校验）；
// 默认关闭，由用户显式启用；不解析业务语义。
//
// 计划任务：T4.5。裁剪线第 3 项：可整项删除。
package hooks
