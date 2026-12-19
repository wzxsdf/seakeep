package anthropic

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/wzxsdf/seakeep/internal/sse"
)

// 流完整性异常（经 fmt.Errorf %w 包装返回，errors.Is 判断）。识别它们是为了
// 量化「上游断流 / 畸形流」实验的效果（设计 §6.4），不是转发路径的错误。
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

// StreamKind 是归一化事件类别，取值与线上 event 名一致；未知类型归 StreamUnknown（开放集合）。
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

// delta 类别；DeltaUnknown 容忍上游新增的 delta 类型（开放集合，不报错）。
const (
	DeltaText      DeltaKind = "text"
	DeltaThinking  DeltaKind = "thinking"
	DeltaSignature DeltaKind = "signature"
	DeltaInputJSON DeltaKind = "input_json"
	DeltaCitations DeltaKind = "citations"
	DeltaUnknown   DeltaKind = "unknown"
)

// StreamEvent 是归一化后的流事件：已知载荷抽成字段，未知类型原样保留名字。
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
	DeltaType   string // delta.type 原样，恒填充（未知类型时供排查）
	Text        string // text_delta / thinking_delta / signature_delta
	PartialJSON []byte // input_json_delta 的分片

	// message_delta
	StopReason string
	Usage      Usage

	// error
	ErrType    string
	ErrMessage string
}

// Usage 是 token 用量；cache_write 细分 5m/1h 两档（docs/facts.md 2026-12-07）。
type Usage struct {
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	CacheWrite5m    int64
	CacheWrite1h    int64
}

// usageJSON 是 Anthropic 流事件里 usage 对象的形状：cache_creation 既可能是
// 嵌套对象（5m/1h 细分）也可能是扁平字段（旧口径），两者都收。
type usageJSON struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheCreation            *struct {
		Ephemeral5m int64 `json:"ephemeral_5m_input_tokens"`
		Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation,omitempty"`
}

func (u usageJSON) usage() Usage {
	out := Usage{
		InputTokens:     u.InputTokens,
		OutputTokens:    u.OutputTokens,
		CacheReadTokens: u.CacheReadInputTokens,
	}
	switch {
	case u.CacheCreation != nil:
		out.CacheWrite5m, out.CacheWrite1h = u.CacheCreation.Ephemeral5m, u.CacheCreation.Ephemeral1h
	default:
		out.CacheWrite5m = u.CacheCreationInputTokens
	}
	return out
}

// NormalizeEvent 把 SSE 事件归一化为 StreamEvent。已知事件类型的 data 必须是合法
// JSON（否则报错——转发不受影响，这里只影响遥测侧）；未知事件与未知 delta 归
// Unknown/DeltaUnknown，只记原名，不报错（开放集合）。
func NormalizeEvent(ev sse.Event) (StreamEvent, error) {
	out := StreamEvent{EventType: ev.Type}
	switch ev.Type {
	case "ping":
		out.Kind = StreamPing
		if err := json.Unmarshal(ev.Data, &struct{}{}); err != nil {
			return out, fmt.Errorf("anthropic: 归一化 %s 失败：%w", ev.Type, err)
		}
	case "message_stop":
		out.Kind = StreamMessageStop
		if err := json.Unmarshal(ev.Data, &struct{}{}); err != nil {
			return out, fmt.Errorf("anthropic: 归一化 %s 失败：%w", ev.Type, err)
		}
	case "message_start":
		out.Kind = StreamMessageStart
		var v struct {
			Message struct {
				ID    string    `json:"id"`
				Model string    `json:"model"`
				Usage usageJSON `json:"usage"`
			} `json:"message"`
		}
		if err := json.Unmarshal(ev.Data, &v); err != nil {
			return out, fmt.Errorf("anthropic: 归一化 %s 失败：%w", ev.Type, err)
		}
		out.MessageID, out.Model, out.Usage = v.Message.ID, v.Message.Model, v.Message.Usage.usage()
	case "content_block_start":
		out.Kind = StreamContentBlockStart
		var v struct {
			Index        int `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
		}
		if err := json.Unmarshal(ev.Data, &v); err != nil {
			return out, fmt.Errorf("anthropic: 归一化 %s 失败：%w", ev.Type, err)
		}
		out.Index, out.BlockType, out.ToolUseID, out.ToolName =
			v.Index, v.ContentBlock.Type, v.ContentBlock.ID, v.ContentBlock.Name
	case "content_block_delta":
		out.Kind = StreamContentBlockDelta
		var v struct {
			Index int `json:"index"`
			Delta struct {
				Type      string `json:"type"`
				Text      string `json:"text"`
				Thinking  string `json:"thinking"`
				Signature string `json:"signature"`
				// partial_json 是任意形状的 JSON 文本片段，不能声明成 []byte
				// （encoding/json 会按 base64 解码），收成 string 再转字节。
				PartialStr string `json:"partial_json"`
			} `json:"delta"`
		}
		if err := json.Unmarshal(ev.Data, &v); err != nil {
			return out, fmt.Errorf("anthropic: 归一化 %s 失败：%w", ev.Type, err)
		}
		out.Index, out.DeltaType = v.Index, v.Delta.Type
		switch v.Delta.Type {
		case "text_delta":
			out.DeltaKind, out.Text = DeltaText, v.Delta.Text
		case "thinking_delta":
			out.DeltaKind, out.Text = DeltaThinking, v.Delta.Thinking
		case "signature_delta":
			out.DeltaKind, out.Text = DeltaSignature, v.Delta.Signature
		case "input_json_delta":
			out.DeltaKind, out.PartialJSON = DeltaInputJSON, []byte(v.Delta.PartialStr)
		case "citations_delta":
			out.DeltaKind = DeltaCitations
		default:
			out.DeltaKind = DeltaUnknown
		}
	case "content_block_stop":
		out.Kind = StreamContentBlockStop
		var v struct {
			Index int `json:"index"`
		}
		if err := json.Unmarshal(ev.Data, &v); err != nil {
			return out, fmt.Errorf("anthropic: 归一化 %s 失败：%w", ev.Type, err)
		}
		out.Index = v.Index
	case "message_delta":
		out.Kind = StreamMessageDelta
		var v struct {
			Delta struct {
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
			Usage usageJSON `json:"usage"`
		}
		if err := json.Unmarshal(ev.Data, &v); err != nil {
			return out, fmt.Errorf("anthropic: 归一化 %s 失败：%w", ev.Type, err)
		}
		out.StopReason, out.Usage = v.Delta.StopReason, v.Usage.usage()
	case "error":
		out.Kind = StreamError
		var v struct {
			Error *struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(ev.Data, &v); err != nil {
			return out, fmt.Errorf("anthropic: 归一化 %s 失败：%w", ev.Type, err)
		}
		if v.Error != nil {
			out.ErrType, out.ErrMessage = v.Error.Type, v.Error.Message
		}
	default:
		out.Kind = StreamUnknown // 开放集合：未知事件只记原名
	}
	return out, nil
}

// StreamAssembler 按 index 累积流内容，供遥测与实验报告核对（单 goroutine 使用，
// 与流式泵同一读取方）。异常是「记录」而非「中止」：网关照常转发字节。
type StreamAssembler struct {
	usage      Usage
	stopReason string
	sawStop    bool
	nextIndex  int
	open       map[int]*BlockSummary
	blocks     []BlockSummary // 已关闭的块，按到达顺序；Finish 时按 index 排序
	anomalies  []error
}

// NewStreamAssembler 构造装配器。
func NewStreamAssembler() *StreamAssembler {
	return &StreamAssembler{open: make(map[int]*BlockSummary)}
}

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
	Blocks     []BlockSummary // 按 index 升序
	Anomalies  []error
}

// Observe 观察一个归一化事件。index 乱序、未打开块的 delta/stop 记为异常但不中断。
func (a *StreamAssembler) Observe(ev StreamEvent) {
	switch ev.Kind {
	case StreamMessageStart:
		mergeUsage(&a.usage, ev.Usage)
	case StreamMessageDelta:
		if ev.StopReason != "" {
			a.stopReason = ev.StopReason
		}
		mergeUsage(&a.usage, ev.Usage)
	case StreamMessageStop:
		a.sawStop = true
	case StreamContentBlockStart:
		if a.open[ev.Index] != nil {
			a.disorder(ev.Index, "重复 start")
			return
		}
		if ev.Index != a.nextIndex {
			a.disorder(ev.Index, "跳号")
		}
		a.open[ev.Index] = &BlockSummary{
			Index: ev.Index, BlockType: ev.BlockType,
			ToolUseID: ev.ToolUseID, ToolName: ev.ToolName,
		}
		if ev.Index >= a.nextIndex {
			a.nextIndex = ev.Index + 1
		}
	case StreamContentBlockDelta:
		b := a.open[ev.Index]
		if b == nil {
			a.disorder(ev.Index, "delta 指向未打开的块")
			return
		}
		switch ev.DeltaKind {
		case DeltaText:
			b.Text += ev.Text
		case DeltaThinking:
			b.Thinking += ev.Text
		case DeltaSignature:
			b.Signature += ev.Text
		case DeltaInputJSON:
			b.ToolJSON = append(b.ToolJSON, ev.PartialJSON...)
		case DeltaCitations, DeltaUnknown:
			// citations 载荷不累积；未知 delta 记名即可（开放集合）。
		}
	case StreamContentBlockStop:
		b := a.open[ev.Index]
		if b == nil {
			a.disorder(ev.Index, "stop 指向未打开的块")
			return
		}
		delete(a.open, ev.Index)
		if b.BlockType == "tool_use" {
			if len(b.ToolJSON) == 0 {
				a.anomalies = append(a.anomalies, fmt.Errorf("%w: index %d（%s）", ErrToolUseWithoutCall, ev.Index, b.ToolName))
			} else {
				b.ToolJSONValid = json.Valid(b.ToolJSON)
				if !b.ToolJSONValid {
					a.anomalies = append(a.anomalies, fmt.Errorf("%w: index %d", ErrInvalidToolJSON, ev.Index))
				}
			}
		}
		a.blocks = append(a.blocks, *b)
	}
}

// mergeUsage 只用非零字段覆盖：message_start 与 message_delta 的 usage 都是
// 「各自的累计值」，缺失字段不应抹掉先前事件的值。装配器与响应元事实采集
// （response.go）共用这一条规则——包级函数即「同源」的落点。
func mergeUsage(dst *Usage, u Usage) {
	if u.InputTokens != 0 {
		dst.InputTokens = u.InputTokens
	}
	if u.OutputTokens != 0 {
		dst.OutputTokens = u.OutputTokens
	}
	if u.CacheReadTokens != 0 {
		dst.CacheReadTokens = u.CacheReadTokens
	}
	if u.CacheWrite5m != 0 {
		dst.CacheWrite5m = u.CacheWrite5m
	}
	if u.CacheWrite1h != 0 {
		dst.CacheWrite1h = u.CacheWrite1h
	}
}

func (a *StreamAssembler) disorder(index int, why string) {
	a.anomalies = append(a.anomalies, fmt.Errorf("%w: index %d（%s）", ErrIndexDisorder, index, why))
}

// Finish 结束装配并返回摘要。之后继续 Observe 未定义行为——装配器是一次性视角。
func (a *StreamAssembler) Finish() StreamSummary {
	if !a.sawStop {
		a.anomalies = append(a.anomalies, ErrMissingMessageStop)
	}
	for _, b := range a.open { // 到流尾仍未关闭的块也进摘要，供排查断流
		a.blocks = append(a.blocks, *b)
	}
	clear(a.open)
	sort.Slice(a.blocks, func(i, j int) bool { return a.blocks[i].Index < a.blocks[j].Index })
	return StreamSummary{StopReason: a.stopReason, Usage: a.usage, Blocks: a.blocks, Anomalies: a.anomalies}
}
