// Package reconcile 把网关侧数据与 Agent 自报的 OpenTelemetry 对账（设计 §8.3）。
//
// 职责：以关联键（request_id / client_request_id / session.id / prompt.id /
// tool_use_id / traceparent，设计 §8.2）把同一请求的两个视角拼在一起，
// 生成四类视图：用量、attempt 次数、时间分解、缓存健康；
// 明确标注「只有单边数据」的对不上情况，而不是静默丢弃。
//
// 边界：只读 store 与事件总线，不产生新的采集点；
// 双边都可能有缺口（丢弃计数），视图必须携带数据完整性标记（ADR-0010 后果）。
//
// 计划任务：T4.4。裁剪线第 2 项：可缩为只保留 OTLP 接收 + trace 续接 + CLI 查询。
package reconcile
