// Package testutil 提供测试基础设施，被所有包的测试引用（AGENTS.md 测试约定）。
//
// 职责：
//   - Clock：时间注入接口（now），生产代码不得直接调用 time.Now——限流、退避、
//     熔断的确定性测试全部依赖它（After/Timer 等能力随 T3.3 四段超时按需扩展）；
//   - Rand：随机数注入接口（退避抖动、mock 响应生成用），math/rand/v2 的
//     *rand.Rand 可直接注入；假实现 SeqRand/SweepRand 面向单 goroutine 确定性剧本；
//   - 端口与临时目录的确定性分配助手；goleak 的统一包装（后续任务）。
//
// 边界：只被 _test.go 与显式的注入点引用；不进入请求路径；本包只提供假实现，
// 真实时钟/随机源的缺省实现由使用方自带。
//
// Clock 与 Rand 已随 T3.1（2026-12-22）落地；其余职责按需逐任务补充。
package testutil
