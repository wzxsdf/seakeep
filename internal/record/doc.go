// Package record 实现请求/流的 JSONL 录制（设计 §6.8 之后的旁路，ADR-0009）。
//
// 职责：订阅核心事件，按请求写 JSONL（每请求一行元数据，内容可选）；
// 按日滚动；落盘前脱敏（sk-ant-…、Bearer …、私钥块、JWT、AWS access key）；
// 录制产物是 agent --replay 与金样本（testdata/golden/）的来源。
//
// 边界：默认 content: off——落盘文件中不得出现任何提示词文本
// （AGENTS.md 不可协商项 4，验收用含哨兵字符串的请求验证）；
// 录制永远在请求路径之外的异步通道上进行。
//
// 计划任务：T1.7。
package record
