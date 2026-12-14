// Package record 实现网关侧录制器（T1.7，设计 §6.8 之后的旁路，ADR-0009）。
//
// 职责：订阅核心事件，按请求写 JSONL（每请求一行元数据，内容可选）；
// 按日滚动；落盘前脱敏（sk-ant-…、Bearer …、私钥块、JWT、AWS access key
// → [REDACTED:<kind>]）；录制产物是 agent --replay 与金样本（testdata/golden/）的来源。
//
// 边界：默认 content: off——落盘文件中不得出现任何提示词文本
// （AGENTS.md 不可协商项 4，验收用含哨兵字符串的请求验证）；content: on 时
// 内容仍必经 Redact（ADR-0005：脱敏只作用于记录副本，转发路径永不调用本包）。
// 请求头只录白名单（身份/关联头），x-api-key / authorization / cookie 结构上
// 进不了文件（密钥不落地，不可协商项 6）。
//
// v0.1 是同步写 + 失败计数（写失败丢弃并计数，绝不阻塞或失败请求，契约 3；
// mock 的 Recorder 同款先例）；「请求路径之外的异步通道」归 T2.1 的有界事件总线。
//
// 与 serve 的接线（订阅核心事件的请求级 hook）归 serve 接线任务（T1.8 前落地，
// PROGRESS 挂账）：本包零依赖 gateway/sse，由适配层把核心 hooks 字段映射进
// RequestRecord。
//
// 录制格式（v1，一行 = 一次请求收尾；字段全部 omitempty，未发生的维度不出现在行里）：
//
//	{"time":"…Z","method":"POST","path":"/v1/messages","query":"beta=true",
//	 "session_id":"…","agent_id":"…","parent_agent_id":"…","client_request_id":"…",
//	 "traceparent":"…","prompt_id":"…","request_class":"…",
//	 "model":"…","stream":true,"max_tokens":64,"est_input_tokens":42,"request_bytes":456,
//	 "status":200,"resp_content_type":"text/event-stream","resp_bytes":1234,
//	 "events":9,"parse_errs":0,"truncated":false,"duration_ms":123,
//	 "content":{"request_body":"…","request_encoding":"utf8",
//	            "response_body":"…","response_encoding":"base64","truncated":false}}
//
//	| 字段 | 来源 |
//	| time | 录制器盖戳（Config.Now，UTC RFC3339Nano） |
//	| method/path/query | 请求行 |
//	| session_id … request_class | 头白名单（实际 7 头）：x-claude-code-session-id /
//	|                            | -agent-id / -parent-agent-id / -prompt-id / -request-class、
//	|                            | x-client-request-id、traceparent（T1.8 待复核 1 的实证数据）。
//	|                            | C12 其余提示头（-agent-type/-compaction/-context-compacted/
//	|                            | -prev-tool-durations）v0.1 未收录，字段落格归 T2.x
//	|                            | （原「C12 全集」表述自 T1.7 起与实际不符，审查 minor-3 更正） |
//	| model … request_bytes | 请求体解析摘要（anthropic.RequestMeta）与原始字节数 |
//	| status … duration_ms | 响应侧结果（含流式的 events/parse_errs/truncated） |
//	| content | 仅 content: on 且调用方填入；utf8 | base64 两种编码；超限截断标记 |
//
// 时间注入：Config.Now（缺省 time.Now，T1.2 先例）；统一迁移 internal/testutil 挂账 T3.1。
package record
