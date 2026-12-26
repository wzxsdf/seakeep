package telemetry

import (
	"testing"
)

// ---- T3.4 验收 3（部分）：熔断三类指标中的两个聚合指标注册面 ----
// （第三类「状态转移事件」走总线，见 Event.KindCircuit 与 circuit 包的装配适配测试。）
// 基数纪律不变：两个指标都无标签——粒度（上游 × 模型）只进事件字段，绝不进标签。

func TestMetrics_CircuitMetricsRegistered(t *testing.T) {
	m := NewMetrics()
	m.CircuitOpen().Set(2)
	m.CircuitRejected().Add(7)

	fams := parseMetrics(t, m)
	open := wantMetric(t, fams, "seakeep_circuit_open")
	if got := open.GetMetric()[0].GetGauge().GetValue(); got != 2 {
		t.Fatalf("seakeep_circuit_open = %v, want 2", got)
	}
	rejected := wantMetric(t, fams, "seakeep_circuit_rejected_total")
	if got := rejected.GetMetric()[0].GetCounter().GetValue(); got != 7 {
		t.Fatalf("seakeep_circuit_rejected_total = %v, want 7", got)
	}
	// 基数纪律：两个指标必须无标签（模型名/上游名不进 metrics 维度）。
	for _, fam := range []string{"seakeep_circuit_open", "seakeep_circuit_rejected_total"} {
		for _, metric := range fams[fam].GetMetric() {
			if len(metric.GetLabel()) != 0 {
				t.Fatalf("%s 不得带标签（粒度走事件字段）: %v", fam, metric.GetLabel())
			}
		}
	}
}
