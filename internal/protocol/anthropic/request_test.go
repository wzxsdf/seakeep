package anthropic

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

// TestParseRequest_Framing 覆盖 RequestMeta 的每类摘要（验收 1）。
// 期望值全部按设计 §5 与 Anthropic Messages 请求形状推演。
func TestParseRequest_Framing(t *testing.T) {
	tests := []struct {
		name string
		body string
		want RequestMeta
	}{
		{
			name: "最小请求",
			body: `{"model":"claude-sonnet-4-5","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`,
			want: RequestMeta{
				Model: "claude-sonnet-4-5", Stream: false,
				MaxTokens: 1024, HasMaxTokens: true,
				Messages: MessagesSummary{Count: 1, LastRole: "user"},
			},
		},
		{
			name: "流式开关",
			body: `{"model":"m","max_tokens":1,"stream":true,"messages":[{"role":"user","content":"x"}]}`,
			want: RequestMeta{
				Model: "m", Stream: true, MaxTokens: 1, HasMaxTokens: true,
				Messages: MessagesSummary{Count: 1, LastRole: "user"},
			},
		},
		{
			name: "system字符串形态",
			body: `{"model":"m","max_tokens":1,"system":"你是助手","messages":[{"role":"user","content":"x"}]}`,
			want: RequestMeta{
				Model: "m", MaxTokens: 1, HasMaxTokens: true,
				System:   SystemSummary{Form: "string", BlockCount: 1},
				Messages: MessagesSummary{Count: 1, LastRole: "user"},
			},
		},
		{
			name: "system数组形态带cache_control",
			body: `{"model":"m","max_tokens":1,` +
				`"system":[{"type":"text","text":"a"},{"type":"text","text":"b","cache_control":{"type":"ephemeral"}}],` +
				`"messages":[{"role":"user","content":"x"}]}`,
			want: RequestMeta{
				Model: "m", MaxTokens: 1, HasMaxTokens: true,
				System:   SystemSummary{Form: "array", BlockCount: 2, HasCacheControl: true},
				Messages: MessagesSummary{Count: 1, LastRole: "user"},
			},
		},
		{
			name: "tools数量名称类型与断点",
			body: `{"model":"m","max_tokens":1,` +
				`"tools":[{"name":"read_file","type":"custom","description":"r","cache_control":{"type":"ephemeral"}},` +
				`{"name":"bash","type":"custom"}],` +
				`"messages":[{"role":"user","content":"x"}]}`,
			want: RequestMeta{
				Model: "m", MaxTokens: 1, HasMaxTokens: true,
				Tools:    ToolsSummary{Count: 2, Names: []string{"read_file", "bash"}, Types: []string{"custom", "custom"}, CacheBreakpoints: 1},
				Messages: MessagesSummary{Count: 1, LastRole: "user"},
			},
		},
		{
			name: "messages字符串与块混合且末尾角色取最后一条",
			body: `{"model":"m","max_tokens":1,"messages":[` +
				`{"role":"user","content":"q"},` +
				`{"role":"assistant","content":[{"type":"text","text":"a"}]},` +
				`{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"out"},` +
				`{"type":"text","text":"next"}]}]}`,
			want: RequestMeta{
				Model: "m", MaxTokens: 1, HasMaxTokens: true,
				Messages: MessagesSummary{Count: 3, LastRole: "user", ToolResultIDs: []string{"tu_1"}},
			},
		},
		{
			name: "metadata里的user_id",
			body: `{"model":"m","max_tokens":1,"metadata":{"user_id":"u_abc"},"messages":[{"role":"user","content":"x"}]}`,
			want: RequestMeta{
				Model: "m", MaxTokens: 1, HasMaxTokens: true, UserID: "u_abc",
				Messages: MessagesSummary{Count: 1, LastRole: "user"},
			},
		},
		{
			name: "未知顶层键只记存在性开放集合",
			body: `{"model":"m","max_tokens":1,"unknown_a":1,"unknown_b":{"x":2},"messages":[{"role":"user","content":"x"}]}`,
			want: RequestMeta{
				Model: "m", MaxTokens: 1, HasMaxTokens: true,
				OtherFields: []string{"unknown_a", "unknown_b"},
				Messages:    MessagesSummary{Count: 1, LastRole: "user"},
			},
		},
		{
			name: "无max_tokens与空tools",
			body: `{"model":"m","tools":[],"messages":[{"role":"user","content":"x"}]}`,
			want: RequestMeta{
				Model:    "m",
				Tools:    ToolsSummary{Count: 0},
				Messages: MessagesSummary{Count: 1, LastRole: "user"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseRequest([]byte(tt.body))
			if err != nil {
				t.Fatalf("ParseRequest 不应报错：%v", err)
			}
			tt.want.EstInputTokens = got.EstInputTokens // 估算值另行测，不参与本表
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("RequestMeta 不符：\nwant %+v\ngot  %+v", tt.want, got)
			}
		})
	}
}

// TestParseRequest_Errors 非法输入返回 ErrInvalidBody 包装的错误。
func TestParseRequest_Errors(t *testing.T) {
	for _, body := range []string{"", "  ", "{", "[1,2]", `"text"`, `{"model":123}`} {
		_, err := ParseRequest([]byte(body))
		if !errors.Is(err, ErrInvalidBody) {
			t.Fatalf("输入 %q 应返回 ErrInvalidBody，got %v", body, err)
		}
	}
}

// TestParseRequest_DoesNotMutateInput 验收 2：解析不修改输入字节。
func TestParseRequest_DoesNotMutateInput(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":1,"system":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}}],` +
		`"tools":[{"name":"f"}],"metadata":{"user_id":"u"},"messages":[{"role":"user","content":"你好"}]}`)
	before := bytes.Clone(body)
	if _, err := ParseRequest(body); err != nil {
		t.Fatalf("ParseRequest 不应报错：%v", err)
	}
	if !bytes.Equal(body, before) {
		t.Fatalf("入参字节被修改：\nbefore %s\nafter  %s", before, body)
	}
}

// TestEstimateInputTokens 估算口径：CJK≈1 token/字符，其它≈0.25/字符（向上取整），
// 只计 system 与 messages 的文本内容（string 形态与 text/thinking 块），不含 tools。
func TestEstimateInputTokens(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{
			name: "纯ASCII四舍五入到每四字符一token",
			body: `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"abcdefgh"}]}`, // 8/4=2
			want: 2,
		},
		{
			name: "CJK每字符一token",
			body: `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"你好世界"}]}`,
			want: 4,
		},
		{
			name: "混合计CJK后其余除四向上取整",
			body: `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"abc你好"}]}`, // 2 CJK + 3 other → 2+1
			want: 3,
		},
		{
			name: "system字符串计入",
			body: `{"model":"m","max_tokens":1,"system":"你好","messages":[{"role":"user","content":"x"}]}`, // 2+1
			want: 3,
		},
		{
			name: "system数组text块计入",
			body: `{"model":"m","max_tokens":1,"system":[{"type":"text","text":"你好"},{"type":"text","text":"ab"}],` +
				`"messages":[{"role":"user","content":"x"}]}`, // 2 + 1
			want: 3,
		},
		{
			name: "tool_result内容不计入",
			body: `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[` +
				`{"type":"tool_result","tool_use_id":"tu_1","content":"你好你好你好你好"},` +
				`{"type":"text","text":"ab"}]}]}`, // 仅 2/4=1
			want: 1,
		},
		{
			name: "空文本为零",
			body: `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":""}]}`,
			want: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseRequest([]byte(tt.body))
			if err != nil {
				t.Fatalf("ParseRequest 不应报错：%v", err)
			}
			if got.EstimateInputTokens() != tt.want {
				t.Fatalf("EstimateInputTokens=%d，want %d", got.EstimateInputTokens(), tt.want)
			}
		})
	}
}
