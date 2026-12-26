package circuit

import (
	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// WireTelemetry 把熔断器接到遥测面（验收 3 的装配适配；依赖方向合规：
// gateway → telemetry）。
//
//   - gauge/counter 在回调里**同步**更新——不经总线（总线会丢弃，指标必须准；
//     prometheus 指标自身并发安全，多 Breaker 共享同一指标是合法的增量维护）；
//   - 状态转移另发总线事件（KindCircuit，供日志/存储；丢了有 bus_dropped_total 旁证）；
//   - 粒度（上游 × 模型）进事件字段，绝不进指标标签（T2.1 标签白名单）。
//
// 装配期一次性调用：接管 OnTransition/OnReject 两个回调位（此前注入的回调被
// 覆盖——如需链式回调，在本函数调用前把旧回调包进新回调）。
func WireTelemetry(b *Breaker, upstream, model string, m *telemetry.Metrics, bus *telemetry.Bus) {
	b.OnTransition = func(tr Transition) {
		m.CircuitOpen().Add(openDelta(tr))
		bus.Publish(telemetry.Event{
			Kind:             telemetry.KindCircuit,
			Time:             tr.At,
			Upstream:         upstream,
			Model:            model,
			CircuitFrom:      tr.From.String(),
			CircuitTo:        tr.To.String(),
			CircuitOpenForMS: tr.OpenFor.Milliseconds(),
		})
	}
	b.OnReject = func() { m.CircuitRejected().Inc() }
}

// openDelta 是 gauge 的转移增量：打开中的熔断器个数（StateOpen 计 1；半开不计
// ——它仍在放行探测，不是拒流）。
func openDelta(tr Transition) float64 {
	switch {
	case tr.To == StateOpen:
		return 1
	case tr.From == StateOpen:
		return -1
	}
	return 0
}
