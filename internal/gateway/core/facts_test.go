package core

// T2.4a 的核心测试：hook 路径上按请求采集响应元事实——上游 request-id、真实 usage、
// tool_use 身份（RequestInfo.UpstreamRequestID / Usage / ToolUses）。口径：采集在
// 「写 + Flush 给客户端」之后的同一条旁路上，字节交付不受影响；畸形 data 忽略不报错。

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
)

// factsStreamFrames 是金样本同款形态的流（去正文）：首事件 usage 全 0、tool_use 块、
// 尾事件给真实用量。
func factsStreamFrames() [][]byte {
	return [][]byte{
		sseFrame("message_start", `{"message":{"id":"msg_1","usage":{"input_tokens":0,"output_tokens":0}}}`),
		sseFrame("ping", `{"type":"ping"}`),
		sseFrame("content_block_start", `{"index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"Read","input":{}}}`),
		sseFrame("content_block_delta", `{"index":0,"delta":{"type":"input_json_delta","partial_json":"{\"file_path\":"}}`),
		sseFrame("content_block_stop", `{"index":0}`),
		sseFrame("message_delta", `{"delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":18850,"output_tokens":32,`+
			`"cache_read_input_tokens":64,"service_tier":"standard"}}`),
		sseFrame("message_stop", `{"type":"message_stop"}`),
	}
}

// factsUpstream 起一个回 SSE 流的上游；withRequestID 决定是否带 request-id 响应头。
func factsUpstream(t *testing.T, frames [][]byte, withRequestID bool) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if withRequestID {
			w.Header().Set("Request-Id", "req_upstream_abc")
		}
		fl, _ := w.(http.Flusher)
		for _, f := range frames {
			_, _ = w.Write(f)
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// TestHook_Facts_Stream：流式请求收尾时拿到上游 request-id、合并后的真实 usage
// （首事件 0 + 尾事件值）与 tool_use 身份；既有 OnStreamEvent tap 收到的事件不变。
func TestHook_Facts_Stream(t *testing.T) {
	frames := factsStreamFrames()
	up := factsUpstream(t, frames, true)
	proxyTS, p, _, getEvents := startPumpProxy(t, mustURL(t, up.URL))
	get := hookCollect(t, p)

	got := readAllViaProxy(t, proxyTS.URL)
	if !bytes.Equal(got, bytes.Join(frames, nil)) {
		t.Fatalf("转发字节被改写：%d vs %d 字节", len(got), len(bytes.Join(frames, nil)))
	}

	infos := get()
	if len(infos) != 1 {
		t.Fatalf("OnRequestDone 次数 = %d, want 1", len(infos))
	}
	i := infos[0]
	if i.UpstreamRequestID != "req_upstream_abc" {
		t.Errorf("UpstreamRequestID = %q, want req_upstream_abc", i.UpstreamRequestID)
	}
	wantUsage := anthropic.Usage{InputTokens: 18850, OutputTokens: 32, CacheReadTokens: 64}
	if i.Usage != wantUsage {
		t.Errorf("Usage = %+v, want %+v", i.Usage, wantUsage)
	}
	wantTools := []anthropic.ToolUseRef{{Index: 0, ToolUseID: "toolu_1", ToolName: "Read"}}
	if !reflect.DeepEqual(i.ToolUses, wantTools) {
		t.Errorf("ToolUses = %+v, want %+v", i.ToolUses, wantTools)
	}
	if evs := getEvents(); len(evs) != len(frames) {
		t.Errorf("既有 tap 收到 %d 个事件，want %d（采集不得吞事件）", len(evs), len(frames))
	}
}

// TestHook_Facts_StreamTruncated：流在 usage 事件之前 / 之后截断——已拿到的部分如实
// 保留，未拿到的为零，Truncated 标记照常（行上由 truncated 列说明事实不完整）。
func TestHook_Facts_StreamTruncated(t *testing.T) {
	cases := []struct {
		name      string
		frames    [][]byte
		wantUsage anthropic.Usage
	}{
		{"usage事件前截断", factsStreamFrames()[:5], anthropic.Usage{}},
		{"usage事件后缺stop", factsStreamFrames()[:6], anthropic.Usage{InputTokens: 18850, OutputTokens: 32, CacheReadTokens: 64}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := factsUpstream(t, tc.frames, true)
			proxyTS, p, _, _ := startPumpProxy(t, mustURL(t, up.URL))
			get := hookCollect(t, p)
			_ = readAllViaProxy(t, proxyTS.URL)

			infos := get()
			if len(infos) != 1 {
				t.Fatalf("OnRequestDone 次数 = %d, want 1", len(infos))
			}
			i := infos[0]
			if !i.Truncated {
				t.Error("截断流必须标记 Truncated")
			}
			if i.Usage != tc.wantUsage {
				t.Errorf("Usage = %+v, want %+v（已拿到的部分如实保留）", i.Usage, tc.wantUsage)
			}
			if len(i.ToolUses) != 1 || i.ToolUses[0].ToolUseID != "toolu_1" {
				t.Errorf("截断前已见的 tool_use 身份应保留: %+v", i.ToolUses)
			}
			if i.UpstreamRequestID != "req_upstream_abc" {
				t.Errorf("UpstreamRequestID = %q", i.UpstreamRequestID)
			}
		})
	}
}

// TestHook_Facts_NonStream：非流式响应整解一次——usage、tool_use 身份、request-id。
func TestHook_Facts_NonStream(t *testing.T) {
	const reply = `{"id":"msg_1","type":"message","role":"assistant","model":"glm-5.3",` +
		`"content":[{"type":"text","text":"hi"},{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"上海"}}],` +
		`"stop_reason":"tool_use","stop_sequence":null,` +
		`"usage":{"input_tokens":25,"output_tokens":18,"cache_read_input_tokens":7,"cache_creation_input_tokens":3}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Request-Id", "req_upstream_xyz")
		_, _ = w.Write([]byte(reply))
	}))
	defer up.Close()
	proxyTS, p := startProxy(t, mustURL(t, up.URL))
	get := hookCollect(t, p)

	resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	body := readAllBody(resp)
	_ = resp.Body.Close()
	if string(body) != reply {
		t.Fatalf("转发字节被改写")
	}

	infos := get()
	if len(infos) != 1 {
		t.Fatalf("OnRequestDone 次数 = %d, want 1", len(infos))
	}
	i := infos[0]
	if i.UpstreamRequestID != "req_upstream_xyz" {
		t.Errorf("UpstreamRequestID = %q, want req_upstream_xyz", i.UpstreamRequestID)
	}
	wantUsage := anthropic.Usage{InputTokens: 25, OutputTokens: 18, CacheReadTokens: 7, CacheWrite5m: 3}
	if i.Usage != wantUsage {
		t.Errorf("Usage = %+v, want %+v", i.Usage, wantUsage)
	}
	wantTools := []anthropic.ToolUseRef{{Index: 1, ToolUseID: "toolu_1", ToolName: "get_weather"}}
	if !reflect.DeepEqual(i.ToolUses, wantTools) {
		t.Errorf("ToolUses = %+v, want %+v", i.ToolUses, wantTools)
	}
}

// TestHook_Facts_MissingAndMalformed：上游不带 request-id → 空；响应体不是合法 JSON
// （或不是 Messages 形状）→ 零事实且 Err 不被污染（解析失败只影响遥测侧）。
func TestHook_Facts_MissingAndMalformed(t *testing.T) {
	t.Run("流式无request-id头", func(t *testing.T) {
		up := factsUpstream(t, factsStreamFrames(), false)
		proxyTS, p, _, _ := startPumpProxy(t, mustURL(t, up.URL))
		get := hookCollect(t, p)
		_ = readAllViaProxy(t, proxyTS.URL)
		if i := get()[0]; i.UpstreamRequestID != "" || i.Usage.InputTokens != 18850 {
			t.Errorf("无头应得空 request-id，usage 照采: %+v", i.UpstreamRequestID)
		}
	})
	t.Run("非流式畸形体", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"usage":`))
		}))
		defer up.Close()
		proxyTS, p := startProxy(t, mustURL(t, up.URL))
		get := hookCollect(t, p)
		resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
		if err != nil {
			t.Fatalf("Post: %v", err)
		}
		body := readAllBody(resp)
		_ = resp.Body.Close()
		if string(body) != `{"usage":` {
			t.Fatalf("畸形体也必须原样转发: %q", body)
		}
		i := get()[0]
		if i.Err != nil || i.Status != 200 || i.Usage != (anthropic.Usage{}) || len(i.ToolUses) != 0 {
			t.Errorf("畸形体的解析失败不得污染 RequestInfo: status=%d err=%v usage=%+v tools=%+v",
				i.Status, i.Err, i.Usage, i.ToolUses)
		}
	})
	t.Run("流内畸形事件", func(t *testing.T) {
		frames := [][]byte{
			sseFrame("message_start", `{"message":{"usage":{"input_tokens":5}}}`),
			sseFrame("message_delta", `{"usage":{"input_tokens":`), // 半截 JSON
			sseFrame("content_block_start", `{"index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"Read"}}`),
			sseFrame("message_stop", `{"type":"message_stop"}`),
		}
		up := factsUpstream(t, frames, true)
		proxyTS, p, _, _ := startPumpProxy(t, mustURL(t, up.URL))
		get := hookCollect(t, p)
		if got := readAllViaProxy(t, proxyTS.URL); !bytes.Equal(got, bytes.Join(frames, nil)) {
			t.Fatalf("含畸形事件的流必须原样转发")
		}
		i := get()[0]
		if i.Err != nil {
			t.Errorf("畸形事件的解析失败不得进 Err: %v", i.Err)
		}
		if i.Usage.InputTokens != 5 || len(i.ToolUses) != 1 {
			t.Errorf("畸形事件前的事实应保留: usage=%+v tools=%+v", i.Usage, i.ToolUses)
		}
	})
	t.Run("上游不可达", func(t *testing.T) {
		dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		deadURL := dead.URL
		dead.Close()
		proxyTS, p := startProxy(t, mustURL(t, deadURL))
		get := hookCollect(t, p)
		resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
		if err != nil {
			t.Fatalf("Post: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		i := get()[0]
		if i.UpstreamRequestID != "" || i.Usage != (anthropic.Usage{}) || len(i.ToolUses) != 0 {
			t.Errorf("未达上游应全为零值: %+v %+v", i.UpstreamRequestID, i.Usage)
		}
	})
}

// TestHook_Facts_ZeroHookNoCollection：零 hook 路径不采集——OnRequestDone 为 nil 时
// 请求照常完成（零包装口径不变；采集的开关就是 hook 本身）。
func TestHook_Facts_ZeroHookNoCollection(t *testing.T) {
	up := factsUpstream(t, factsStreamFrames(), true)
	proxyTS, p := startProxy(t, mustURL(t, up.URL))
	_ = p // OnRequestDone 保持 nil
	if got := readAllViaProxy(t, proxyTS.URL); !bytes.Equal(got, bytes.Join(factsStreamFrames(), nil)) {
		t.Fatalf("零 hook 路径应照常转发完整流（逐字节）：%d vs %d 字节", len(got), len(bytes.Join(factsStreamFrames(), nil)))
	}
}
