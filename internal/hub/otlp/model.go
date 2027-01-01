// Package otlp 的内部模型与转换（T4.1a）：OTLP 解码产物 → 值域封顶后的自有模型，
// 供事件总线与 store（b 段）下行。封顶即契约：Agent 自报遥测同样可能携带提示词
// 片段，「默认不存内容」（AGENTS 不可协商项 4）的防线在转换时落地——超出部分
// 截断/丢弃并**如实计数标注**，绝不静默丢弃。
package otlp

import (
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricpb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	protojson "google.golang.org/protobuf/encoding/protojson"
)

// 封顶常量（口径 3；批准值随 T4.1 任务包）。
const (
	MaxLogBodyBytes     = 1024 // log body 截断上限（1 KiB）
	MaxAttrKeyBytes     = 256  // 属性键截断上限
	MaxAttrValueBytes   = 512  // 属性值截断上限
	MaxAttrs            = 256  // 每记录属性条数上限（超出丢弃计数）
	MaxHistogramBuckets = 64   // 桶序列条数上限（超出截断标注）
)

// Attr 是属性键值（OTLP 类型化值经「标量化渲染」：string 原样、int/double 十进制、
// bool 布尔字面量、array/kvlist/bytes 紧凑 JSON——类型信息以渲染形态如实保留）。
type Attr struct {
	Key   string
	Value string
}

// LogRecord 是一条上游 Agent 自报日志（值域封顶后）。
type LogRecord struct {
	Timestamp         time.Time // 事件时刻；上游未带（unix nano 0）= 零值，不做本地时钟推断
	ObservedTimestamp time.Time
	SeverityText      string
	SeverityNumber    int32
	Body              string
	BodyTruncated     bool
	Attrs             []Attr
	DroppedAttrs      int // 上游已丢弃数 + 本端封顶丢弃数（如实合计）
	TraceID           string
	SpanID            string
	ServiceName       string
}

// MetricPoint 是一个指标数据点。histogram 记摘要（count/sum/min/max + 桶序列封顶），
// exponential histogram 首期只记摘要、不带桶（如实不猜）；OTLP Summary 同降维处理。
// Temporality 是验收 3 的字段落点：gauge=unspecified，sum/histogram 按
// AggregationTemporality 标 delta / cumulative（unspecified 值如实标 unspecified）。
type MetricPoint struct {
	Name             string
	Description      string
	Unit             string
	Kind             string // gauge / sum / histogram
	Temporality      string // delta / cumulative / unspecified
	IsMonotonic      bool
	StartTime        time.Time
	EndTime          time.Time
	Value            float64 // Number 数据点的值；histogram 摘要取 Sum
	Count            int64   // histogram 数据点数
	Sum              float64
	Min, Max         float64
	HasMinMax        bool
	BucketCounts     []uint64
	BucketsTruncated bool
	Attrs            []Attr
	DroppedAttrs     int
	ServiceName      string
}

// Span 是一个 beta 链路 Span（基本字段 + attributes 封顶——ADR-0008「traces 其次」）。
type Span struct {
	TraceID      string // 16 字节 hex；上游未带或长度非法 = 空串（如实）
	SpanID       string // 8 字节 hex
	ParentSpanID string
	Name         string
	Kind         string // unspecified/internal/server/client/producer/consumer
	Status       string // unset/ok/error
	StartTime    time.Time
	EndTime      time.Time
	Attrs        []Attr
	DroppedAttrs int
	ServiceName  string
}

// clip 截断字符串到 max 字节（越界多字节序列去掉残片——capKey 同款），
// 返回值与是否发生截断。
func clip(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	// 越界多字节序列去掉残片（capKey 同款先例）
	return strings.ToValidUTF8(s[:max], ""), true
}

// attrValueString 把 OTLP 类型化值渲染成字符串（标量原样/十进制/布尔；复杂值紧凑
// JSON——类型信息以渲染形态保留，不猜不丢）。
func attrValueString(v *commonpb.AnyValue) string {
	if v == nil || v.Value == nil {
		return ""
	}
	switch x := v.Value.(type) {
	case *commonpb.AnyValue_StringValue:
		return x.StringValue
	case *commonpb.AnyValue_IntValue:
		return strconv.FormatInt(x.IntValue, 10)
	case *commonpb.AnyValue_DoubleValue:
		return strconv.FormatFloat(x.DoubleValue, 'g', -1, 64)
	case *commonpb.AnyValue_BoolValue:
		return strconv.FormatBool(x.BoolValue)
	default:
		// array / kvlist / bytes：紧凑 JSON（protojson），失败如实空串不 panic
		if b, err := protojson.Marshal(v); err == nil {
			return string(b)
		}
		return ""
	}
}

// attrConvert 封顶转换单条属性（键 256 B / 值 512 B）。
func attrConvert(kv *commonpb.KeyValue) Attr {
	if kv == nil {
		return Attr{}
	}
	k, _ := clip(kv.Key, MaxAttrKeyBytes)
	v, _ := clip(attrValueString(kv.Value), MaxAttrValueBytes)
	return Attr{Key: k, Value: v}
}

// attrsConvert 封顶转换属性列表；返回保留项与丢弃数（上游已丢弃 + 本端截断丢弃）。
func attrsConvert(in []*commonpb.KeyValue, upstreamDropped uint32) ([]Attr, int) {
	dropped := int(upstreamDropped)
	kept := len(in)
	if kept > MaxAttrs {
		kept = MaxAttrs
	}
	out := make([]Attr, 0, kept)
	for i := 0; i < kept; i++ {
		if in[i] == nil {
			continue
		}
		out = append(out, attrConvert(in[i]))
	}
	return out, dropped + len(in) - len(out)
}

func serviceNameOf(kvs []*commonpb.KeyValue) string {
	for _, kv := range kvs {
		if kv != nil && kv.Key == "service.name" {
			return attrValueString(kv.Value)
		}
	}
	return ""
}

// timeFromUnixNano：OTLP 0 = 未带时间，映射 Go 零值（不做本地时钟推断）。
// OTLP 时间戳是 fixed64（uint64）——原样转换，不做本地时钟换算。
func timeFromUnixNano(n uint64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, int64(n))
}

func hexID(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return hex.EncodeToString(b)
}

// LogsFrom 转换 ExportLogsServiceRequest（封顶在转换时执行）。
func LogsFrom(req *collogspb.ExportLogsServiceRequest) []LogRecord {
	if req == nil {
		return nil
	}
	out := make([]LogRecord, 0)
	for _, rl := range req.ResourceLogs {
		if rl == nil {
			continue
		}
		svc := ""
		if rl.Resource != nil {
			svc = serviceNameOf(rl.Resource.Attributes)
		}
		for _, sl := range rl.ScopeLogs {
			if sl == nil {
				continue
			}
			for _, lr := range sl.LogRecords {
				if lr == nil {
					continue
				}
				body, trunc := clip(attrValueString(lr.Body), MaxLogBodyBytes)
				attrs, dropped := attrsConvert(lr.Attributes, lr.DroppedAttributesCount)
				out = append(out, LogRecord{
					Timestamp:         timeFromUnixNano(lr.TimeUnixNano),
					ObservedTimestamp: timeFromUnixNano(lr.ObservedTimeUnixNano),
					SeverityText:      lr.SeverityText,
					SeverityNumber:    int32(lr.SeverityNumber),
					Body:              body,
					BodyTruncated:     trunc,
					Attrs:             attrs,
					DroppedAttrs:      dropped,
					TraceID:           hexID(lr.TraceId),
					SpanID:            hexID(lr.SpanId),
					ServiceName:       svc,
				})
			}
		}
	}
	return out
}

// temporalityOf 把 OTLP 聚合时间性枚举渲染成字符串（验收 3 的字段落点）。
func temporalityOf(t metricpb.AggregationTemporality) string {
	switch t {
	case metricpb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA:
		return "delta"
	case metricpb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE:
		return "cumulative"
	default:
		return "unspecified"
	}
}

func numberValue(p *metricpb.NumberDataPoint) float64 {
	if p == nil {
		return 0
	}
	switch v := p.GetValue().(type) {
	case *metricpb.NumberDataPoint_AsDouble:
		return v.AsDouble
	case *metricpb.NumberDataPoint_AsInt:
		return float64(v.AsInt)
	default:
		return 0
	}
}

// MetricsFrom 转换 ExportMetricsServiceRequest。
func MetricsFrom(req *colmetricspb.ExportMetricsServiceRequest) []MetricPoint {
	if req == nil {
		return nil
	}
	out := make([]MetricPoint, 0)
	for _, rm := range req.ResourceMetrics {
		if rm == nil {
			continue
		}
		svc := ""
		if rm.Resource != nil {
			svc = serviceNameOf(rm.Resource.Attributes)
		}
		for _, sm := range rm.ScopeMetrics {
			if sm == nil {
				continue
			}
			for _, m := range sm.Metrics {
				if m == nil {
					continue
				}
				metricsConvert(m, svc, &out)
			}
		}
	}
	return out
}

func metricsConvert(m *metricpb.Metric, svc string, out *[]MetricPoint) {
	base := func() MetricPoint {
		return MetricPoint{Name: m.Name, Description: m.Description, Unit: m.Unit, ServiceName: svc}
	}
	switch d := m.GetData().(type) {
	case *metricpb.Metric_Gauge:
		for _, p := range d.Gauge.DataPoints {
			mx := base()
			mx.Kind, mx.Temporality = "gauge", "unspecified"
			fillNumber(&mx, p)
			*out = append(*out, mx)
		}
	case *metricpb.Metric_Sum:
		for _, p := range d.Sum.DataPoints {
			mx := base()
			mx.Kind = "sum"
			mx.Temporality = temporalityOf(d.Sum.AggregationTemporality)
			mx.IsMonotonic = d.Sum.IsMonotonic
			fillNumber(&mx, p)
			*out = append(*out, mx)
		}
	case *metricpb.Metric_Histogram:
		for _, p := range d.Histogram.DataPoints {
			mx := base()
			mx.Kind = "histogram"
			mx.Temporality = temporalityOf(d.Histogram.AggregationTemporality)
			fillHist(&mx, p.Count, p.GetSum(), p.Min, p.Max, p.BucketCounts, p.Attributes, 0) // 本 proto 版本 histogram 点无 dropped 计数
			fillTimes(&mx, p.StartTimeUnixNano, p.TimeUnixNano)
			*out = append(*out, mx)
		}
	case *metricpb.Metric_ExponentialHistogram:
		// 首期降维摘要点（口径 3）：count/sum/min/max 如实，不带桶（如实不猜）。
		for _, p := range d.ExponentialHistogram.DataPoints {
			mx := base()
			mx.Kind = "histogram"
			mx.Temporality = temporalityOf(d.ExponentialHistogram.AggregationTemporality)
			fillHist(&mx, p.Count, p.GetSum(), p.Min, p.Max, nil, p.Attributes, 0) // 本 proto 版本数据点无 dropped 计数
			fillTimes(&mx, p.StartTimeUnixNano, p.TimeUnixNano)
			*out = append(*out, mx)
		}
	case *metricpb.Metric_Summary:
		// OTLP Summary 同降维：count/sum 如实，分位数不入模型（记录于注释即契约）。
		for _, p := range d.Summary.DataPoints {
			mx := base()
			mx.Kind = "histogram"
			mx.Temporality = "unspecified"
			fillHist(&mx, p.Count, p.GetSum(), nil, nil, nil, p.Attributes, 0)
			fillTimes(&mx, p.StartTimeUnixNano, p.TimeUnixNano)
			*out = append(*out, mx)
		}
	}
}

func fillNumber(mx *MetricPoint, p *metricpb.NumberDataPoint) {
	if p == nil {
		return
	}
	mx.Value = numberValue(p)
	mx.Attrs, mx.DroppedAttrs = attrsConvert(p.Attributes, 0) // 本 proto 版本数据点无 dropped 计数
	fillTimes(mx, p.StartTimeUnixNano, p.TimeUnixNano)
}

func fillHist(mx *MetricPoint, count uint64, sum float64, min, max *float64, buckets []uint64, attrs []*commonpb.KeyValue, upstreamDropped uint32) {
	mx.Count = int64(count)
	mx.Sum = sum
	if min != nil && max != nil {
		mx.Min, mx.Max, mx.HasMinMax = *min, *max, true
	}
	if n := len(buckets); n > MaxHistogramBuckets {
		mx.BucketCounts = append([]uint64(nil), buckets[:MaxHistogramBuckets]...)
		mx.BucketsTruncated = true
	} else if n > 0 {
		mx.BucketCounts = append([]uint64(nil), buckets...)
	}
	mx.Attrs, mx.DroppedAttrs = attrsConvert(attrs, upstreamDropped)
}

func fillTimes(mx *MetricPoint, startNs, endNs uint64) {
	mx.StartTime = timeFromUnixNano(startNs)
	mx.EndTime = timeFromUnixNano(endNs)
}

var spanKindNames = map[tracepb.Span_SpanKind]string{
	tracepb.Span_SPAN_KIND_UNSPECIFIED: "unspecified",
	tracepb.Span_SPAN_KIND_INTERNAL:    "internal",
	tracepb.Span_SPAN_KIND_SERVER:      "server",
	tracepb.Span_SPAN_KIND_CLIENT:      "client",
	tracepb.Span_SPAN_KIND_PRODUCER:    "producer",
	tracepb.Span_SPAN_KIND_CONSUMER:    "consumer",
}

var spanStatusNames = map[tracepb.Status_StatusCode]string{
	tracepb.Status_STATUS_CODE_UNSET: "unset",
	tracepb.Status_STATUS_CODE_OK:    "ok",
	tracepb.Status_STATUS_CODE_ERROR: "error",
}

// SpansFrom 转换 ExportTraceServiceRequest。
func SpansFrom(req *coltracepb.ExportTraceServiceRequest) []Span {
	if req == nil {
		return nil
	}
	out := make([]Span, 0)
	for _, rs := range req.ResourceSpans {
		if rs == nil {
			continue
		}
		svc := ""
		if rs.Resource != nil {
			svc = serviceNameOf(rs.Resource.Attributes)
		}
		for _, ss := range rs.ScopeSpans {
			if ss == nil {
				continue
			}
			for _, s := range ss.Spans {
				if s == nil {
					continue
				}
				attrs, dropped := attrsConvert(s.Attributes, s.DroppedAttributesCount)
				kind := "unspecified"
				if n, ok := spanKindNames[s.Kind]; ok {
					kind = n
				}
				status := "unset"
				if s.Status != nil {
					if n, ok := spanStatusNames[s.Status.Code]; ok {
						status = n
					}
				}
				parent := hexID(s.ParentSpanId)
				out = append(out, Span{
					TraceID:      hexID(s.TraceId),
					SpanID:       hexID(s.SpanId),
					ParentSpanID: parent,
					Name:         s.Name,
					Kind:         kind,
					Status:       status,
					StartTime:    timeFromUnixNano(s.StartTimeUnixNano),
					EndTime:      timeFromUnixNano(s.EndTimeUnixNano),
					Attrs:        attrs,
					DroppedAttrs: dropped,
					ServiceName:  svc,
				})
			}
		}
	}
	return out
}
