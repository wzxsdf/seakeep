package otlp

// T4.1a：表驱动编码矩阵（双编码 × 三信号）+ Content-Type 处理 + 验收 4（非法体 400
// 形态、不影响后续请求）+ 封顶（口径 3：body 1 KiB / attrs 256 项·键 256 B·值 512 B /
// histogram 桶 64）。proto 形态注记：ServiceRequest 在 collector 子包；Metric 数据走
// oneof；新版 proto 数据点无 end_time_unix_nano（time 即采集时刻）。

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricpb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	proto "google.golang.org/protobuf/proto"
)

// logTraceHex / logSpanHex 是 proto 侧（hex 形态）的期望值；JSON 体里的 id 是
// base64（protojson 语义——OTLP JSON 规范的 hex 见 b64OfHex 注释）。
const (
	logTraceHex = "0102030405060708090a0b0c0d0e0f10"
	logSpanHex  = "0102030405060708"
)

func jsonLogsBody(t *testing.T) string {
	return `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"cc"}}]},` +
		`"scopeLogs":[{"scope":{"name":"sc","version":"1"},"logRecords":[{"timeUnixNano":"1700000000000000000",` +
		`"observedTimeUnixNano":"1700000000100000000","severityText":"ERROR","severityNumber":17,` +
		`"body":{"stringValue":"boom"},"attributes":[{"key":"k","value":{"intValue":"7"}},` +
		`{"key":"flag","value":{"boolValue":true}}],"traceId":"` + b64OfHex(t, logTraceHex) + `",` +
		`"spanId":"` + b64OfHex(t, logSpanHex) + `"}]}]}]}`
}

func strVal(s string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
}

func protoPtr(f float64) *float64 { return &f }

// b64OfHex 把 hex 形态的 id 转成 protojson 的 bytes 字段语义（base64）——protojson
// 与 OTLP JSON 规范的分歧（规范是 hex；SDK http/json exporter 实际输出 base64，
// 双向自洽——见任务包证据节与 facts.md）。
func b64OfHex(t *testing.T, h string) string {
	t.Helper()
	b, err := hex.DecodeString(h)
	if err != nil {
		t.Fatalf("hex 解码 %q: %v", h, err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func respb() *resourcepb.Resource {
	return &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{
		Key: "service.name", Value: strVal("cc"),
	}}}
}

func TestDecodeLogsJSONMatrix(t *testing.T) {
	req, err := DecodeLogs([]byte(jsonLogsBody(t)), "application/json; charset=utf-8")
	if err != nil {
		t.Fatalf("JSON logs 解码: %v", err)
	}
	ls := LogsFrom(req)
	if len(ls) != 1 {
		t.Fatalf("LogRecord 数 = %d, want 1", len(ls))
	}
	l := ls[0]
	if l.Body != "boom" || l.SeverityText != "ERROR" || l.SeverityNumber != 17 {
		t.Fatalf("字段不符: %+v", l)
	}
	if l.Timestamp.UnixMilli() != 1_700_000_000_000 {
		t.Fatalf("Timestamp = %v", l.Timestamp)
	}
	// 1700000000100000000 ns = 1700000000.1 s
	if l.ObservedTimestamp.UnixMilli() != 1700000000100 { // 1700000000100000000 ns = 1700000000.1 s
		t.Fatalf("ObservedTimestamp = %v", l.ObservedTimestamp)
	}
	if l.TraceID != logTraceHex || l.SpanID != logSpanHex {
		t.Fatalf("ids = %q/%q", l.TraceID, l.SpanID)
	}
	if l.ServiceName != "cc" {
		t.Fatalf("ServiceName = %q, want cc", l.ServiceName)
	}
	attrs := map[string]string{}
	for _, a := range l.Attrs {
		attrs[a.Key] = a.Value
	}
	if attrs["k"] != "7" || attrs["flag"] != "true" {
		t.Fatalf("属性标量化不符: %v", attrs)
	}
}

// 双编码共享同一语义：JSON 构造 → proto 序列化 → 解码，条数与字段一致。
func TestDecodeLogsProtoMatrix(t *testing.T) {
	jreq, err := DecodeLogs([]byte(jsonLogsBody(t)), "application/json")
	if err != nil {
		t.Fatalf("前置 JSON 解码: %v", err)
	}
	pbytes, merr := proto.Marshal(jreq)
	if merr != nil {
		t.Fatalf("proto 序列化: %v", merr)
	}
	preq, derr := DecodeLogs(pbytes, "application/x-protobuf")
	if derr != nil {
		t.Fatalf("proto logs 解码: %v", derr)
	}
	lj, lp := LogsFrom(jreq), LogsFrom(preq)
	if len(lj) != 1 || len(lp) != 1 {
		t.Fatalf("双编码条数不符: %d/%d", len(lj), len(lp))
	}
	if lj[0].Body != lp[0].Body || len(lj[0].Attrs) != len(lp[0].Attrs) ||
		lj[0].SeverityText != lp[0].SeverityText || lj[0].TraceID != lp[0].TraceID {
		t.Fatalf("双编码解码结果不一致: json=%+v proto=%+v", lj[0], lp[0])
	}
}

// 验收 4：非法体 → ErrInvalid（调用方映射 400）；坏请求后同进程继续解码不受影响
// （零共享可变态）。
func TestDecodeInvalidDoesNotPoison(t *testing.T) {
	if _, err := DecodeLogs([]byte("{not json"), "application/json"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("坏 JSON 应 ErrInvalid, got %v", err)
	}
	if _, err := DecodeLogs([]byte("null"), "application/json"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("null 应 ErrInvalid, got %v", err)
	}
	if _, err := DecodeLogs([]byte{0xff, 0xff, 0x01}, "application/x-protobuf"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("畸形 proto 应 ErrInvalid, got %v", err)
	}
	if _, err := DecodeMetrics([]byte("{"), "application/json"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("metrics 坏 JSON 应 ErrInvalid, got %v", err)
	}
	if _, err := DecodeTraces([]byte{0x01}, "application/x-protobuf"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("traces 畸形 proto 应 ErrInvalid, got %v", err)
	}
	// 不影响后续：合法体照常解码
	if _, err := DecodeLogs([]byte(jsonLogsBody(t)), "application/json"); err != nil {
		t.Fatalf("坏请求后合法体应照常: %v", err)
	}
}

// Content-Type 处理：未知/缺失 → ErrUnsupportedContentType（调用方映射 415）。
func TestDecodeUnsupportedContentType(t *testing.T) {
	for _, ct := range []string{"", "text/plain", "application/grpc"} {
		if _, err := DecodeLogs([]byte("{}"), ct); !errors.Is(err, ErrUnsupportedContentType) {
			t.Fatalf("ct=%q 应 ErrUnsupportedContentType, got %v", ct, err)
		}
	}
}

// 封顶（口径 3）：body 1 KiB 截断、attrs 256 项 / 键 256 B / 值 512 B。
func TestDecodeCaps(t *testing.T) {
	rec := &logspb.LogRecord{
		Body:       strVal(strings.Repeat("x", 2048)),
		Attributes: make([]*commonpb.KeyValue, 0, 300),
	}
	for i := 0; i < 300; i++ {
		rec.Attributes = append(rec.Attributes, &commonpb.KeyValue{
			Key:   strings.Repeat("k", 300), // 超 256 B 键上限
			Value: strVal(strings.Repeat("v", 600)),
		})
	}
	req := &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: respb(),
		ScopeLogs: []*logspb.ScopeLogs{{
			Scope:      &commonpb.InstrumentationScope{Name: "s"},
			LogRecords: []*logspb.LogRecord{rec},
		}},
	}}}
	pb, err := proto.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got, derr := DecodeLogs(pb, "application/x-protobuf")
	if derr != nil {
		t.Fatalf("decode: %v", derr)
	}
	ls := LogsFrom(got)
	if len(ls) != 1 {
		t.Fatalf("条数 = %d", len(ls))
	}
	l := ls[0]
	if !l.BodyTruncated || len(l.Body) != 1024 {
		t.Fatalf("body 截断不符: truncated=%v len=%d（口径 3：1 KiB）", l.BodyTruncated, len(l.Body))
	}
	if len(l.Attrs) != 256 || l.DroppedAttrs != 44 {
		t.Fatalf("attrs 封顶不符: n=%d dropped=%d（口径 3：256 项）", len(l.Attrs), l.DroppedAttrs)
	}
	if len(l.Attrs[0].Key) != 256 || len(l.Attrs[0].Value) != 512 {
		t.Fatalf("键/值截断不符: key=%d value=%d", len(l.Attrs[0].Key), len(l.Attrs[0].Value))
	}
}

func metricsReqWith(m *metricpb.Metric) []byte {
	req := &colmetricspb.ExportMetricsServiceRequest{ResourceMetrics: []*metricpb.ResourceMetrics{{
		Resource: respb(),
		ScopeMetrics: []*metricpb.ScopeMetrics{{
			Scope:   &commonpb.InstrumentationScope{Name: "s"},
			Metrics: []*metricpb.Metric{m},
		}},
	}}}
	b, err := proto.Marshal(req)
	if err != nil {
		panic(err)
	}
	return b
}

// histogram：delta 标注（验收 3）+ 桶封顶 64 + 截断标注（口径 3）。
func TestDecodeHistogramCapAndTemporality(t *testing.T) {
	hist := &metricpb.Histogram{
		AggregationTemporality: metricpb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
		DataPoints: []*metricpb.HistogramDataPoint{{
			Count:        5,
			Sum:          protoPtr(15),
			Min:          protoPtr(1),
			Max:          protoPtr(6),
			BucketCounts: make([]uint64, 70), // 超 64 桶上限
			Attributes:   []*commonpb.KeyValue{{Key: "route", Value: strVal("/v1/messages")}},
		}},
	}
	got, derr := DecodeMetrics(metricsReqWith(&metricpb.Metric{Name: "seakeep_hist", Unit: "ms",
		Data: &metricpb.Metric_Histogram{Histogram: hist}}), "application/x-protobuf")
	if derr != nil {
		t.Fatalf("decode: %v", derr)
	}
	ps := MetricsFrom(got)
	if len(ps) != 1 {
		t.Fatalf("数据点数 = %d", len(ps))
	}
	p := ps[0]
	if p.Kind != "histogram" || p.Temporality != "delta" {
		t.Fatalf("kind/temporality = %s/%s, want histogram/delta（验收 3）", p.Kind, p.Temporality)
	}
	if p.Count != 5 || p.Sum != 15 || !p.HasMinMax || p.Min != 1 || p.Max != 6 {
		t.Fatalf("摘要不符: %+v", p)
	}
	if len(p.BucketCounts) != 64 || !p.BucketsTruncated {
		t.Fatalf("桶封顶不符: n=%d truncated=%v（口径 3：64）", len(p.BucketCounts), p.BucketsTruncated)
	}
	if p.Attrs[0].Value != "/v1/messages" {
		t.Fatalf("属性不符: %v", p.Attrs)
	}
}

// cumulative 侧（验收 3 的另一半）：sum 标 cumulative + 单调位。
func TestDecodeSumCumulative(t *testing.T) {
	m := &metricpb.Metric{
		Name: "token_usage",
		Data: &metricpb.Metric_Sum{Sum: &metricpb.Sum{
			AggregationTemporality: metricpb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
			IsMonotonic:            true,
			DataPoints: []*metricpb.NumberDataPoint{{
				Value: &metricpb.NumberDataPoint_AsDouble{AsDouble: 99},
			}},
		}},
	}
	got, derr := DecodeMetrics(metricsReqWith(m), "application/x-protobuf")
	if derr != nil {
		t.Fatalf("decode: %v", derr)
	}
	p := MetricsFrom(got)[0]
	if p.Kind != "sum" || p.Temporality != "cumulative" || !p.IsMonotonic || p.Value != 99 {
		t.Fatalf("cum sum 不符: %+v", p)
	}
}

// gauge 侧：gauge 无 temporality → unspecified；int 值标量化。
func TestDecodeGaugeUnspecified(t *testing.T) {
	m := &metricpb.Metric{
		Name: "queue_depth",
		Data: &metricpb.Metric_Gauge{Gauge: &metricpb.Gauge{DataPoints: []*metricpb.NumberDataPoint{{
			Value: &metricpb.NumberDataPoint_AsInt{AsInt: 7},
		}}},
		},
	}
	got, derr := DecodeMetrics(metricsReqWith(m), "application/x-protobuf")
	if derr != nil {
		t.Fatalf("decode: %v", derr)
	}
	p := MetricsFrom(got)[0]
	if p.Kind != "gauge" || p.Temporality != "unspecified" || p.Value != 7 {
		t.Fatalf("gauge 不符: %+v", p)
	}
}

// exponential histogram 首期降维摘要点（口径 3：count/sum/min/max 如实，不猜桶）。
func TestDecodeExponentialHistogramSummary(t *testing.T) {
	m := &metricpb.Metric{
		Name: "exp_hist",
		Data: &metricpb.Metric_ExponentialHistogram{ExponentialHistogram: &metricpb.ExponentialHistogram{
			AggregationTemporality: metricpb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
			DataPoints: []*metricpb.ExponentialHistogramDataPoint{{
				Count: 4, Sum: protoPtr(10), Min: protoPtr(1), Max: protoPtr(4),
			}},
		}},
	}
	got, derr := DecodeMetrics(metricsReqWith(m), "application/x-protobuf")
	if derr != nil {
		t.Fatalf("decode: %v", derr)
	}
	p := MetricsFrom(got)[0]
	if p.Kind != "histogram" || p.Count != 4 || p.Sum != 10 || !p.HasMinMax {
		t.Fatalf("exp histogram 摘要不符: %+v", p)
	}
	if len(p.BucketCounts) != 0 || p.BucketsTruncated {
		t.Fatalf("exp histogram 首期不带桶: %+v", p)
	}
}

// Span JSON 矩阵：名称/kind/状态/父 span/service.name。
func TestDecodeSpanMatrix(t *testing.T) {
	j := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"cc"}}]},` +
		`"scopeSpans":[{"scope":{"name":"s"},"spans":[{"traceId":"` + b64OfHex(t, "0102030405060708090a0b0c0d0e0f10") + `",` +
		`"spanId":"` + b64OfHex(t, "0102030405060708") + `","parentSpanId":"` + b64OfHex(t, "0f0e0d0c0b0a0908") + `","name":"claude_code.tool",` +
		`"kind":3,"startTimeUnixNano":"1700000000000000000","endTimeUnixNano":"1700000001000000000",` +
		`"status":{"code":2,"message":"boom"}}]}]}]}`
	req, err := DecodeTraces([]byte(j), "application/json")
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	ss := SpansFrom(req)
	if len(ss) != 1 {
		t.Fatalf("Span 数 = %d", len(ss))
	}
	s := ss[0]
	if s.Name != "claude_code.tool" || s.Kind != "client" || s.Status != "error" {
		t.Fatalf("span 字段不符: %+v", s)
	}
	if s.ParentSpanID != "0f0e0d0c0b0a0908" {
		t.Fatalf("ParentSpanID = %q", s.ParentSpanID)
	}
	if s.ServiceName != "cc" {
		t.Fatalf("ServiceName = %q, want cc", s.ServiceName)
	}
}

// Span proto 矩阵：双编码一致性。
func TestDecodeSpanProtoMatrix(t *testing.T) {
	jreq, err := DecodeTraces([]byte(`{"resourceSpans":[{"resource":{},"scopeSpans":[{"scope":{"name":"s"},`+
		`"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"n","kind":1}]}]}]}`),
		"application/json")
	if err != nil {
		t.Fatalf("前置解码: %v", err)
	}
	pb, merr := proto.Marshal(jreq)
	if merr != nil {
		t.Fatalf("marshal: %v", merr)
	}
	preq, derr := DecodeTraces(pb, "application/x-protobuf")
	if derr != nil {
		t.Fatalf("decode: %v", derr)
	}
	sj, sp := SpansFrom(jreq)[0], SpansFrom(preq)[0]
	if sj.Name != sp.Name || sj.TraceID != sp.TraceID || sj.SpanID != sp.SpanID {
		t.Fatalf("双编码解码结果不一致: json=%+v proto=%+v", sj, sp)
	}
}

// consumer 形状（ADR-0008）：接口实现编译级核。
type stubConsumer struct{}

func (stubConsumer) ConsumeLogs(context.Context, *collogspb.ExportLogsServiceRequest) error {
	return nil
}

func (stubConsumer) ConsumeMetrics(context.Context, *colmetricspb.ExportMetricsServiceRequest) error {
	return nil
}

func (stubConsumer) ConsumeTraces(context.Context, *coltracepb.ExportTraceServiceRequest) error {
	return nil
}

var _ Consumer = stubConsumer{}
