// Package ratelimit 实现准入与限流（设计 §6.6）。
//
// 职责：并发信号量（max_inflight）、每上游 RPM 令牌桶、TPM「预留-结算」
// （按估算 token 预留、按实际 usage 结算）、每会话排队（per_session_inflight、
// queue_timeout，超时即返回 429，不无限等待——ADR-0010）；风暴抑制（设计 §6.4
// 第 3 条，T3.7a）：每上游 429 占比的秒桶观察窗（滞回进入/退出）+ 放行间隔闸
// （风暴期间新请求按窗口内 429 的 retry-after 最小值依次放行，排队超时即 429）。
//
// 边界：纯算法 + 时间注入；不感知 HTTP；对照库 golang.org/x/time/rate
// 只允许出现在 _test.go（ADR-0007）。验收必须包含并发测试（-race）与随机序列的性质测试。
//
// 计划任务：T3.6（裁剪线第 5 项：TPM 可缩为只保留信号量与 RPM）；T3.7（风暴抑制）。
package ratelimit
