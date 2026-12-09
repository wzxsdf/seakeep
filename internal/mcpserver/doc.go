// Package mcpserver 把遥测中枢暴露为只读 MCP Server（设计 §10）。
//
// 职责：四个只读工具（usage_summary / list_failures / get_request /
// cache_health）与一个资源（seakeep://report/latest）；stdio 为首选传输，
// Streamable HTTP 为可选；让编码 Agent 在会话里直接查询自己的用量、
// 失败与缓存健康（能力「查」）。
//
// 边界：**只读**——不提供任何写入、删除或配置类工具（AGENTS.md 安全：最小权限）；
// 查询经过 internal/hub/store 的只读连接；密钥与内容默认不出现在返回结果里。
//
// 计划任务：T5.5（动手前必须先核 MCP Go SDK 的 LICENSE，AGENTS.md 依赖白名单）。
package mcpserver
