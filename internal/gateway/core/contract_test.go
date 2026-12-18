package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/wzxsdf/seakeep/internal/mock"
)

// 契约测试集（T1.6）：把设计 §3 的 C1–C14 中 v0.1 可测条目固化成 TestContract_*，
// 覆盖表在 docs/contract-coverage.md（doccheck 对测试名双向校验）。
// 与 TestPump_*/TestProxy_* 的关系：行为测试可随实现重构，契约测试是 AGENTS
// 不可协商项 7「不可删除/跳过/改名」的永久载体，因此独立成层。
// 全部黑盒：只经 Proxy.ServeHTTP 与 httptest 双端，不直调内部函数。

// contractDo 经代理发一个可完全定制的请求，返回响应（调用方负责关 Body）。
func contractDo(t *testing.T, target, method, path string, header http.Header, body []byte) *http.Response {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, target+path, rd)
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header = header
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

// assertGatewayError 校验网关自身错误的 C10 形状：Anthropic JSON（绝非 HTML）、
// 指定状态码与错误类型、x-should-retry 标注。
func assertGatewayError(t *testing.T, resp *http.Response, status int, errType, retry string) {
	t.Helper()
	if resp.StatusCode != status {
		t.Fatalf("status = %d, want %d", resp.StatusCode, status)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json（HTML 错误页标题会原样出现在用户报错里，C10）", ct)
	}
	if v := resp.Header.Get("X-Should-Retry"); v != retry {
		t.Fatalf("X-Should-Retry = %q, want %s", v, retry)
	}
	var shape struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读错误体: %v", err)
	}
	if err := json.Unmarshal(b, &shape); err != nil || shape.Type != "error" || shape.Error.Type != errType {
		t.Fatalf("错误体不是 Anthropic 形状 (type=%s error.type=%s err=%v): %q", shape.Type, shape.Error.Type, err, b)
	}
}

// TestContract_C1_PathAndQueryVerbatim（C1）：/v1/messages 按路径匹配、?beta=true
// 等查询串原样到达上游；HEAD /api/hello 不报错、方法与路径保留。
func TestContract_C1_PathAndQueryVerbatim(t *testing.T) {
	up, snapshot := newCaptureUpstream(t)
	proxyTS, _ := startProxy(t, mustURL(t, up.URL))

	resp := contractDo(t, proxyTS.URL, http.MethodPost, "/v1/messages?beta=true",
		http.Header{"Content-Type": []string{"application/json"}},
		[]byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[]}`))
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := snapshot(); got.method != http.MethodPost || got.path != "/v1/messages" || got.rawQuery != "beta=true" {
		t.Fatalf("上游看到 method=%s path=%s query=%q, want POST /v1/messages?beta=true", got.method, got.path, got.rawQuery)
	}

	resp2 := contractDo(t, proxyTS.URL, http.MethodHead, "/api/hello", nil, nil)
	defer func() { _ = resp2.Body.Close() }()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("HEAD /api/hello status = %d, want 200（C1 容忍项）", resp2.StatusCode)
	}
	if got := snapshot(); got.method != http.MethodHead || got.path != "/api/hello" {
		t.Fatalf("上游看到 method=%s path=%s, want HEAD /api/hello", got.method, got.path)
	}
}

// TestContract_C2_StreamNotBuffered（C2）：帧间隔 50 ms 产出，客户端逐帧在
// 一个帧间隔内收到、相邻到达保持交错——网关攒批即违约（Claude Code 会卡住不动）。
//
// 失败线为什么与帧间隔挂钩而不用绝对毫秒：CI 共享 runner 的调度噪声实测能把
// 首帧滞后推到 7 ms（2026-12-16 macos CI 红过一次：7.07 ms > 5 ms——网关没缓冲，
// 是宿主慢；绝对小阈值把噪声当违约，本仓库时间敏感家族第 4 例）。攒批的滞后
// 量级是「帧间隔」（batch-2 滞 ≥1 个间隔、攒到底滞 (n-1) 个间隔），以一个帧
// 间隔为失败线：真流式（本地 20 轮实测 max 1.2 ms / CI ≤7 ms）余量 ≥7 倍，
// 两类攒批全拦。交错线取帧间隔的 1/5：并批到达的相邻间隔塌到亚毫秒，误报需要
// 「只停一帧、下一帧准时」的 ≥40 ms 差分停顿，比绝对滞后误报更罕见。
func TestContract_C2_StreamNotBuffered(t *testing.T) {
	const (
		n   = 6
		gap = 50 * time.Millisecond // 帧间隔：滞后/交错两条失败线都由它推导
	)
	frames := make([][]byte, n)
	for i := range frames {
		frames[i] = sseFrame("content_block_delta", fmt.Sprintf(`{"index":0,"delta":{"type":"text_delta","text":"c%d"}}`, i))
	}
	up, produced, done := newEventStreamUpstream(t, frames, gap)
	proxyTS, _, _, _ := startPumpProxy(t, mustURL(t, up.URL))

	arrived := readFrameArrivals(t, proxyTS.URL, n)
	<-done
	producedAt := produced()
	if len(arrived) != n || len(producedAt) != n {
		t.Fatalf("帧计数不符: 客户端 %d / 上游 %d, want %d", len(arrived), len(producedAt), n)
	}
	for i := 0; i < n; i++ {
		if lag := arrived[i].Sub(producedAt[i]); lag >= gap {
			t.Fatalf("帧 %d 到达滞后 %v ≥ 一个帧间隔 %v——网关在攒批流（C2 违约）", i, lag, gap)
		}
		if i > 0 {
			if s := arrived[i].Sub(arrived[i-1]); s < gap/5 {
				t.Fatalf("帧 %d 与前一帧到达间隔 %v < 帧间隔 1/5 %v——到达并批，网关在攒批流（C2 违约）", i, s, gap/5)
			}
		}
	}
}

// TestContract_C3_EventSequenceComplete（C3）：完整流按序到达 message_stop；
// 上游截断时客户端收到精确前缀、结果标记 Truncated——绝不伪造事件。
func TestContract_C3_EventSequenceComplete(t *testing.T) {
	t.Run("完整序列", func(t *testing.T) {
		frames := [][]byte{
			sseFrame("message_start", `{"message":{"id":"msg_c3"}}`),
			sseFrame("content_block_start", `{"index":0,"type":"text"}`),
			sseFrame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"a"}}`),
			sseFrame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"b"}}`),
			sseFrame("content_block_stop", `{"index":0}`),
			sseFrame("message_delta", `{"delta":{"stop_reason":"end_turn"}}`),
			sseFrame("message_stop", `{}`),
		}
		up, _, done := newEventStreamUpstream(t, frames, 0)
		proxyTS, _, getR, getE := startPumpProxy(t, mustURL(t, up.URL))

		got := readAllViaProxy(t, proxyTS.URL)
		<-done
		if want := bytes.Join(frames, nil); !bytes.Equal(got, want) {
			t.Fatalf("事件流被改写: 客户端 %d 字节 / 上游 %d 字节", len(got), len(want))
		}
		var types []string
		for _, ev := range getE() {
			types = append(types, ev.Type)
		}
		want := []string{"message_start", "content_block_start", "content_block_delta", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}
		if !slices.Equal(types, want) {
			t.Fatalf("事件顺序被改写: %v, want %v（C3：完整有序）", types, want)
		}
		if rs := getR(); len(rs) != 1 || rs[0].Truncated {
			t.Fatalf("完整流不得标记截断: %+v", rs)
		}
	})
	t.Run("截断不伪造", func(t *testing.T) {
		frames := [][]byte{
			sseFrame("message_start", `{"message":{"id":"msg_c3t"}}`),
			sseFrame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"断"}}`),
		} // 无 message_stop：截断形态
		up, _, _ := newEventStreamUpstream(t, frames, 0)
		proxyTS, _, getR, _ := startPumpProxy(t, mustURL(t, up.URL))

		got := readAllViaProxy(t, proxyTS.URL)
		if want := bytes.Join(frames, nil); !bytes.Equal(got, want) {
			t.Fatalf("截断流被追加事件（伪造）: 客户端 %d 字节 / 上游 %d 字节", len(got), len(want))
		}
		rs := waitForPumpResults(t, getR, 1, 2*time.Second)
		if !rs[0].Truncated {
			t.Fatal("EOF 未见 message_stop 必须标记 Truncated（C3）")
		}
	})
}

// TestContract_C4_PingVerbatim（C4）：长思考阶段 ping 可能是唯一的保活流量，
// 必须原样透传；被过滤会触发客户端空闲看门狗。
func TestContract_C4_PingVerbatim(t *testing.T) {
	ping := sseFrame("ping", `{"type":"ping"}`)
	frames := [][]byte{
		sseFrame("message_start", `{"message":{"id":"msg_c4"}}`),
		sseFrame("content_block_start", `{"index":0,"type":"thinking"}`),
		ping,
		ping,
		sseFrame("content_block_delta", `{"index":0,"delta":{"type":"thinking_delta","thinking":"…"}}`),
		ping,
		sseFrame("content_block_stop", `{"index":0}`),
		sseFrame("message_delta", `{}`),
		sseFrame("message_stop", `{}`),
	}
	up, _, done := newEventStreamUpstream(t, frames, 0)
	proxyTS, _, _, getE := startPumpProxy(t, mustURL(t, up.URL))

	got := readAllViaProxy(t, proxyTS.URL)
	<-done
	if want := bytes.Join(frames, nil); !bytes.Equal(got, want) {
		t.Fatalf("含 ping 的流被过滤/攒批/改写: 客户端 %d 字节 / 上游 %d 字节（C4）", len(got), len(want))
	}
	pings := 0
	for _, ev := range getE() {
		if ev.Type == "ping" {
			pings++
		}
	}
	if pings != 3 {
		t.Fatalf("解析出 %d 个 ping, want 3（C4：不过滤）", pings)
	}
}

// TestContract_C5_AnthropicHeadersOpenSet（C5）：anthropic-* 头按开放集合逐字
// 透传，多值 anthropic-beta 逐条保留——丢值即 beta 能力静默失效。
func TestContract_C5_AnthropicHeadersOpenSet(t *testing.T) {
	up, snapshot := newCaptureUpstream(t)
	proxyTS, _ := startProxy(t, mustURL(t, up.URL))

	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Anthropic-Version", "2023-06-01")
	h["Anthropic-Beta"] = []string{"prompt-caching-2024-07-31", "interleaved-thinking-2025-05-14"}
	h.Set("Anthropic-Future-Capability-Xyz", "v99") // 尚不存在的头：开放集合不得白名单过滤
	h.Set("Authorization", "Bearer obviously-fake-token")
	resp := contractDo(t, proxyTS.URL, http.MethodPost, "/v1/messages", h,
		[]byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[]}`))
	defer func() { _ = resp.Body.Close() }()

	got := snapshot().header
	if v := got.Get("Anthropic-Version"); v != "2023-06-01" {
		t.Errorf("anthropic-version = %q, want 原样 2023-06-01", v)
	}
	if bv := got.Values("Anthropic-Beta"); len(bv) != 2 || bv[0] != "prompt-caching-2024-07-31" || bv[1] != "interleaved-thinking-2025-05-14" {
		t.Errorf("anthropic-beta = %v, want 两个值逐条保留（C5）", bv)
	}
	if v := got.Get("Anthropic-Future-Capability-Xyz"); v != "v99" {
		t.Errorf("未知 anthropic-* 头被过滤: %q（违反开放集合 C5）", v)
	}
	if v := got.Get("Authorization"); v != "Bearer obviously-fake-token" {
		t.Errorf("Authorization 被改写: %q", v)
	}
}

// TestContract_C6_ResponseHeadersPreserved（C6）：retry-after 必须保持整数秒、
// x-should-retry 与 anthropic-ratelimit-* 逐字保留——客户端靠它们区分
// 「临时限流」与「套餐额度用尽」，或决定等多久。
func TestContract_C6_ResponseHeadersPreserved(t *testing.T) {
	const retryAfter = "37" // 整数秒；被改成 HTTP 日期即违约
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "application/json")
		h.Set("Retry-After", retryAfter)
		h.Set("X-Should-Retry", "true")
		h.Set("Anthropic-Ratelimit-Unified-2025-Limit", "1000")
		h.Set("Anthropic-Ratelimit-Requests-Remaining", "99")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"限流"}}`))
	}))
	t.Cleanup(up.Close)
	proxyTS, _ := startProxy(t, mustURL(t, up.URL))

	resp := contractDo(t, proxyTS.URL, http.MethodPost, "/v1/messages",
		http.Header{"Content-Type": []string{"application/json"}}, []byte(matrixBody))
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 原样", resp.StatusCode)
	}
	for key, want := range map[string]string{
		"Retry-After":                            retryAfter,
		"X-Should-Retry":                         "true",
		"Anthropic-Ratelimit-Unified-2025-Limit": "1000",
		"Anthropic-Ratelimit-Requests-Remaining": "99",
	} {
		if got := resp.Header.Get(key); got != want {
			t.Errorf("头 %s = %q, want 原样 %q（C6）", key, got, want)
		}
	}
}

// TestContract_C7_UpstreamErrorVerbatim（C7）：上游错误体逐字节透传、状态码不变
// ——客户端靠错误文案匹配决定降级/重试，包壳即打断恢复路径。
func TestContract_C7_UpstreamErrorVerbatim(t *testing.T) {
	cases := []struct {
		status int
		body   string
	}{
		{http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"tools.0.custom_field: extra fields not permitted"}}`},
		{529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`},
	}
	for _, tc := range cases {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		proxyTS, _ := startProxy(t, mustURL(t, up.URL))
		resp := contractDo(t, proxyTS.URL, http.MethodPost, "/v1/messages",
			http.Header{"Content-Type": []string{"application/json"}}, []byte(matrixBody))
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		up.Close()
		if err != nil {
			t.Fatalf("status %d: 读响应: %v", tc.status, err)
		}
		if resp.StatusCode != tc.status {
			t.Errorf("status %d: 网关返回 %d——状态码必须不变（C7）", tc.status, resp.StatusCode)
		}
		if string(body) != tc.body {
			t.Errorf("status %d: 错误体被包壳/改写:\n got  %q\n want %q（C7）", tc.status, body, tc.body)
		}
	}
}

// TestContract_C8_SystemArrayAndCacheControl（C8）：system 数组原样（不合并成
// 字符串、不重排）、cache_control 标记逐字保留——违反后每轮按未缓存计费且无报错。
func TestContract_C8_SystemArrayAndCacheControl(t *testing.T) {
	up, snapshot := newCaptureUpstream(t)
	proxyTS, _ := startProxy(t, mustURL(t, up.URL))

	resp := contractDo(t, proxyTS.URL, http.MethodPost, "/v1/messages",
		http.Header{"Content-Type": []string{"application/json"}}, []byte(matrixBody))
	defer func() { _ = resp.Body.Close() }()

	got := snapshot()
	if !bytes.Equal(got.body, []byte(matrixBody)) {
		t.Fatalf("请求体被改写: 上游 %d 字节 / 客户端 %d 字节（C8：逐字节）", len(got.body), len(matrixBody))
	}
	var m struct {
		System []map[string]any `json:"system"`
	}
	if err := json.Unmarshal(got.body, &m); err != nil {
		t.Fatalf("上游请求体不是合法 JSON: %v", err)
	}
	if len(m.System) != 1 {
		t.Fatalf("system 形态被改写: %d 个块, want 1（合并成字符串即 C8 违约）", len(m.System))
	}
	if m.System[0]["type"] != "text" || m.System[0]["text"] != "你是一个诚实的助手" {
		t.Fatalf("system 内容被重排/改写: %+v", m.System[0])
	}
	if _, ok := m.System[0]["cache_control"]; !ok {
		t.Fatal("cache_control 标记丢失（无报错，但每轮都按未缓存输入计费）")
	}
}

// TestContract_C9_RequestBodyUntouched（C9）：默认路径不改写请求体——包括
// 「为了检查内容」的重写；多余空白、重复键、\uXXXX 转义、未知字段全部逐字到达。
func TestContract_C9_RequestBodyUntouched(t *testing.T) {
	const odd = `{  "model" : "claude-sonnet-4-5" ,"model":"claude-opus-4-1",` +
		`"future_field":{"nested":[1,2,3]},` +
		`"messages":[{"role":"user","content":"转义\u4e2d\u6587"}]  }`
	up, snapshot := newCaptureUpstream(t)
	proxyTS, _ := startProxy(t, mustURL(t, up.URL))

	resp := contractDo(t, proxyTS.URL, http.MethodPost, "/v1/messages",
		http.Header{"Content-Type": []string{"application/json"}}, []byte(odd))
	defer func() { _ = resp.Body.Close() }()

	if got := snapshot(); string(got.body) != odd {
		t.Fatalf("请求体被改写/规范化:\n got  %q\n want %q（C9：逐字节）", got.body, odd)
	}
}

// TestContract_C10_GatewayErrorShape（C10）：网关自身错误是 Anthropic 形状 JSON
// （不是 HTML 页），带 x-should-retry 标注重试语义。
func TestContract_C10_GatewayErrorShape(t *testing.T) {
	t.Run("413请求体超限", func(t *testing.T) {
		up, _ := newCaptureUpstream(t)
		proxyTS, p := startProxy(t, mustURL(t, up.URL))
		p.Limit = 64
		resp := contractDo(t, proxyTS.URL, http.MethodPost, "/v1/messages",
			http.Header{"Content-Type": []string{"application/json"}}, bytes.Repeat([]byte("x"), 100))
		defer func() { _ = resp.Body.Close() }()
		assertGatewayError(t, resp, http.StatusRequestEntityTooLarge, "request_too_large", "false")
	})
	t.Run("502上游不可达", func(t *testing.T) {
		dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := dead.URL
		dead.Close() // 先起再关：拿到一个确定不可用的回环端口
		proxyTS, _ := startProxy(t, mustURL(t, deadURL))
		resp := contractDo(t, proxyTS.URL, http.MethodPost, "/v1/messages",
			http.Header{"Content-Type": []string{"application/json"}}, []byte(matrixBody))
		defer func() { _ = resp.Body.Close() }()
		assertGatewayError(t, resp, http.StatusBadGateway, "api_error", "true")
	})
	t.Run("400读取请求体失败", func(t *testing.T) {
		up, _ := newCaptureUpstream(t)
		p := NewProxy(mustURL(t, up.URL))
		// 客户端上传中断的确定性等价物：请求体读取直接报错（直打 ServeHTTP，
		// 不经网络——审查 minor-2 要求把任务包 C10 承诺的 400 形态补齐）
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.Header.Set("Content-Type", "application/json")
		req.Body = io.NopCloser(iotest.ErrReader(errors.New("synthetic: 客户端上传中断")))
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		resp := rec.Result()
		defer func() { _ = resp.Body.Close() }()
		assertGatewayError(t, resp, http.StatusBadRequest, "invalid_request_error", "false")
	})
}

// TestContract_C12_IdentityHeadersForwarded（C12）：身份与提示头原样透传——
// v0.1 不消费它们，但「读取」与「转发」不冲突，绝不得剥除。
func TestContract_C12_IdentityHeadersForwarded(t *testing.T) {
	up, snapshot := newCaptureUpstream(t)
	proxyTS, _ := startProxy(t, mustURL(t, up.URL))

	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("X-Claude-Code-Session-Id", "sess_0123456789abcdef")
	h.Set("X-Claude-Code-Agent-Id", "agent_001")
	h.Set("X-Claude-Code-Parent-Agent-Id", "agent_000")
	h.Set("X-Client-Request-Id", "req_abc123")
	h.Set("Traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	h.Set("X-Claude-Code-Request-Class", "interactive")
	resp := contractDo(t, proxyTS.URL, http.MethodPost, "/v1/messages", h, []byte(matrixBody))
	defer func() { _ = resp.Body.Close() }()

	got := snapshot().header
	for k, want := range map[string]string{
		"X-Claude-Code-Session-Id":      "sess_0123456789abcdef",
		"X-Claude-Code-Agent-Id":        "agent_001",
		"X-Claude-Code-Parent-Agent-Id": "agent_000",
		"X-Client-Request-Id":           "req_abc123",
		"Traceparent":                   "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"X-Claude-Code-Request-Class":   "interactive",
	} {
		if v := got.Get(k); v != want {
			t.Errorf("头 %s = %q, want 原样 %q（C12）", k, v, want)
		}
	}
}

// TestContract_C13_MetadataUserIDNeverRejected（C13）：metadata.user_id 是一段
// JSON 字符串（可能含 fallback_check、嵌套引号），内容再怪也不得拒绝请求。
func TestContract_C13_MetadataUserIDNeverRejected(t *testing.T) {
	uid := `"{\"sub\":\"user_边缘\",\"fallback_check\":{\"hint\":\"{\\\"deep\\\":true}\"}}"`
	body := `{"model":"claude-sonnet-4-5","max_tokens":16,"metadata":{"user_id":` + uid +
		`},"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`
	up, snapshot := newCaptureUpstream(t)
	proxyTS, _ := startProxy(t, mustURL(t, up.URL))

	resp := contractDo(t, proxyTS.URL, http.MethodPost, "/v1/messages",
		http.Header{"Content-Type": []string{"application/json"}}, []byte(body))
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200（网关不得因 user_id 内容拒绝，C13）: %q", resp.StatusCode, b)
	}
	got := snapshot()
	if !bytes.Equal(got.body, []byte(body)) {
		t.Fatalf("含特殊 user_id 的请求体被改写:\n got  %q\n want %q", got.body, body)
	}
}

// TestContract_C14_BedrockEventstreamPassthrough（C14）：application/vnd.amazon.eventstream
// 不解析、透明透传、Content-Type 不变——转成 SSE 客户端就解析不了了。
func TestContract_C14_BedrockEventstreamPassthrough(t *testing.T) {
	blob := append([]byte{0x00, 0x00, 0x40, 0xFF}, bytes.Repeat([]byte{0xAB, 0x00, 0xFE}, 100)...)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(blob)
	}))
	t.Cleanup(up.Close)
	proxyTS, _ := startProxy(t, mustURL(t, up.URL))

	resp := contractDo(t, proxyTS.URL, http.MethodPost, "/v1/messages",
		http.Header{"Content-Type": []string{"application/json"}}, []byte(matrixBody))
	defer func() { _ = resp.Body.Close() }()

	if ct := resp.Header.Get("Content-Type"); ct != "application/vnd.amazon.eventstream" {
		t.Fatalf("Content-Type = %q, want 原样（C14：不解析不改写）", ct)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读响应: %v", err)
	}
	if !bytes.Equal(body, blob) {
		t.Fatalf("二进制流被改写: 客户端 %d 字节 / 上游 %d 字节（C14）", len(body), len(blob))
	}
}

// TestProxy_MockUpstreamEndToEnd 兑现 T1.5 挂账「mock↔泵跨包端到端」：脚本化 mock
// 上游经 Proxy 全链路到客户端。Generator 以脚本种子确定性产出（T1.3 验收 2，
// New 时建 rng、单请求内顺序消耗），故「同种子两实例」——直连参考 + 经代理——
// 对同一请求逐字节相同，可做全链路零改写断言。
func TestProxy_MockUpstreamEndToEnd(t *testing.T) {
	newScript := func() *mock.Script {
		return &mock.Script{
			Seed: 7,
			Routes: []mock.Route{{
				Match: mock.Match{},
				Respond: mock.Respond{
					Kind:      "stream",
					Text:      mock.TextConfig{Chunks: 3, ChunkChars: 5},
					PingEvery: 2,
				},
			}},
		}
	}
	startMock := func() string {
		srv, err := mock.New(newScript())
		if err != nil {
			t.Fatalf("装配 mock: %v", err)
		}
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(func() {
			ts.Close()
			_ = srv.Close()
		})
		return ts.URL
	}
	refURL := startMock()    // 参考侧：mock 直连
	behindURL := startMock() // 被测侧：Proxy → mock
	proxyTS, _, getR, getE := startPumpProxy(t, mustURL(t, behindURL))

	want := readAllViaProxy(t, refURL)
	got := readAllViaProxy(t, proxyTS.URL)
	if !bytes.Equal(got, want) {
		t.Fatalf("全链路改写了 mock 产出: 经代理 %d 字节 / 直连 %d 字节", len(got), len(want))
	}

	evs := getE()
	if len(evs) == 0 || evs[0].Type != "message_start" || evs[len(evs)-1].Type != "message_stop" {
		var first, last string
		if len(evs) > 0 {
			first, last = evs[0].Type, evs[len(evs)-1].Type
		}
		t.Fatalf("事件序列不完整: 首 %q 尾 %q（共 %d 个，C3）", first, last, len(evs))
	}
	pings := 0
	for _, ev := range evs {
		if ev.Type == "ping" {
			pings++
		}
	}
	if pings == 0 {
		t.Fatal("ping_every=2 但未解析出 ping——ping 生成或透传断了")
	}
	rs := waitForPumpResults(t, getR, 1, 2*time.Second)
	if rs[0].Truncated || rs[0].ParseErrs != 0 || rs[0].Err != nil {
		t.Fatalf("泵收尾不干净: %+v", rs[0])
	}
}
