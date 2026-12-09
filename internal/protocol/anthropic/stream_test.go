package anthropic

import (
	"errors"
	"math/rand"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/wzxsdf/seakeep/internal/sse"
)

// ev 是构造 sse.Event 的便捷函数。
func ev(typ, data string) sse.Event { return sse.Event{Type: typ, Data: []byte(data)} }

// TestNormalizeEvent 覆盖 §5 全部九类事件与 delta 归一化（验收 1）。
func TestNormalizeEvent(t *testing.T) {
	tests := []struct {
		name string
		in   sse.Event
		want StreamEvent
	}{
		{
			name: "message_start含细分cache用量",
			in: ev("message_start", `{"type":"message_start","message":{"id":"msg_1","model":"m",`+
				`"usage":{"input_tokens":10,"cache_read_input_tokens":3,`+
				`"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":1}}}}`),
			want: StreamEvent{
				Kind: StreamMessageStart, EventType: "message_start",
				MessageID: "msg_1", Model: "m",
				Usage: Usage{InputTokens: 10, CacheReadTokens: 3, CacheWrite5m: 2, CacheWrite1h: 1},
			},
		},
		{
			name: "message_start的cache_creation扁平字段",
			in: ev("message_start", `{"message":{"id":"msg_2","model":"m",`+
				`"usage":{"input_tokens":4,"cache_creation_input_tokens":7}}}`),
			want: StreamEvent{
				Kind: StreamMessageStart, EventType: "message_start",
				MessageID: "msg_2", Model: "m",
				Usage: Usage{InputTokens: 4, CacheWrite5m: 7},
			},
		},
		{
			name: "content_block_start文本块",
			in:   ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text"}}`),
			want: StreamEvent{Kind: StreamContentBlockStart, EventType: "content_block_start", Index: 0, BlockType: "text"},
		},
		{
			name: "content_block_start工具块",
			in: ev("content_block_start", `{"type":"content_block_start","index":1,`+
				`"content_block":{"type":"tool_use","id":"tu_1","name":"read_file"}}`),
			want: StreamEvent{
				Kind: StreamContentBlockStart, EventType: "content_block_start",
				Index: 1, BlockType: "tool_use", ToolUseID: "tu_1", ToolName: "read_file",
			},
		},
		{
			name: "text_delta",
			in:   ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`),
			want: StreamEvent{Kind: StreamContentBlockDelta, EventType: "content_block_delta", Index: 0, DeltaKind: DeltaText, DeltaType: "text_delta", Text: "hi"},
		},
		{
			name: "thinking_delta",
			in:   ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`),
			want: StreamEvent{Kind: StreamContentBlockDelta, EventType: "content_block_delta", Index: 0, DeltaKind: DeltaThinking, DeltaType: "thinking_delta", Text: "hmm"},
		},
		{
			name: "signature_delta",
			in:   ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`),
			want: StreamEvent{Kind: StreamContentBlockDelta, EventType: "content_block_delta", Index: 0, DeltaKind: DeltaSignature, DeltaType: "signature_delta", Text: "sig"},
		},
		{
			name: "input_json_delta",
			in:   ev("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\":1"}}`),
			want: StreamEvent{Kind: StreamContentBlockDelta, EventType: "content_block_delta", Index: 1, DeltaKind: DeltaInputJSON, DeltaType: "input_json_delta", PartialJSON: []byte(`{"a":1`)},
		},
		{
			name: "citations_delta",
			in:   ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"citations_delta","citation":{"type":"char_location"}}}`),
			want: StreamEvent{Kind: StreamContentBlockDelta, EventType: "content_block_delta", Index: 0, DeltaKind: DeltaCitations, DeltaType: "citations_delta"},
		},
		{
			name: "未知delta类型容错不报错开放集合",
			in:   ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"future_delta","x":1}}`),
			want: StreamEvent{Kind: StreamContentBlockDelta, EventType: "content_block_delta", Index: 0, DeltaKind: DeltaUnknown, DeltaType: "future_delta"},
		},
		{
			name: "content_block_stop",
			in:   ev("content_block_stop", `{"type":"content_block_stop","index":0}`),
			want: StreamEvent{Kind: StreamContentBlockStop, EventType: "content_block_stop", Index: 0},
		},
		{
			name: "message_delta含stop_reason与累计usage",
			in:   ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":11,"output_tokens":7}}`),
			want: StreamEvent{
				Kind: StreamMessageDelta, EventType: "message_delta",
				StopReason: "tool_use", Usage: Usage{InputTokens: 11, OutputTokens: 7},
			},
		},
		{
			name: "message_stop",
			in:   ev("message_stop", `{"type":"message_stop"}`),
			want: StreamEvent{Kind: StreamMessageStop, EventType: "message_stop"},
		},
		{
			name: "ping",
			in:   ev("ping", `{"type":"ping"}`),
			want: StreamEvent{Kind: StreamPing, EventType: "ping"},
		},
		{
			name: "流内error事件",
			in:   ev("error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`),
			want: StreamEvent{Kind: StreamError, EventType: "error", ErrType: "overloaded_error", ErrMessage: "Overloaded"},
		},
		{
			name: "未知事件类型容错保留原名",
			in:   ev("future_event", `{"type":"future_event","x":1}`),
			want: StreamEvent{Kind: StreamUnknown, EventType: "future_event"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeEvent(tt.in)
			if err != nil {
				t.Fatalf("NormalizeEvent 不应报错：%v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("StreamEvent 不符：\nwant %+v\ngot  %+v", tt.want, got)
			}
		})
	}
}

// TestNormalizeEvent_MalformedJSON 已知事件类型但 data 非法 JSON：归一化报错
// （转发不受影响——字节照原样走，这里只是遥测侧无法归一化）。
func TestNormalizeEvent_MalformedJSON(t *testing.T) {
	for _, in := range []sse.Event{
		ev("message_start", `{`),
		ev("content_block_delta", `{"index":0,"delta":}`),
		ev("ping", `not json`),
	} {
		if _, err := NormalizeEvent(in); err == nil {
			t.Fatalf("非法 JSON 的已知事件应报错：%s", in.Type)
		}
	}
}

// TestStreamAssembler_NormalFlow 正常流：文本/工具/思考三块、usage 累计、无异常。
func TestStreamAssembler_NormalFlow(t *testing.T) {
	a := NewStreamAssembler()
	seq := []sse.Event{
		ev("message_start", `{"message":{"id":"msg_1","model":"m","usage":{"input_tokens":10}}}`),
		ev("content_block_start", `{"index":0,"content_block":{"type":"text"}}`),
		ev("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"a"}}`),
		ev("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"b"}}`),
		ev("content_block_stop", `{"index":0}`),
		ev("content_block_start", `{"index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"f"}}`),
		ev("content_block_delta", `{"index":1,"delta":{"type":"input_json_delta","partial_json":"{\"x\":"}}`),
		ev("content_block_delta", `{"index":1,"delta":{"type":"input_json_delta","partial_json":"1}"}}`),
		ev("content_block_stop", `{"index":1}`),
		ev("content_block_start", `{"index":2,"content_block":{"type":"thinking"}}`),
		ev("content_block_delta", `{"index":2,"delta":{"type":"thinking_delta","thinking":"hmm"}}`),
		ev("content_block_delta", `{"index":2,"delta":{"type":"signature_delta","signature":"sig"}}`),
		ev("content_block_stop", `{"index":2}`),
		ev("message_delta", `{"delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7,"input_tokens":10}}`),
		ev("message_stop", `{"type":"message_stop"}`),
	}
	for _, e := range seq {
		nev, err := NormalizeEvent(e)
		if err != nil {
			t.Fatalf("NormalizeEvent(%s)：%v", e.Type, err)
		}
		a.Observe(nev)
	}
	s := a.Finish()
	if len(s.Anomalies) != 0 {
		t.Fatalf("正常流不应有异常：%v", s.Anomalies)
	}
	if s.StopReason != "tool_use" {
		t.Fatalf("stop_reason=%q，want tool_use", s.StopReason)
	}
	if s.Usage != (Usage{InputTokens: 10, OutputTokens: 7}) {
		t.Fatalf("usage 不符：%+v", s.Usage)
	}
	if len(s.Blocks) != 3 {
		t.Fatalf("块数=%d，want 3", len(s.Blocks))
	}
	if s.Blocks[0].Text != "ab" || s.Blocks[1].ToolName != "f" ||
		string(s.Blocks[1].ToolJSON) != `{"x":1}` || !s.Blocks[1].ToolJSONValid ||
		s.Blocks[2].Thinking != "hmm" || s.Blocks[2].Signature != "sig" {
		t.Fatalf("块累积不符：%+v", s.Blocks)
	}
}

// TestStreamAssembler_MissingMessageStop 流在 message_stop 之前结束：Finish 报缺帧异常。
func TestStreamAssembler_MissingMessageStop(t *testing.T) {
	a := NewStreamAssembler()
	for _, e := range []sse.Event{
		ev("message_start", `{"message":{"id":"m","model":"x"}}`),
		ev("content_block_start", `{"index":0,"content_block":{"type":"text"}}`),
		ev("content_block_stop", `{"index":0}`),
	} {
		nev, err := NormalizeEvent(e)
		if err != nil {
			t.Fatalf("NormalizeEvent：%v", err)
		}
		a.Observe(nev)
	}
	s := a.Finish()
	if len(s.Anomalies) != 1 || !errors.Is(s.Anomalies[0], ErrMissingMessageStop) {
		t.Fatalf("应恰有 ErrMissingMessageStop 一个异常：%v", s.Anomalies)
	}
}

// TestStreamAssembler_ToolUseWithoutCall 声明 tool_use 却没有任何入参 delta。
func TestStreamAssembler_ToolUseWithoutCall(t *testing.T) {
	a := NewStreamAssembler()
	for _, e := range []sse.Event{
		ev("message_start", `{"message":{"id":"m","model":"x"}}`),
		ev("content_block_start", `{"index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"f"}}`),
		ev("content_block_stop", `{"index":0}`),
		ev("message_stop", `{}`),
	} {
		nev, _ := NormalizeEvent(e)
		a.Observe(nev)
	}
	s := a.Finish()
	found := false
	for _, an := range s.Anomalies {
		if errors.Is(an, ErrToolUseWithoutCall) {
			found = true
		}
	}
	if !found {
		t.Fatalf("应报 ErrToolUseWithoutCall：%v", s.Anomalies)
	}
}

// TestStreamAssembler_InvalidToolJSON 累积的工具入参不是合法 JSON。
func TestStreamAssembler_InvalidToolJSON(t *testing.T) {
	a := NewStreamAssembler()
	for _, e := range []sse.Event{
		ev("message_start", `{"message":{"id":"m","model":"x"}}`),
		ev("content_block_start", `{"index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"f"}}`),
		ev("content_block_delta", `{"index":0,"delta":{"type":"input_json_delta","partial_json":"{\"x\":"}}`),
		ev("content_block_stop", `{"index":0}`),
		ev("message_stop", `{}`),
	} {
		nev, _ := NormalizeEvent(e)
		a.Observe(nev)
	}
	s := a.Finish()
	found := false
	for _, an := range s.Anomalies {
		if errors.Is(an, ErrInvalidToolJSON) {
			found = true
		}
	}
	if !found {
		t.Fatalf("应报 ErrInvalidToolJSON：%v", s.Anomalies)
	}
}

// TestStreamAssembler_IndexDisorder index 乱序的四种形态：未知 index 的 stop、
// 已开 index 重复 start、未开 index 的 delta、start 跳号。
func TestStreamAssembler_IndexDisorder(t *testing.T) {
	build := func(events []sse.Event) []error {
		a := NewStreamAssembler()
		for _, e := range events {
			nev, err := NormalizeEvent(e)
			if err != nil {
				t.Fatalf("NormalizeEvent：%v", err)
			}
			a.Observe(nev)
		}
		return a.Finish().Anomalies
	}
	hasDisorder := func(anomalies []error) bool {
		for _, an := range anomalies {
			if errors.Is(an, ErrIndexDisorder) {
				return true
			}
		}
		return false
	}
	cases := map[string][]sse.Event{
		"stop未知index": {
			ev("message_start", `{"message":{"id":"m","model":"x"}}`),
			ev("content_block_stop", `{"index":3}`),
			ev("message_stop", `{}`),
		},
		"已开index重复start": {
			ev("message_start", `{"message":{"id":"m","model":"x"}}`),
			ev("content_block_start", `{"index":0,"content_block":{"type":"text"}}`),
			ev("content_block_start", `{"index":0,"content_block":{"type":"text"}}`),
			ev("message_stop", `{}`),
		},
		"未开index的delta": {
			ev("message_start", `{"message":{"id":"m","model":"x"}}`),
			ev("content_block_delta", `{"index":5,"delta":{"type":"text_delta","text":"x"}}`),
			ev("message_stop", `{}`),
		},
		"start跳号": {
			ev("message_start", `{"message":{"id":"m","model":"x"}}`),
			ev("content_block_start", `{"index":0,"content_block":{"type":"text"}}`),
			ev("content_block_stop", `{"index":0}`),
			ev("content_block_start", `{"index":2,"content_block":{"type":"text"}}`),
			ev("message_stop", `{}`),
		},
	}
	for name, events := range cases {
		t.Run(name, func(t *testing.T) {
			if !hasDisorder(build(events)) {
				t.Fatalf("%s 应报 ErrIndexDisorder", name)
			}
		})
	}
}

// TestStreamAssemblerRandomStream 固定种子随机事件流：归一化与装配不得 panic，
// 且 Finish 的块索引保持升序。随机数待 testutil（T3.1）落地后迁移。
func TestStreamAssemblerRandomStream(t *testing.T) {
	r := rand.New(rand.NewSource(20261209))
	kinds := []string{
		"message_start", "content_block_start", "content_block_delta",
		"content_block_stop", "message_delta", "message_stop", "ping",
	}
	deltas := []string{"text_delta", "thinking_delta", "signature_delta", "input_json_delta", "citations_delta"}
	for round := 0; round < 200; round++ {
		a := NewStreamAssembler()
		for n := r.Intn(30); n >= 0; n-- {
			var data strings.Builder
			kind := kinds[r.Intn(len(kinds))]
			switch kind {
			case "content_block_delta":
				data.WriteString(`{"index":` + strconv.Itoa(r.Intn(4)) + `,"delta":{"type":"` + deltas[r.Intn(len(deltas))] + `"`)
				if r.Intn(2) == 0 {
					data.WriteString(`,"text":"t` + strconv.Itoa(r.Intn(9)) + `"`)
				}
				data.WriteString(`}}`)
			case "content_block_start":
				data.WriteString(`{"index":` + strconv.Itoa(r.Intn(4)) + `,"content_block":{"type":"` +
					[]string{"text", "thinking", "tool_use"}[r.Intn(3)] + `"}}`)
			case "content_block_stop", "message_stop", "ping":
				data.WriteString(`{}`)
			case "message_delta":
				data.WriteString(`{"delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":` + strconv.Itoa(r.Intn(50)) + `}}`)
			default:
				data.WriteString(`{"message":{"id":"m","model":"x","usage":{"input_tokens":` + strconv.Itoa(r.Intn(99)) + `}}}`)
			}
			nev, err := NormalizeEvent(sse.Event{Type: kind, Data: []byte(data.String())})
			if err != nil {
				t.Fatalf("round %d：生成的合法 JSON 归一化失败 %s %s：%v", round, kind, data.String(), err)
			}
			a.Observe(nev)
		}
		s := a.Finish()
		// 乱序流允许重复 index（每次重复 start 各记一块），但不允许递减。
		for i := 1; i < len(s.Blocks); i++ {
			if s.Blocks[i-1].Index > s.Blocks[i].Index {
				t.Fatalf("round %d：块索引出现递减：%v", round, s.Blocks)
			}
		}
	}
}
