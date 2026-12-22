package telemetry

import (
	"testing"
)

// 指标语义（拍板口径 5）：seakeep_attempts 改按真实 attempt 数累加——
// Attempts<=0 防御性按 1 计（旧生产者/零值安全，既有断言 attempts==1 不受影响）；
// retry 等待进新直方图 seakeep_retry_wait_ms（无重试不产生样本）。
func TestHandleAttemptsAccumulates(t *testing.T) {
	m := NewMetrics()
	m.Handle(Event{Kind: KindRequestDone, Status: 200, Attempts: 3})
	m.Handle(Event{Kind: KindRequestDone, Status: 200, Attempts: 2})
	m.Handle(Event{Kind: KindRequestDone, Status: 200}) // 零值防御：按 1 计
	fams := parseMetrics(t, m)
	fam := wantMetric(t, fams, "seakeep_attempts")
	if got := fam.Metric[0].Counter.GetValue(); got != 6 {
		t.Fatalf("seakeep_attempts = %v, want 6（3+2+1）", got)
	}
}

func TestHandleRetryWaitHistogram(t *testing.T) {
	m := NewMetrics()
	m.Handle(Event{Kind: KindRequestDone, Status: 200, Attempts: 2, RetryWaitMS: 1500})
	m.Handle(Event{Kind: KindRequestDone, Status: 200}) // 无重试：不进直方图
	fams := parseMetrics(t, m)
	fam := wantMetric(t, fams, "seakeep_retry_wait_ms")
	h := fam.Metric[0].Histogram
	if got := h.GetSampleCount(); got != 1 {
		t.Fatalf("retry_wait 样本数 = %d, want 1（无重试请求不产生样本）", got)
	}
	if got := h.GetSampleSum(); got != 1500 {
		t.Fatalf("retry_wait 累计 = %v, want 1500", got)
	}
}
