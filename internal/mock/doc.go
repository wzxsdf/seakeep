// Package mock 实现脚本化假上游（设计 §7.2）。
//
// 职责：按 YAML 脚本生成确定性的 Anthropic Messages 响应——非流式与流式
// 事件序列（文本长度、思考块、tool_use、ping 间隔、每事件延迟）、错误响应
// （状态码 + 头 + 体）、count_tokens；支持按种子复现（同脚本两次输出逐字节相同，
// 时间性参数 delay_ms 只影响节奏不影响字节）；录制请求并导出 JSONL，
// 格式见 recording-format.md，是 agent --replay 与 lab 共同遵守的契约。
//
// 边界：只绑回环地址（LoadScript 强制）、只允许显式启动；不做故障注入
// （那是 chaos 的事），但生成 chaos 目录各行所要变异的规范底料（正常 200 流/
// 非流、ping、usage、signature、tool_use、429±额度头、500/529/400 形状）；
// 被 chaos、lab、check、agent --replay 当作公共底座，因此排在 M1（T1.3）。
//
// 来源任务：T1.3。
package mock
