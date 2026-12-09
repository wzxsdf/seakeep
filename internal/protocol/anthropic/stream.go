package anthropic

import (
	"errors"

	"github.com/wzxsdf/seakeep/internal/sse"
)

// 流完整性异常（经 fmt.Errorf %w 包装返回，errors.Is 判断；设计 §6.4 / T1.2）。
var (
	// ErrMissingMessageStop 流在 message_stop 之前结束。
	ErrMissingMessageStop = errors.New("anthropic: 流缺少 message_stop")
	// ErrToolUseWithoutCall 声明了 tool_use 块但没有收到任何工具入参。
	ErrToolUseWithoutCall = errors.New("anthropic: 声明 tool_use 却无工具入参")
	// ErrInvalidToolJSON 累积的工具入参不是合法 JSON。
	ErrInvalidToolJSON = errors.New("anthropic: 工具入参不是合法 JSON")
	// ErrIndexDisorder 内容块 index 乱序（重复、跳号、指向未打开的块）。
	ErrIndexDisorder = errors.New("anthropic: 内容块 index 乱序")
)

// StreamKind 是归一化事件类别，取值与线上 event 名一致；未知类型归 StreamUnknown。
type (
	StreamKind string
	DeltaKind  string
)

// 流事件类别（设计 §5 统一事件模型）。
const (
	StreamMessageStart      StreamKind = "message_start"
	StreamContentBlockStart StreamKind = "content_block_start"
	StreamContentBlockDelta StreamKind = "content_block_delta"
	StreamContentBlockStop  StreamKind = "content_block_stop"
	StreamMessageDelta      StreamKind = "message_delta"
	StreamMessageStop       StreamKind = "message_stop"
	StreamPing              StreamKind = "ping"
	StreamError             StreamKind = "error"
	StreamUnknown           StreamKind = "unknown"
)

// delta 类别。
const (
	DeltaText      DeltaKind = "text"
	DeltaThinking  DeltaKind = "thinking"
	DeltaSignature DeltaKind = "signature"
	DeltaInputJSON DeltaKind = "input_json"
	DeltaCitations DeltaKind = "citations"
	DeltaUnknown   DeltaKind = "unknown"
)

// StreamEvent 是归一化后的流事件：已知载荷抽成字段，未知 delta/event 类型原样保留
// 名字（开放集合），不报错。
type StreamEvent struct {
	Kind      StreamKind
	EventType string // 线上 event 名原样

	// message_start
	MessageID string
	Model     string

	// content_block_start / *_delta / *_stop
	Index     int
	BlockType string // content_block.type 原样
	ToolUseID string
	ToolName  string

	// content_block_delta
	DeltaKind   DeltaKind
	DeltaType   string // delta.type 原样（未知类型时供排查）
	Text        string // text_delta / thinking_delta / signature_delta
	PartialJSON []byte // input_json_delta 的分片

	// message_delta
	StopReason string
	Usage      Usage

	// error
	ErrType    string
	ErrMessage string
}

// Usage 是 token 用量；cache_write 细分 5m / 1h 两档（docs/facts.md 2026-12-07）。
type Usage struct {
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	CacheWrite5m    int64
	CacheWrite1h    int64
}

// NormalizeEvent 把 SSE 事件归一化为 StreamEvent。
func NormalizeEvent(ev sse.Event) (StreamEvent, error) {
	return StreamEvent{Kind: StreamUnknown, EventType: ev.Type}, nil // stub：红
}

// StreamAssembler 按 index 累积流内容（单 goroutine 使用，与流式泵同一读取方）。
type StreamAssembler struct{}

// NewStreamAssembler 构造装配器。
func NewStreamAssembler() *StreamAssembler { return &StreamAssembler{} }

// BlockSummary 是单个内容块的累积结果。
type BlockSummary struct {
	Index         int
	BlockType     string
	ToolUseID     string
	ToolName      string
	Text          string
	Thinking      string
	Signature     string
	ToolJSON      []byte
	ToolJSONValid bool
}

// StreamSummary 是 Finish 的装配结果。
type StreamSummary struct {
	StopReason string
	Usage      Usage
	Blocks     []BlockSummary
	Anomalies  []error
}

// Observe 观察一个事件。
func (a *StreamAssembler) Observe(ev StreamEvent) {}

// Finish 结束装配并返回摘要。
func (a *StreamAssembler) Finish() StreamSummary { return StreamSummary{} }
