// Package sse 实现协议无关的 SSE（text/event-stream）增量解析器。
//
// 职责：按 WHATWG 的 event stream 解析算法，把字节流增量地切成完整事件；
// 处理 event:/data:（多行以 \n 拼接）/注释行/空行分帧与三种行结尾（\n、\r\n、孤立 \r）；
// 单行长度上限可配（默认 8 MiB），超限返回明确错误；保留每个事件的原始字节（Raw）。
//
// 边界：不认识任何业务语义（不知道 Anthropic，更不知道 message_stop）；
// 只被 internal/protocol/anthropic 与 internal/gateway/core 消费；
// 不依赖任何 internal 包。
//
// 来源任务：T1.1（含切块不变性、fuzz 与基准吞吐，验收口径见 docs/tasks/T1.1.md）。
package sse
