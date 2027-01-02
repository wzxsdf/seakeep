// OTLP Consumer 的总线桥接（T4.1b）：解码模型 → telemetry 事件 → store v4 三表。
// Publish 永不失败（ADR-0010：满了丢弃计数）——ConsumeXxx 因此恒返回 nil，
// 「遥测绝不影响请求」在本层兑现为「接收端不向 Agent 报错」。
package otlp

import (
	"context"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// busConsumer 是 Consumer 的总线实现（serve 装配注入；测试可换成记录用 stub）。
type busConsumer struct {
	bus *telemetry.Bus
}

// NewBusConsumer 构造桥接 Consumer。bus 为 nil 时各方法退化为空操作
// （otlpListen 关闭形态不会走到这里——装配层只在启用时构造）。
func NewBusConsumer(bus *telemetry.Bus) Consumer {
	return busConsumer{bus: bus}
}

func attrsToTelemetry(in []Attr) []telemetry.OtlpAttr {
	if len(in) == 0 {
		return nil
	}
	out := make([]telemetry.OtlpAttr, 0, len(in))
	for _, a := range in {
		out = append(out, telemetry.OtlpAttr{Key: a.Key, Value: a.Value})
	}
	return out
}

func (c busConsumer) ConsumeLogs(_ context.Context, req *collogspb.ExportLogsServiceRequest) error {
	if c.bus == nil || req == nil {
		return nil
	}
	now := time.Now()
	for _, r := range LogsFrom(req) {
		c.bus.Publish(telemetry.Event{
			Kind: telemetry.KindOtlpLog,
			Time: now,
			OtlpLog: &telemetry.OtlpLogRecord{
				Ts:             r.Timestamp.UnixNano(),
				ObservedTs:     r.ObservedTimestamp.UnixNano(),
				SeverityText:   r.SeverityText,
				SeverityNumber: r.SeverityNumber,
				Body:           r.Body,
				BodyTruncated:  r.BodyTruncated,
				Attrs:          attrsToTelemetry(r.Attrs),
				DroppedAttrs:   r.DroppedAttrs,
				TraceID:        r.TraceID,
				SpanID:         r.SpanID,
				ServiceName:    r.ServiceName,
			},
		})
	}
	return nil
}

func (c busConsumer) ConsumeMetrics(_ context.Context, req *colmetricspb.ExportMetricsServiceRequest) error {
	if c.bus == nil || req == nil {
		return nil
	}
	now := time.Now()
	for _, p := range MetricsFrom(req) {
		c.bus.Publish(telemetry.Event{
			Kind: telemetry.KindOtlpMetric,
			Time: now,
			OtlpMetric: &telemetry.OtlpMetricPoint{
				Name:             p.Name,
				Description:      p.Description,
				Unit:             p.Unit,
				Kind:             p.Kind,
				Temporality:      p.Temporality,
				IsMonotonic:      p.IsMonotonic,
				StartTs:          p.StartTime.UnixNano(),
				Ts:               p.EndTime.UnixNano(),
				Value:            p.Value,
				Count:            p.Count,
				Sum:              p.Sum,
				Min:              p.Min,
				Max:              p.Max,
				HasMinMax:        p.HasMinMax,
				BucketCounts:     p.BucketCounts,
				BucketsTruncated: p.BucketsTruncated,
				Attrs:            attrsToTelemetry(p.Attrs),
				ServiceName:      p.ServiceName,
			},
		})
	}
	return nil
}

func (c busConsumer) ConsumeTraces(_ context.Context, req *coltracepb.ExportTraceServiceRequest) error {
	if c.bus == nil || req == nil {
		return nil
	}
	now := time.Now()
	for _, s := range SpansFrom(req) {
		c.bus.Publish(telemetry.Event{
			Kind: telemetry.KindOtlpSpan,
			Time: now,
			OtlpSpan: &telemetry.OtlpSpanRecord{
				Ts:           s.StartTime.UnixNano(),
				StartTs:      s.StartTime.UnixNano(),
				EndTs:        s.EndTime.UnixNano(),
				TraceID:      s.TraceID,
				SpanID:       s.SpanID,
				ParentSpanID: s.ParentSpanID,
				Name:         s.Name,
				Kind:         s.Kind,
				Status:       s.Status,
				Attrs:        attrsToTelemetry(s.Attrs),
				DroppedAttrs: s.DroppedAttrs,
				ServiceName:  s.ServiceName,
			},
		})
	}
	return nil
}
