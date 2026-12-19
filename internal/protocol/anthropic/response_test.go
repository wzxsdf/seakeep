package anthropic

// T2.4a 的协议层测试：响应侧「元事实」采集——ResponseFacts（流式只解析三类事件、
// 非流式整解一次）与会话键解析。事件形态照金样本（testdata/golden/glm53-*.sse）：
// message_start 的 usage 全 0，真实用量在 message_delta 才出现，且无 cache_creation。

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/wzxsdf/seakeep/internal/sse"
)

// goldenStream 是金样本同款形态的一条流（去正文）：首事件 usage 全 0、一个 ping、
// 一个 tool_use 块、尾事件给真实用量与非官方扩展字段。
func goldenStream() []sse.Event {
	return []sse.Event{
		ev("message_start", `{"type": "message_start", "message": {"id": "msg_20261214", "type": "message",`+
			` "role": "assistant", "model": "glm-5.3-flash", "content": [], "stop_reason": null, "stop_sequence": null,`+
			` "usage": {"input_tokens": 0, "output_tokens": 0}}}`),
		ev("ping", `{"type": "ping"}`),
		ev("content_block_start", `{"type": "content_block_start", "index": 0,`+
			` "content_block": {"type": "tool_use", "id": "call_b0f2f97ebfdf4e3682eaff17", "name": "Read", "input": {}}}`),
		ev("content_block_delta", `{"type": "content_block_delta", "index": 0,`+
			` "delta": {"type": "input_json_delta", "partial_json": "{\"file_path\":"}}`),
		ev("content_block_stop", `{"type": "content_block_stop", "index": 0}`),
		ev("message_delta", `{"type": "message_delta", "delta": {"stop_reason": "tool_use", "stop_sequence": null},`+
			` "usage": {"input_tokens": 18850, "output_tokens": 32, "cache_read_input_tokens": 64,`+
			` "server_tool_use": {"web_search_requests": 0}, "service_tier": "standard"}}`),
		ev("message_stop", `{"type": "message_stop"}`),
	}
}

// observeAll 从零开始依次观察 evs（每个用例一个干净的 ResponseFacts）。
func observeAll(f *ResponseFacts, evs []sse.Event) {
	*f = ResponseFacts{}
	for _, e := range evs {
		f.ObserveStream(e)
	}
}

// TestResponseFacts_Stream_GoldenShape：金样本同款形态——usage 合并自 message_delta
// （首事件的 0 不抹掉、尾事件的值落位），tool_use 只记身份三元组，缓存写缺失按 0。
func TestResponseFacts_Stream_GoldenShape(t *testing.T) {
	var f ResponseFacts
	observeAll(&f, goldenStream())
	want := Usage{InputTokens: 18850, OutputTokens: 32, CacheReadTokens: 64}
	if f.Usage != want {
		t.Fatalf("usage 不符:\n got %+v\nwant %+v", f.Usage, want)
	}
	wantTools := []ToolUseRef{{Index: 0, ToolUseID: "call_b0f2f97ebfdf4e3682eaff17", ToolName: "Read"}}
	if !reflect.DeepEqual(f.ToolUses, wantTools) {
		t.Fatalf("tool_use 身份不符: %+v", f.ToolUses)
	}
}

// TestResponseFacts_Stream_UsageMerge：与 StreamAssembler.mergeUsage 同一规则——
// 非零字段覆盖、message_delta 缺缓存写字段时保留 message_start 给出的细分值。
func TestResponseFacts_Stream_UsageMerge(t *testing.T) {
	var f ResponseFacts
	observeAll(&f, []sse.Event{
		ev("message_start", `{"message":{"usage":{"input_tokens":10,"cache_read_input_tokens":3,`+
			`"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":1}}}}`),
		ev("message_delta", `{"delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":11,"output_tokens":7}}`),
	})
	want := Usage{InputTokens: 11, OutputTokens: 7, CacheReadTokens: 3, CacheWrite5m: 2, CacheWrite1h: 1}
	if f.Usage != want {
		t.Fatalf("usage 合并不符:\n got %+v\nwant %+v", f.Usage, want)
	}
}

// TestResponseFacts_Stream_NonToolBlocks：text/thinking 块与未带身份的块不进 ToolUses。
func TestResponseFacts_Stream_NonToolBlocks(t *testing.T) {
	var f ResponseFacts
	observeAll(&f, []sse.Event{
		ev("content_block_start", `{"index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`),
		ev("content_block_start", `{"index":1,"content_block":{"type":"text","text":""}}`),
		ev("content_block_start", `{"index":2,"content_block":{"type":"tool_use"}}`), // 无 id：仍是一条 tool_use 记录
	})
	want := []ToolUseRef{{Index: 2}}
	if !reflect.DeepEqual(f.ToolUses, want) {
		t.Fatalf("ToolUses = %+v, want %+v", f.ToolUses, want)
	}
}

// TestResponseFacts_Stream_MalformedIgnored：畸形 data / 类型不符一律忽略——不报错、
// 不 panic、此前已采集到的事实不被破坏（采集在遥测旁路，畸形流照常转发）。
func TestResponseFacts_Stream_MalformedIgnored(t *testing.T) {
	base := []sse.Event{
		ev("message_start", `{"message":{"usage":{"input_tokens":5,"output_tokens":1}}}`),
		ev("content_block_start", `{"index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"read_file"}}`),
	}
	before := ResponseFacts{Usage: Usage{InputTokens: 5, OutputTokens: 1}, ToolUses: []ToolUseRef{{0, "tu_1", "read_file"}}}

	bad := map[string]string{
		"半截JSON":          `{"message":`,
		"类型不符_usage是串":    `{"message":{"usage":{"input_tokens":"12"}}}`,
		"类型不符_message是数组": `{"message":[]}`,
		"顶层不是对象":          `[1,2,3]`,
		"空data":           ``,
	}
	for _, typ := range []string{"message_start", "message_delta", "content_block_start"} {
		for name, data := range bad {
			var f ResponseFacts
			observeAll(&f, base)
			f.ObserveStream(ev(typ, data)) // 畸形事件落在已采集事实之后
			if !reflect.DeepEqual(f, before) {
				t.Errorf("%s/%s：畸形事件改变了已采集事实:\n got %+v\nwant %+v", typ, name, f, before)
			}
		}
	}
	// 非采集类别：畸形 data 同样不报错不 panic（delta 类事件在读 JSON 之前就跳过）
	var f ResponseFacts
	observeAll(&f, base)
	for _, typ := range []string{"content_block_delta", "content_block_stop", "ping", "message_stop", "error", "future_event"} {
		f.ObserveStream(ev(typ, `{not json`))
	}
	if !reflect.DeepEqual(f, before) {
		t.Errorf("非采集类别的畸形事件改变了事实: %+v", f)
	}
}

// TestResponseFacts_Stream_NegativeUsageClamped：负用量是无意义输入，按 0 处理
// （不让一个畸形事件把已采集的正值「清零」或写出负数）。
func TestResponseFacts_Stream_NegativeUsageClamped(t *testing.T) {
	var f ResponseFacts
	observeAll(&f, []sse.Event{
		ev("message_start", `{"message":{"usage":{"input_tokens":5,"output_tokens":1}}}`),
		ev("message_delta", `{"usage":{"input_tokens":-9,"output_tokens":-1}}`),
	})
	if f.Usage != (Usage{InputTokens: 5, OutputTokens: 1}) {
		t.Fatalf("负用量应按 0（不覆盖）: %+v", f.Usage)
	}
}

// TestResponseFacts_Stream_ToolUseCap：ToolUses 有上限（AGENTS 禁无上限缓冲）——
// 超出部分丢弃，已收到的保留。
func TestResponseFacts_Stream_ToolUseCap(t *testing.T) {
	var f ResponseFacts
	for i := 0; i < MaxToolUsesPerResponse+50; i++ {
		f.ObserveStream(ev("content_block_start",
			`{"index":`+strconv.Itoa(i)+`,"content_block":{"type":"tool_use","id":"tu_`+strconv.Itoa(i)+`","name":"n"}}`))
	}
	if len(f.ToolUses) != MaxToolUsesPerResponse {
		t.Fatalf("ToolUses = %d, want 封顶 %d", len(f.ToolUses), MaxToolUsesPerResponse)
	}
	if last := f.ToolUses[len(f.ToolUses)-1]; last.Index != MaxToolUsesPerResponse-1 {
		t.Fatalf("应保留先到的 %d 条，末条 index=%d", MaxToolUsesPerResponse, last.Index)
	}
}

// TestParseResponse_NonStream：非流式响应整解一次——usage 与 tool_use 身份取到，
// 正文（text / input）不进结果。
func TestParseResponse_NonStream(t *testing.T) {
	body := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"glm-5.3",` +
		`"content":[{"type":"text","text":"正文不进事实"},{"type":"tool_use","id":"toolu_1","name":"get_weather",` +
		`"input":{"city":"上海"}},{"type":"tool_use","id":"toolu_2","name":"read_file","input":{}}],` +
		`"stop_reason":"tool_use","stop_sequence":null,` +
		`"usage":{"input_tokens":25,"output_tokens":18,"cache_read_input_tokens":7,` +
		`"cache_creation_input_tokens":3}}`)
	f, err := ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	wantUsage := Usage{InputTokens: 25, OutputTokens: 18, CacheReadTokens: 7, CacheWrite5m: 3}
	if f.Usage != wantUsage {
		t.Fatalf("usage 不符: %+v", f.Usage)
	}
	// Index 是块在 content 数组里的位置（文本块占 0）——与流式 content_block_start.index 同语义
	wantTools := []ToolUseRef{{1, "toolu_1", "get_weather"}, {2, "toolu_2", "read_file"}}
	if !reflect.DeepEqual(f.ToolUses, wantTools) {
		t.Fatalf("tool_use 身份不符: %+v", f.ToolUses)
	}
}

// TestParseResponse_Shapes：无 usage 的合法体（错误信封）给出零事实且不报错；
// 不是 JSON 对象的体报 ErrInvalidResponse（调用方忽略即可——转发不受影响）。
func TestParseResponse_Shapes(t *testing.T) {
	f, err := ParseResponse([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`))
	if err != nil || !reflect.DeepEqual(f, ResponseFacts{}) {
		t.Fatalf("错误信封应得零事实且无错: %+v err=%v", f, err)
	}
	for name, body := range map[string][]byte{
		"非JSON":       []byte("\x00\x01binary"),
		"半截":          []byte(`{"usage":`),
		"数组":          []byte(`[1]`),
		"usage类型不符":   []byte(`{"usage":{"input_tokens":"25"}}`),
		"content类型不符": []byte(`{"content":"text"}`),
	} {
		if _, err := ParseResponse(body); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("%s：应报 ErrInvalidResponse，实际 %v", name, err)
		}
	}
}

// TestResponseFacts_GoldenMatchesAssembler：金样本上，ResponseFacts 与既有
// StreamAssembler 给出同一 usage、tool_use 身份与装配出的块一致——两条路径同源。
func TestResponseFacts_GoldenMatchesAssembler(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "testdata", "golden", "*.sse"))
	if err != nil || len(files) == 0 {
		t.Fatalf("glob 金样本: %v (n=%d)", err, len(files))
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("读样本: %v", err)
			}
			dec := sse.NewDecoder()
			var f ResponseFacts
			a := NewStreamAssembler()
			feed := func(evs []sse.Event, ferr error) {
				if ferr != nil {
					t.Fatalf("SSE 解析失败: %v", ferr)
				}
				for _, e := range evs {
					f.ObserveStream(e)
					se, err := NormalizeEvent(e)
					if err != nil {
						t.Fatalf("NormalizeEvent(%q): %v", e.Type, err)
					}
					a.Observe(se)
				}
			}
			feed(dec.Feed(raw))
			feed(dec.Flush())

			sum := a.Finish()
			if f.Usage != sum.Usage {
				t.Fatalf("usage 与装配器不一致:\n facts %+v\n assembler %+v", f.Usage, sum.Usage)
			}
			var want []ToolUseRef
			for _, b := range sum.Blocks {
				if b.BlockType == "tool_use" {
					want = append(want, ToolUseRef{b.Index, b.ToolUseID, b.ToolName})
				}
			}
			if !reflect.DeepEqual(f.ToolUses, want) {
				t.Fatalf("tool_use 身份与装配器不一致:\n got %+v\nwant %+v", f.ToolUses, want)
			}
		})
	}
}

// FuzzResponseFacts：解析器类代码的 fuzz 目标（AGENTS 测试节）。任意事件类型 × 任意
// data、任意响应体——不 panic，且不变式成立：tool_use 条数封顶、usage 非负。
func FuzzResponseFacts(f *testing.F) {
	for _, e := range goldenStream() {
		f.Add(e.Type, string(e.Data))
	}
	f.Add("content_block_start", `{"index":0,"content_block":{"type":"tool_use","id":"x","name":"y"}}`)
	f.Add("message_delta", `{"usage":{"input_tokens":-1}}`)
	f.Add("", "")
	f.Fuzz(func(t *testing.T, typ, data string) {
		var facts ResponseFacts
		for i := 0; i < 3; i++ {
			facts.ObserveStream(sse.Event{Type: typ, Data: []byte(data)})
		}
		parsed, _ := ParseResponse([]byte(data)) // 错误是合法结果（ErrInvalidResponse）
		for _, u := range []Usage{facts.Usage, parsed.Usage} {
			if u.InputTokens < 0 || u.OutputTokens < 0 || u.CacheReadTokens < 0 ||
				u.CacheWrite5m < 0 || u.CacheWrite1h < 0 {
				t.Fatalf("usage 出现负数: %+v", u)
			}
		}
		if len(facts.ToolUses) > MaxToolUsesPerResponse {
			t.Fatalf("ToolUses 超上限: %d", len(facts.ToolUses))
		}
	})
}

// TestRequestMeta_SessionID：metadata.session_id 进摘要（金样本里 Claude Code 实际
// 发送的独立会话字段，facts.md 2026-12-20）；缺失为空。
func TestRequestMeta_SessionID(t *testing.T) {
	m, err := ParseRequest([]byte(`{"model":"m","metadata":{"user_id":"u",` +
		`"session_id":"11111111-2222-3333-4444-555555555555"}}`))
	if err != nil {
		t.Fatalf("ParseRequest: %v", err)
	}
	if m.SessionID != "11111111-2222-3333-4444-555555555555" || m.UserID != "u" {
		t.Fatalf("SessionID/UserID = %q/%q", m.SessionID, m.UserID)
	}
	m, err = ParseRequest([]byte(`{"model":"m","messages":[]}`))
	if err != nil || m.SessionID != "" {
		t.Fatalf("无 metadata 时 SessionID 应为空: %q err=%v", m.SessionID, err)
	}
}

// TestSessionIDFromUserID：回退链第三级——从 metadata.user_id 严格提取 `_session_<UUID>`；
// 匹配不上返回空（不猜）。
func TestSessionIDFromUserID(t *testing.T) {
	cases := map[string]string{
		// Claude Code 形态：user_<hash>_account_<account uuid>_session_<session uuid>（空 account 双下划线）
		"user_9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08_account__session_550e8400-e29b-41d4-a716-446655440000": "550e8400-e29b-41d4-a716-446655440000",
		"user_9f86_account_11111111-1111-1111-1111-111111111111_session_550e8400-e29b-41d4-a716-446655440000":                         "550e8400-e29b-41d4-a716-446655440000",
		"_session_550e8400-e29b-41d4-a716-446655440000":                                                                               "550e8400-e29b-41d4-a716-446655440000",
		// 多段时取最后一段
		"_session_66666666-6666-6666-6666-666666666666_session_550e8400-e29b-41d4-a716-446655440000": "550e8400-e29b-41d4-a716-446655440000",
		// 严格：无 session 段 / 非 UUID / 尾随内容 / 前缀不完整 / 空串 → 空
		"user_abc_account_11111111-1111-1111-1111-111111111111": "",
		"_session_not-a-uuid": "",
		"_session_":           "",
		"_session_550e8400-e29b-41d4-a716-446655440000x": "",
		"_session_550e8400e29b41d4a716446655440000":      "",
		"_session_550e8400-e29b-41d4-a716-44665544000g":  "",
		"session_550e8400-e29b-41d4-a716-446655440000":   "",
		`{"sub":"user-1","fallback_check":true}`:         "",
		"":                                               "",
	}
	for in, want := range cases {
		if got := SessionIDFromUserID(in); got != want {
			t.Errorf("SessionIDFromUserID(%q) = %q, want %q", in, got, want)
		}
	}
}
