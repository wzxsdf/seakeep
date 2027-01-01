// OTLP 解码（T4.1a）：三信号 × 双编码（protobuf / JSON）→ collector 请求结构。
// 纯函数、零共享可变态——每请求独立解码，非法体返回 ErrInvalid（调用方映射 400）
// 且不影响后续请求（验收 4）。Content-Type 未知返回 ErrUnsupportedContentType
// （调用方映射 415）。
package otlp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	protojson "google.golang.org/protobuf/encoding/protojson"
	proto "google.golang.org/protobuf/proto"
)

// ErrInvalid 是非法请求体的统一错误（errors.Is 判定；调用方映射 400）。消息不含
// 请求体内容（密钥不落地的精神延伸）。
var ErrInvalid = errors.New("otlp: 非法请求体")

// ErrUnsupportedContentType 是不支持的编码（调用方映射 415）。
var ErrUnsupportedContentType = errors.New("otlp: 不支持的 Content-Type")

// OTLP/HTTP 的两种编码（ADR-0008）。
const (
	ContentTypeProtobuf = "application/x-protobuf"
	ContentTypeJSON     = "application/json"
)

// Consumer 是 OTLP 信号的消费接口（ADR-0008：形状对齐 Collector 的 consumer——
// 方法集与错误语义对齐，参数为本仓采用的 proto 请求类型；将来换内嵌
// otlpreceiver 时在此接口后替换实现）。返回错误 = 丢弃计数，绝不重试排队
// （遥测绝不影响请求——ADR-0010 同界）。
type Consumer interface {
	ConsumeLogs(ctx context.Context, req *collogspb.ExportLogsServiceRequest) error
	ConsumeMetrics(ctx context.Context, req *colmetricspb.ExportMetricsServiceRequest) error
	ConsumeTraces(ctx context.Context, req *coltracepb.ExportTraceServiceRequest) error
}

// normCT 归一 Content-Type（去参数、小写）；未知编码返回 ErrUnsupportedContentType。
func normCT(ct string) (string, error) {
	mt := ct
	if i := strings.IndexByte(mt, ';'); i >= 0 {
		mt = mt[:i]
	}
	mt = strings.ToLower(strings.TrimSpace(mt))
	switch mt {
	case ContentTypeProtobuf, ContentTypeJSON:
		return mt, nil
	default:
		return "", ErrUnsupportedContentType
	}
}

// unmarshalInto 按 Content-Type 解码。JSON 走 protojson 且 DiscardUnknown——新字段
// 不炸旧接收端（版本前向兼容：Agent SDK 升级先于网关是常态）。
func unmarshalInto(m proto.Message, body []byte, mt string) error {
	if mt == ContentTypeProtobuf {
		return proto.Unmarshal(body, m)
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(body, m)
}

func decodeInto(m proto.Message, body []byte, contentType string) error {
	mt, err := normCT(contentType)
	if err != nil {
		return err
	}
	if err := unmarshalInto(m, body, mt); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return nil
}

// DecodeLogs 解码 logs 导出请求（验收 4 的 400 形态在此分层）。
func DecodeLogs(body []byte, contentType string) (*collogspb.ExportLogsServiceRequest, error) {
	req := &collogspb.ExportLogsServiceRequest{}
	if err := decodeInto(req, body, contentType); err != nil {
		return nil, err
	}
	return req, nil
}

// DecodeMetrics 解码 metrics 导出请求。
func DecodeMetrics(body []byte, contentType string) (*colmetricspb.ExportMetricsServiceRequest, error) {
	req := &colmetricspb.ExportMetricsServiceRequest{}
	if err := decodeInto(req, body, contentType); err != nil {
		return nil, err
	}
	return req, nil
}

// DecodeTraces 解码 traces 导出请求（collector 子包为 trace/v1 单数——路径事实）。
func DecodeTraces(body []byte, contentType string) (*coltracepb.ExportTraceServiceRequest, error) {
	req := &coltracepb.ExportTraceServiceRequest{}
	if err := decodeInto(req, body, contentType); err != nil {
		return nil, err
	}
	return req, nil
}
