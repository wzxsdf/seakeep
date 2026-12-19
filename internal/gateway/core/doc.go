// Package core 是代理核心：请求侧、流式泵与中间件管线（设计 §6.1、§6.8）。
//
// 职责：
//   - 读请求（限长）→ 不可变 Request（原始字节 + RequestMeta + 头快照）；
//   - 单次 attempt：自定义 Transport（连接超时、禁自动压缩、不跟随重定向）；
//   - 流式泵：tee 读取 → sse 解析 → 事件回调，原始字节写客户端并立即 Flush；
//     EOF 时核对是否见过上游的完成事件，否则标记 truncated，绝不伪造事件；
//   - 响应元事实（T2.4a）：请求级 hook 路径上采集上游 request-id、真实 usage 与
//     tool_use 身份进 RequestInfo——字节交付之后的旁路，解析失败不进 Err；
//   - 管线装配：recover → trace → access-log → max-body → auth → parse →
//     session → budget → ratelimit → route → retry[…] → telemetry taps。
//
// 边界：字节保真是硬约束（AGENTS.md 不可协商项 1–2）；本包不做重试策略判断
// （在 retry）、不做熔断状态机（在 circuit）、不落库（只向 telemetry 发事件）。
// 对拍基线：net/http/httputil.ReverseProxy（仅测试引用）。
//
// 来源任务：T1.4（请求侧：Request 快照、单次 attempt、自定义 Transport）；
// 流式泵见 T1.5，契约测试集见 T1.6。
package core
