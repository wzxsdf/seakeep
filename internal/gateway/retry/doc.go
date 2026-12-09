// Package retry 实现「安全窗口内」的重试与退避（设计 §6.4，ADR-0004）。
//
// 职责：
//   - 安全重试窗口判定：尚未向客户端转发任何内容事件之前才允许重试
//     （前导缓冲 message_start/ping 直到第一个 content_block_start）；
//   - 错误类别 → 是否重试、是否换上游（Transient/Throttle/Capacity 可重试，
//     Quota/Capability/Auth/Fatal 不重试，Capability 必须原样透传错误体）；
//   - 指数退避 + full jitter（base 500 ms、cap 32 s），retry-after 作为下界；
//   - 跨层治理：识别客户端重试指纹，削减本层 max_attempts，防止重试叠乘。
//
// 边界：时间与随机数一律通过接口注入（internal/testutil），保证测试确定性；
// 不持有 HTTP 连接，不感知上游具体地址。对照库 sony/gobreaker、
// sethvargo/go-retry、failsafe-go 只允许出现在 _test.go（ADR-0007）。
//
// 计划任务：T3.1（退避）、T3.2（前导缓冲与安全窗口）、T3.7（跨层治理）。
package retry
