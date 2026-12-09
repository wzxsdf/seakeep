// Package circuit 实现按「上游 × 模型」的熔断器（设计 §6.5）。
//
// 职责：滑动窗口失败率统计（默认 min_requests=20、failure_ratio=0.5），
// 打开后按指数时间冷却（15 s 起步、上限 5 min），半开态放行有限探针（默认 3）；
// 熔断触发时优先请求路由层换上游，池内全部打开才快速失败（ADR-0010）。
//
// 边界：纯算法包，不发起 I/O；时钟注入（internal/testutil）；
// 并发安全是验收的一部分（-race + 性质测试）。
// 对照库 sony/gobreaker 只允许出现在 _test.go（ADR-0007）。
//
// 计划任务：T3.4。
package circuit
