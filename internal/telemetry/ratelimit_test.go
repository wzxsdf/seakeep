package telemetry

import (
	"testing"
)

// ---- T3.6b 口径 6（部分）：限流拒绝聚合指标注册面 ----
// 基数纪律：无标签——kind（admission/rpm/tpm）与上游只进事件字段（T3.4 先例）。

func TestMetrics_RateLimitRejectedRegistered(t *testing.T) {
	m := NewMetrics()
	m.RateLimitRejected().Add(3)

	fams := parseMetrics(t, m)
	rejected := wantMetric(t, fams, "seakeep_ratelimit_rejected_total")
	if got := rejected.GetMetric()[0].GetCounter().GetValue(); got != 3 {
		t.Fatalf("seakeep_ratelimit_rejected_total = %v, want 3", got)
	}
	for _, metric := range fams["seakeep_ratelimit_rejected_total"].GetMetric() {
		if len(metric.GetLabel()) != 0 {
			t.Fatalf("seakeep_ratelimit_rejected_total 不得带标签: %v", metric.GetLabel())
		}
	}
}
