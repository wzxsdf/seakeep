package otlp

// T4.1a 验收 1 的进程内形态：OpenTelemetry Go SDK 三个 exporter（trace/metric/log）
// → httptest 端点 → 本包解码 → 内部模型完整还原。SDK 只允许出现在 _test.go
//（ADR-0007）；往返测试不联网（httptest）。metrics 时间性（验收 3）经两个 reader
//（默认 cumulative + WithTemporalitySelector 强制 delta）同入一端点验证。
// SDK 形态注记（v1.48）：log.Record 的 body 用 attribute.Value、severity 走
// SetSeverity；数据点无 end_time_unix_nano。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// capture 是三个端点共用的解码捕获器。
type capture struct {
	mu     sync.Mutex
	logs   []LogRecord
	points []MetricPoint
	spans  []Span
}

func (c *capture) handle(w http.ResponseWriter, r *http.Request, kind string) {
	body := make([]byte, r.ContentLength)
	_, _ = r.Body.Read(body)
	ct := r.Header.Get("Content-Type")
	var err error
	switch kind {
	case "logs":
		lr, derr := DecodeLogs(body, ct)
		if derr == nil {
			c.setLogs(LogsFrom(lr))
		}
		err = derr
	case "metrics":
		mr, derr := DecodeMetrics(body, ct)
		if derr == nil {
			c.setPoints(MetricsFrom(mr))
		}
		err = derr
	case "traces":
		tr, derr := DecodeTraces(body, ct)
		if derr == nil {
			c.setSpans(SpansFrom(tr))
		}
		err = derr
	}
	if err != nil {
		http.Error(w, "bad", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (c *capture) setLogs(ls []LogRecord) {
	c.mu.Lock()
	c.logs = append(c.logs, ls...)
	c.mu.Unlock()
}

func (c *capture) setPoints(ps []MetricPoint) {
	c.mu.Lock()
	c.points = append(c.points, ps...)
	c.mu.Unlock()
}

func (c *capture) setSpans(ss []Span) {
	c.mu.Lock()
	c.spans = append(c.spans, ss...)
	c.mu.Unlock()
}

// newOTLPServer 起三端点测试服务（decoder 接线）。
func newOTLPServer(t *testing.T) (*httptest.Server, *capture) {
	t.Helper()
	c := &capture{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/logs", func(w http.ResponseWriter, r *http.Request) { c.handle(w, r, "logs") })
	mux.HandleFunc("/v1/metrics", func(w http.ResponseWriter, r *http.Request) { c.handle(w, r, "metrics") })
	mux.HandleFunc("/v1/traces", func(w http.ResponseWriter, r *http.Request) { c.handle(w, r, "traces") })
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, c
}

func res() *resource.Resource {
	return resource.NewWithAttributes(
		"https://opentelemetry.io/schemas/1.26.0",
		attribute.String("service.name", "claude-code"),
	)
}

// 验收 1（traces）：SDK trace exporter → 解码还原（trace/span id、名称、属性、状态）。
func TestRoundTripTraces(t *testing.T) {
	ts, c := newOTLPServer(t)
	ctx := context.Background()
	exp, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(ts.URL+"/v1/traces"),
		otlptracehttp.WithInsecure())
	if err != nil {
		t.Fatalf("exporter: %v", err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp), sdktrace.WithResource(res()))
	tracer := tp.Tracer("test.scope")
	_, span := tracer.Start(ctx, "claude_code.llm_request",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("gen_ai.system", "anthropic"), attribute.Int("n", 2)))
	span.SetStatus(codes.Ok, "")
	span.End()
	if err := tp.Shutdown(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.spans) != 1 {
		t.Fatalf("解码 Span 数 = %d, want 1（往返测试失败）", len(c.spans))
	}
	s := c.spans[0]
	if s.Name != "claude_code.llm_request" {
		t.Fatalf("Span.Name = %q, want claude_code.llm_request", s.Name)
	}
	if len(s.TraceID) != 32 || len(s.SpanID) != 16 {
		t.Fatalf("trace/span id 长度 = %d/%d, want 32/16 hex", len(s.TraceID), len(s.SpanID))
	}
	if s.Kind != "client" {
		t.Fatalf("Span.Kind = %q, want client", s.Kind)
	}
	if s.Status != "ok" {
		t.Fatalf("Span.Status = %q, want ok", s.Status)
	}
	if s.ServiceName != "claude-code" {
		t.Fatalf("ServiceName = %q, want claude-code（resource 还原）", s.ServiceName)
	}
	found := false
	for _, a := range s.Attrs {
		if a.Key == "gen_ai.system" && a.Value == "anthropic" {
			found = true
		}
	}
	if !found {
		t.Fatalf("属性 gen_ai.system=anthropic 未还原: %v", s.Attrs)
	}
	if s.StartTime.IsZero() || s.EndTime.Before(s.StartTime) {
		t.Fatalf("时间性异常: start=%v end=%v", s.StartTime, s.EndTime)
	}
}

// 验收 1+3（metrics）：双 reader——默认 cumulative 与强制 delta 同入一端点；
// histogram 摘要还原。
func TestRoundTripMetricsTemporality(t *testing.T) {
	ts, c := newOTLPServer(t)
	ctx := context.Background()
	newExp := func(opts ...otlpmetrichttp.Option) *otlpmetrichttp.Exporter {
		base := []otlpmetrichttp.Option{
			otlpmetrichttp.WithEndpointURL(ts.URL + "/v1/metrics"),
			otlpmetrichttp.WithInsecure(),
		}
		exp, err := otlpmetrichttp.New(ctx, append(base, opts...)...)
		if err != nil {
			t.Fatalf("exporter: %v", err)
		}
		return exp
	}
	deltaSel := otlpmetrichttp.WithTemporalitySelector(func(sdkmetric.InstrumentKind) metricdata.Temporality {
		return metricdata.DeltaTemporality
	})
	mrdrCum := sdkmetric.NewPeriodicReader(newExp(), sdkmetric.WithInterval(time.Hour))
	mrdrDelta := sdkmetric.NewPeriodicReader(newExp(deltaSel), sdkmetric.WithInterval(time.Hour))
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(mrdrCum), sdkmetric.WithReader(mrdrDelta),
		sdkmetric.WithResource(res()))
	meter := mp.Meter("test.scope")
	cum, _ := meter.Float64Counter("cum_cnt")
	cum.Add(ctx, 3)
	deltaCnt, _ := meter.Float64Counter("delta_cnt")
	deltaCnt.Add(ctx, 1)
	deltaCnt.Add(ctx, 2)
	hist, _ := meter.Float64Histogram("req_ms")
	hist.Record(ctx, 10)
	hist.Record(ctx, 30)
	if err := mp.Shutdown(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	var cumP, deltaP, histP *MetricPoint
	for i := range c.points {
		p := &c.points[i]
		switch {
		case p.Name == "cum_cnt" && p.Temporality == "cumulative":
			cumP = p
		case p.Name == "delta_cnt" && p.Temporality == "delta":
			deltaP = p
		case p.Name == "req_ms":
			histP = p
		}
	}
	if cumP == nil || cumP.Value != 3 || cumP.Kind != "sum" {
		t.Fatalf("cum_cnt（cumulative reader）= %v, want sum/cumulative/3", cumP)
	}
	if deltaP == nil || deltaP.Value != 3 {
		t.Fatalf("delta_cnt（delta reader）= %v, want sum/delta/3（验收 3 的 delta 侧）", deltaP)
	}
	if histP == nil || histP.Kind != "histogram" || histP.Count != 2 || !histP.HasMinMax {
		t.Fatalf("req_ms = %v, want histogram/count 2", histP)
	}
	if len(histP.BucketCounts) == 0 {
		t.Fatal("histogram 桶未还原")
	}
	if histP.ServiceName != "claude-code" {
		t.Fatalf("ServiceName = %q, want claude-code", histP.ServiceName)
	}
}

// 验收 1（logs）：SDK log exporter → 解码还原（body/severity/属性/时间）。
// SDK 形态（v1.48）：body 是 attribute.Value、severity 走 SetSeverity。
func TestRoundTripLogs(t *testing.T) {
	ts, c := newOTLPServer(t)
	ctx := context.Background()
	lexp, err := otlploghttp.New(ctx,
		otlploghttp.WithEndpointURL(ts.URL+"/v1/logs"),
		otlploghttp.WithInsecure())
	if err != nil {
		t.Fatalf("exporter: %v", err)
	}
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(lexp)),
		sdklog.WithResource(res()))
	logger := lp.Logger("test.scope")
	var rec otellog.Record
	rec.SetSeverityText("ERROR")
	rec.SetSeverity(otellog.SeverityError)
	rec.SetBody(attribute.StringValue("boom"))
	rec.SetTimestamp(time.Unix(1_700_000_000, 0))
	rec.AddAttributes(attribute.String("gen_ai.system", "anthropic"))
	logger.Emit(ctx, rec)
	if err := lp.Shutdown(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.logs) != 1 {
		t.Fatalf("解码 LogRecord 数 = %d, want 1", len(c.logs))
	}
	l := c.logs[0]
	if l.Body != "boom" {
		t.Fatalf("Body = %q, want boom", l.Body)
	}
	if l.SeverityText != "ERROR" || l.SeverityNumber != 17 {
		t.Fatalf("severity = %s/%d, want ERROR/17", l.SeverityText, l.SeverityNumber)
	}
	if l.ServiceName != "claude-code" {
		t.Fatalf("ServiceName = %q, want claude-code", l.ServiceName)
	}
	found := false
	for _, a := range l.Attrs {
		if a.Key == "gen_ai.system" && a.Value == "anthropic" {
			found = true
		}
	}
	if !found {
		t.Fatalf("属性未还原: %v", l.Attrs)
	}
}
