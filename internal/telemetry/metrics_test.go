package telemetry

// T2.1 验收 2/3 的测试：/metrics 输出可被标准 Prometheus 文本解析器解析
//（expfmt.TextParser——promhttp 文本暴露的官方解析器）、七个指标名齐全、
// 标签基数有界（模型名/路径不进标签）。

import (
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

// parseMetrics 取回 handler 的文本输出并用官方 TextParser 全量解析。
// 解析失败即失败——验收 2 的「可被标准解析器解析」以解析器实际运行为准。
func parseMetrics(t *testing.T, m *Metrics) map[string]*dto.MetricFamily {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/metrics", nil)
	m.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("/metrics 状态码 %d", rec.Code)
	}
	// 不用零值 TextParser：common v0.72 起零值无名称校验方案，解析即 panic——
	// 显式传 promhttp 文本暴露所用同一套校验方案。
	p := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := p.TextToMetricFamilies(strings.NewReader(rec.Body.String()))
	if err != nil {
		t.Fatalf("TextParser 解析失败（验收 2）: %v\n--- 原始输出 ---\n%s", err, rec.Body.String())
	}
	return fams
}

func wantMetric(t *testing.T, fams map[string]*dto.MetricFamily, name string) *dto.MetricFamily {
	t.Helper()
	f, ok := fams[name]
	if !ok {
		t.Fatalf("缺指标 %s；实际有 %v", name, keys(fams))
	}
	return f
}

func keys(m map[string]*dto.MetricFamily) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}

func TestMetrics_AllSevenNamesParseable(t *testing.T) {
	m := NewMetrics()
	m.Handle(Event{Kind: KindRequestDone, Status: 200, Stream: true, DurationMS: 42, FirstByte: 3 * time.Millisecond, EstInputTokens: 100})
	fams := parseMetrics(t, m)
	for _, name := range []string{
		"seakeep_requests_total",
		"seakeep_request_duration_ms",
		"seakeep_ttft_ms",
		"seakeep_attempts",
		"seakeep_stream_truncated_total",
		"seakeep_tokens_total",
		"seakeep_bus_dropped_total",
	} {
		wantMetric(t, fams, name)
	}
	// 值核对：requests=1（{code="200",stream="true"}）、attempts=1、input_est=100
	if got := fams["seakeep_requests_total"].Metric[0].Counter.GetValue(); got != 1 {
		t.Fatalf("requests_total = %v", got)
	}
	if got := fams["seakeep_attempts"].Metric[0].Counter.GetValue(); got != 1 {
		t.Fatalf("attempts = %v", got)
	}
	tokSum := 0.0
	for _, mm := range fams["seakeep_tokens_total"].Metric {
		tokSum += mm.Counter.GetValue()
	}
	if tokSum != 100 {
		t.Fatalf("tokens_total 合计 = %v，期望 100", tokSum)
	}
}

func TestMetrics_LabelCardinalityBounded(t *testing.T) {
	m := NewMetrics()
	// 50 个互不相同的模型名/路径/查询串——高基数字段不得产生任何新标签（验收 3）
	for i := 0; i < 50; i++ {
		m.Handle(Event{Kind: KindRequestDone, Status: 200, Stream: i%2 == 0,
			Model: fmt.Sprintf("glm-ultra-%d", i), Path: fmt.Sprintf("/v1/weird/%d", i),
			RawQuery: fmt.Sprintf("beta=%d", i), EstInputTokens: 7})
	}
	fams := parseMetrics(t, m)
	// 全部指标族：标签名只允许来自有限集合
	allowed := map[string]bool{"code": true, "stream": true, "kind": true}
	for name, f := range fams {
		for _, mm := range f.Metric {
			for _, l := range mm.Label {
				if !allowed[l.GetName()] {
					t.Fatalf("指标 %s 出现白名单外标签 %q=%q（验收 3：基数有界）", name, l.GetName(), l.GetValue())
				}
			}
		}
	}
	// requests_total 样本数 = code×stream 组合数（这里 1×2=2），与模型名数量无关
	if got := len(fams["seakeep_requests_total"].Metric); got != 2 {
		t.Fatalf("requests_total 样本数 = %d，期望 2（200×stream 两种）", got)
	}
}

func TestMetrics_TTFTGateAndTruncated(t *testing.T) {
	m := NewMetrics()
	m.Handle(Event{Kind: KindRequestDone, Status: 200, FirstByte: 0}) // 无响应体字节：不进 ttft
	fams := parseMetrics(t, m)
	if c := wantMetric(t, fams, "seakeep_ttft_ms").Metric[0].Histogram.GetSampleCount(); c != 0 {
		t.Fatalf("FirstByte=0 不应进 ttft 直方图，count=%d", c)
	}
	m.Handle(Event{Kind: KindRequestDone, Status: 200, FirstByte: 7 * time.Millisecond})
	m.Handle(Event{Kind: KindRequestDone, Status: 200, FirstByte: 13 * time.Millisecond, Truncated: true})
	fams = parseMetrics(t, m)
	ttft := wantMetric(t, fams, "seakeep_ttft_ms").Metric[0].Histogram
	if ttft.GetSampleCount() != 2 {
		t.Fatalf("ttft count = %d，期望 2", ttft.GetSampleCount())
	}
	if got := wantMetric(t, fams, "seakeep_stream_truncated_total").Metric[0].Counter.GetValue(); got != 1 {
		t.Fatalf("truncated_total = %v，期望 1", got)
	}
}

func TestMetrics_UnknownKindIgnored(t *testing.T) {
	m := NewMetrics()
	m.Handle(Event{Kind: KindRequestDone, Status: 200}) // 基准样本：让 requests_total 族存在
	m.Handle(Event{Kind: Kind("future_kind"), Status: 500})
	fams := parseMetrics(t, m)
	req := wantMetric(t, fams, "seakeep_requests_total")
	if len(req.Metric) != 1 {
		t.Fatalf("requests_total 样本数 = %d，期望 1——未知类别不得计入（开放集合：只忽略不报错）", len(req.Metric))
	}
	for _, l := range req.Metric[0].Label {
		if l.GetName() == "code" && l.GetValue() == "500" {
			t.Fatal("未知类别的事件以 code=500 计入了 requests_total")
		}
	}
}

func TestMetrics_UpstreamUnreachableUsesZeroCode(t *testing.T) {
	m := NewMetrics()
	m.Handle(Event{Kind: KindRequestDone, Status: 0}) // 网关自身错误：未到达上游
	fams := parseMetrics(t, m)
	req := wantMetric(t, fams, "seakeep_requests_total")
	if len(req.Metric) != 1 {
		t.Fatalf("requests_total 样本数 = %d", len(req.Metric))
	}
	var code string
	for _, l := range req.Metric[0].Label {
		if l.GetName() == "code" {
			code = l.GetValue()
		}
	}
	if code != strconv.Itoa(0) {
		t.Fatalf("code 标签 = %q，期望 %q（0 = 未到达上游）", code, strconv.Itoa(0))
	}
}

func TestBus_DropCounterWiredToMetrics(t *testing.T) {
	m := NewMetrics()
	gate := make(chan struct{}) // 卡住 handler：丢弃数由此确定（与 PublishNeverBlocks 同款手法）
	got := make(chan struct{}, 1)
	bus := NewBus(1, func(Event) {
		select {
		case got <- struct{}{}:
		default:
		}
		<-gate
	})
	bus.SetDropCounter(m.DroppedCounter())

	bus.Publish(Event{Kind: KindRequestDone}) // #1：等它真正进入 handler（与 dispatcher 同步）
	<-got
	// 此刻 handler 阻塞、队列（cap=1）容纳 1 个：#2 入队、#3 必落丢弃分支——丢弃数
	// 确定为 1，与调度顺序无关（初版用 no-op 订阅者 + waitUntil 轮询 Dropped>=2，
	// dispatcher 在发布间隙消费会让条件永假、空等 2s——CI/本地双复现，审查 critical-1）
	bus.Publish(Event{Kind: KindRequestDone})
	bus.Publish(Event{Kind: KindRequestDone})
	if dropped, want := bus.Dropped(), int64(1); dropped != want {
		t.Fatalf("Dropped = %d，期望精确 1（丢弃计数器接线；等值断言失败即时化，不再轮询）", dropped)
	}
	fams := parseMetrics(t, m)
	if c := wantMetric(t, fams, "seakeep_bus_dropped_total").Metric[0].Counter.GetValue(); c != float64(bus.Dropped()) {
		t.Fatalf("bus_dropped_total = %v，总线原子计数 %d——两计数必须一致", c, bus.Dropped())
	}

	close(gate) // 放行排空（队列里的 #2 投递），goleak 干净
	if err := bus.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
