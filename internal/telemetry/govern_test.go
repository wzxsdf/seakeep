package telemetry

// T3.7b 口径 6：治理观测面注册——两个无标签指标（counter/gauge）。
// 指纹、会话键、上游只进 KindClientRetry / KindStorm 事件字段（T3.4 基数纪律）。

import "testing"

func TestMetricsGovernRegistered(t *testing.T) {
	m := NewMetrics()
	m.ClientRetryDetected().Add(2)
	m.StormActive().Set(1)

	fams := parseMetrics(t, m)
	retry_ := wantMetric(t, fams, "seakeep_client_retry_detected_total")
	if got := retry_.GetMetric()[0].GetCounter().GetValue(); got != 2 {
		t.Fatalf("seakeep_client_retry_detected_total = %v, want 2", got)
	}
	storm := wantMetric(t, fams, "seakeep_storm_active")
	if got := storm.GetMetric()[0].GetGauge().GetValue(); got != 1 {
		t.Fatalf("seakeep_storm_active = %v, want 1", got)
	}
	for _, name := range []string{"seakeep_client_retry_detected_total", "seakeep_storm_active"} {
		for _, metric := range fams[name].GetMetric() {
			if len(metric.GetLabel()) != 0 {
				t.Fatalf("%s 不得带标签: %v", name, metric.GetLabel())
			}
		}
	}
}
