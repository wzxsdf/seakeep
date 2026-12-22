// Package retry 实现「安全窗口内」的重试决策与退避（设计 §6.4，ADR-0004）。
//
// 已落地（T3.1，决策与退避的纯逻辑）：
//   - Facts：结构化决策事实。分类复用 protocol/anthropic 的 ClassifyResponse
//     （T1.2a 合并，单一事实源）；本包补齐 x-should-retry 三态与已解析的 retry-after；
//   - Policy.Decide：类别动作 → 头覆盖 → 等待合成 → 预算/attempt 上限，产出
//     Decision{Retry, Wait, Class, SwitchUpstream, Stop}——只做决策，不睡眠、不路由；
//   - Backoff：全抖动采样 rand(0, min(cap, base·2^n))，base 500ms、cap 32s，
//     retry-after 作等待下界；时间与随机源经 internal/testutil 注入。
//
// 边界：不持 HTTP 连接，不感知上游地址；对照库只允许出现在 _test.go（ADR-0007）。
// 尚未落地：安全重试窗口与前导缓冲（T3.2）；跨层重试治理 client_fingerprint（T3.7）；
// 多上游路由（T3.5）。UpstreamError.class / should_retry 的事件上报接线归 M3 后续任务。
package retry
