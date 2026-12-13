package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// matrixBody 覆盖 C8/C9 的关键元素：system 数组（不合并/不重排）、cache_control、
// tools、metadata.user_id（JSON 字符串）、未知顶层字段（C5/C9 开放集合）。
const matrixBody = `{"model":"claude-sonnet-4-5","max_tokens":64,"stream":true,
"system":[{"type":"text","text":"你是一个诚实的助手","cache_control":{"type":"ephemeral"}}],
"tools":[{"name":"get_weather","description":"查天气","input_schema":{"type":"object"}}],
"messages":[{"role":"user","content":[{"type":"text","text":"上海明天天气如何"}]}],
"metadata":{"user_id":"{\"sub\":\"user-1\",\"fallback_check\":true}"},
"some_future_field":{"beta_paired":true}}`

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("解析地址 %q: %v", raw, err)
	}
	return u
}

// startProxy 把 Proxy 挂到回环随机端口；空闲连接与服务器都在测试结束时回收。
func startProxy(t *testing.T, upstream *url.URL) (*httptest.Server, *Proxy) {
	t.Helper()
	p := NewProxy(upstream)
	ts := httptest.NewServer(p)
	t.Cleanup(func() {
		if p.Client != nil { // 红阶段的桩可能没装配 Client
			p.Client.CloseIdleConnections()
		}
		ts.Close()
	})
	return ts, p
}

// capturedRequest 是上游收到的请求快照（用于断言「上游看到了什么」）。
type capturedRequest struct {
	method   string
	path     string
	rawQuery string
	host     string
	header   http.Header
	body     []byte
}

// newCaptureUpstream 起一个记录收到的请求、固定回 200 "ok" 的上游。
func newCaptureUpstream(t *testing.T) (*httptest.Server, func() capturedRequest) {
	t.Helper()
	var mu sync.Mutex
	var got capturedRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "读取失败", http.StatusBadRequest)
			return
		}
		mu.Lock()
		got = capturedRequest{
			method: r.Method, path: r.URL.EscapedPath(), rawQuery: r.URL.RawQuery,
			host: r.Host, header: r.Header.Clone(), body: body,
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(ts.Close)
	return ts, func() capturedRequest {
		mu.Lock()
		defer mu.Unlock()
		return got
	}
}

// TestProxy_HeaderMatrix 是验收 1：C5（头开放集合逐值透传）+ C8（system/cache_control
// 原样）+ C9（请求体逐字节）。口径：头值逐字节、头名集合大小写不敏感（Go 栈做 MIME
// 规范化，HTTP/1.1 头名大小写不敏感，语义等价）；请求体严格逐字节。
func TestProxy_HeaderMatrix(t *testing.T) {
	ts, get := newCaptureUpstream(t)
	proxyTS, _ := startProxy(t, mustURL(t, ts.URL))

	req, _ := http.NewRequest(http.MethodPost, proxyTS.URL+"/v1/messages?beta=true&x=1",
		strings.NewReader(matrixBody))
	req.Header.Set("Anthropic-Version", "2023-06-01")
	req.Header.Add("Anthropic-Beta", "prompt-caching-2024-07-31")
	req.Header.Add("Anthropic-Beta", "interleaved-thinking-2025-05-14")
	req.Header.Set("Authorization", "Bearer sk-ant-fake")
	req.Header.Set("Anthropic-Workspace-Id", "ws_123")
	req.Header.Set("Anthropic-Unknown-Extension", "open-set-value") // C5：开放集合不做白名单
	req.Header.Set("X-App-Header", "also-kept")                     // 非 anthropic 头同样透传
	req.Header.Set("User-Agent", "claude-cli/1.0.0 (external, cli)")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求经代理失败: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	_, _ = io.Copy(io.Discard, resp.Body)

	got := get()
	for _, c := range []struct {
		key  string
		want []string
	}{
		{"Anthropic-Version", []string{"2023-06-01"}},
		{"Anthropic-Beta", []string{"prompt-caching-2024-07-31", "interleaved-thinking-2025-05-14"}},
		{"Authorization", []string{"Bearer sk-ant-fake"}},
		{"Anthropic-Workspace-Id", []string{"ws_123"}},
		{"Anthropic-Unknown-Extension", []string{"open-set-value"}},
		{"X-App-Header", []string{"also-kept"}},
		{"User-Agent", []string{"claude-cli/1.0.0 (external, cli)"}},
	} {
		if gotVals := got.header.Values(c.key); !reflect.DeepEqual(gotVals, c.want) {
			t.Errorf("头 %s = %v, want %v（C5：逐值透传、多值保序）", c.key, gotVals, c.want)
		}
	}
	// 设计 §6.1：Accept-Encoding 改写为 identity（不在 C5 必须原样清单内），为 T1.5 泵解析铺路。
	if v := got.header.Get("Accept-Encoding"); v != "identity" {
		t.Errorf("Accept-Encoding = %q, want identity", v)
	}
	// C8/C9：请求体逐字节——system 数组、cache_control、未知字段全部原样到达。
	if !bytes.Equal(got.body, []byte(matrixBody)) {
		t.Fatalf("请求体被改写：客户端 %d 字节，上游收到 %d 字节", len(matrixBody), len(got.body))
	}
	// 验收 2 的 Host 部分：换成上游。
	if want := strings.TrimPrefix(ts.URL, "http://"); got.host != want {
		t.Errorf("上游看到 Host = %q, want %q", got.host, want)
	}
	if got.path != "/v1/messages" || got.rawQuery != "beta=true&x=1" {
		t.Errorf("path/query = %q / %q, want /v1/messages + beta=true&x=1（含 ?beta=true 保留）",
			got.path, got.rawQuery)
	}
	// 设计 §6.1：响应侧追加诊断头；T1.4 单次 attempt 恒为 1。
	if v := resp.Header.Get("X-Seakeep-Attempts"); v != "1" {
		t.Errorf("X-Seakeep-Attempts = %q, want 1", v)
	}
}

// TestStripHopByHop 是逐跳头去除逻辑的单元断言（Go 的 Transport 自带剥离，
// 端到端集成测不出「是我们的代码去的」；这里白盒钉住本包自己的处理）。
func TestStripHopByHop(t *testing.T) {
	h := http.Header{}
	h.Set("Connection", "X-Hop-By-Hop, Keep-Alive")
	h.Set("X-Hop-By-Hop", "listed-in-connection")
	h.Set("Keep-Alive", "timeout=5")
	h.Set("Te", "trailers")
	h.Set("Trailer", "X-Sum")
	h.Set("Transfer-Encoding", "chunked")
	h.Set("Upgrade", "h2c")
	h.Set("Proxy-Authorization", "Basic ZmFrZQ==")
	h.Set("Proxy-Connection", "keep-alive")
	h.Set("Anthropic-Version", "2023-06-01") // 端到端头，必须保留

	stripHopByHop(h)

	for _, k := range []string{
		"Connection", "X-Hop-By-Hop", "Keep-Alive", "Te", "Trailer",
		"Transfer-Encoding", "Upgrade", "Proxy-Authorization", "Proxy-Connection",
	} {
		if h.Get(k) != "" {
			t.Errorf("逐跳头 %s 未被去除", k)
		}
	}
	if h.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatal("误删了端到端头")
	}
}

// TestProxy_TargetOnlyFromConfig 是验收 5：伪造 Host / 请求字段都不能改变目标。
func TestProxy_TargetOnlyFromConfig(t *testing.T) {
	ts, get := newCaptureUpstream(t)
	proxyTS, _ := startProxy(t, mustURL(t, ts.URL))

	req, _ := http.NewRequest(http.MethodPost, proxyTS.URL+"/v1/messages?beta=true",
		strings.NewReader(matrixBody))
	req.Host = "evil.example:9999"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求经代理失败: %v", err)
	}
	_ = resp.Body.Close()

	want := strings.TrimPrefix(ts.URL, "http://")
	if got := get(); got.host != want {
		t.Fatalf("上游看到 Host = %q, want 配置的上游 %q（伪造 Host 未被替换）", got.host, want)
	}
}

// TestProxy_UpstreamErrorPassthrough 是验收 4：4xx/5xx 的状态码、头、体原样到达（C6/C7）。
func TestProxy_UpstreamErrorPassthrough(t *testing.T) {
	const errBody = `{"type":"error","error":{"type":"rate_limit_error","message":"Number of request tokens has exceeded your per-minute rate limit","request_id":"req_abc"}}`

	cases := []struct {
		name    string
		status  int
		headers map[string]string
	}{
		{"429 限流形状（C6 的头全套）", http.StatusTooManyRequests, map[string]string{
			"Retry-After":    "17",
			"X-Should-Retry": "true",
			"Anthropic-Ratelimit-Unified-Ratelimit-Limit":     "100",
			"Anthropic-Ratelimit-Unified-Ratelimit-Remaining": "0",
			"Anthropic-Ratelimit-Unified-Ratelimit-Reset":     "2026-12-12T00:00:00Z",
			"Request-Id":   "req_abc",
			"Content-Type": "application/json",
		}},
		{"500 服务器错误", http.StatusInternalServerError, map[string]string{
			"X-Should-Retry": "true", "Content-Type": "application/json", "Request-Id": "req_500",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.Header().Set("Connection", "X-Resp-Hop") // 响应侧逐跳头：代理必须去
				w.Header().Set("X-Resp-Hop", "drop-me")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(errBody))
			}))
			defer up.Close()
			proxyTS, _ := startProxy(t, mustURL(t, up.URL))

			resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
			if err != nil {
				t.Fatalf("请求经代理失败: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()

			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d（C7：状态码不变）", resp.StatusCode, tc.status)
			}
			for k, want := range tc.headers {
				if got := resp.Header.Get(k); got != want {
					t.Errorf("头 %s = %q, want %q（C6：原样保留）", k, got, want)
				}
			}
			if resp.Header.Get("X-Resp-Hop") != "" {
				t.Error("响应逐跳头 X-Resp-Hop 未去除")
			}
			body, _ := io.ReadAll(resp.Body)
			if string(body) != errBody {
				t.Fatalf("错误体被改写（C7）：\n got  %q\n want %q", body, errBody)
			}
		})
	}
}

// TestCopyResponseHeader 白盒钉住响应头处理（审查 minor-1 改指存活函数：
// 旧的 copyResponse 已删除，生产路径是 copyResponseHeader + copyBuffered/pumpStream）：
// 逐跳头去除、其余头原样、诊断头、dropCL 仅流式（minor-3 的单元回归面）。
// 响应体路径由 TestProxy_UpstreamErrorPassthrough（缓冲）与泵的各集成测试覆盖。
func TestCopyResponseHeader(t *testing.T) {
	up := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header: http.Header{
			"Content-Type":   []string{"application/json"},
			"Retry-After":    []string{"17"},
			"X-Should-Retry": []string{"true"},
			"Connection":     []string{"X-Resp-Hop"},
			"X-Resp-Hop":     []string{"drop-me"},
			"Content-Length": []string{"99"},
		},
	}

	t.Run("缓冲路径保留 Content-Length", func(t *testing.T) {
		rec := httptest.NewRecorder()
		copyResponseHeader(rec, up, 1, false)
		for key, want := range map[string]string{
			"Content-Type":       "application/json",
			"Retry-After":        "17",
			"X-Should-Retry":     "true",
			"Content-Length":     "99",
			"X-Seakeep-Attempts": "1",
		} {
			if got := rec.Header().Get(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		for _, k := range []string{"Connection", "X-Resp-Hop"} {
			if rec.Header().Get(k) != "" {
				t.Errorf("响应逐跳头 %s 未去除", k)
			}
		}
	})

	t.Run("流式路径剥 Content-Length", func(t *testing.T) {
		rec := httptest.NewRecorder()
		copyResponseHeader(rec, up, 1, true)
		if got := rec.Header().Get("Content-Length"); got != "" {
			t.Errorf("dropCL=true 时 Content-Length = %q, want 空（§6.1）", got)
		}
		if got := rec.Header().Get("Retry-After"); got != "17" {
			t.Errorf("dropCL 误伤了其他头: Retry-After = %q", got)
		}
	})
}

func TestProxy_RedirectNotFollowed(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusFound)
	}))
	defer up.Close()
	proxyTS, _ := startProxy(t, mustURL(t, up.URL))

	// 测试客户端自身不跟随，才能看见代理给出的第一手响应。
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Post(proxyTS.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("请求经代理失败: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302（代理不跟随重定向，§6.1）", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/elsewhere" {
		t.Fatalf("Location = %q, want /elsewhere", loc)
	}
}

// TestProxy_BodyTooLarge413 是验收 3：超限 → 413 + Anthropic 形状 JSON（C10）。
func TestProxy_BodyTooLarge413(t *testing.T) {
	up, get := newCaptureUpstream(t)
	proxyTS, p := startProxy(t, mustURL(t, up.URL))
	p.Limit = 64

	// 恰好等于上限：放行到上游。
	resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/octet-stream", bytes.NewReader(newBytes(t, 64, 7)))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("恰在上限内的 status = %d, want 200", resp.StatusCode)
	}
	_ = resp.Body.Close()
	if n := len(get().body); n != 64 {
		t.Fatalf("上游收到 %d 字节, want 64", n)
	}

	// 超限 1 字节：413 + Anthropic 形状。
	resp, err = http.Post(proxyTS.URL+"/v1/messages", "application/octet-stream", bytes.NewReader(newBytes(t, 65, 7)))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json（C10）", ct)
	}
	if v := resp.Header.Get("X-Should-Retry"); v != "false" {
		t.Fatalf("X-Should-Retry = %q, want false（413 是 Fatal，重试无意义，§6.4）", v)
	}
	b, _ := io.ReadAll(resp.Body)
	var shape struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b, &shape); err != nil {
		t.Fatalf("网关错误体不是 JSON（C10）: %v; body=%q", err, b)
	}
	if shape.Type != "error" || shape.Error.Type != "request_too_large" {
		t.Fatalf("错误形状不符: %+v", shape)
	}
}

// TestProxy_InvalidJSONStillForwarded：C9 的字面含义——网关不因「看不懂内容」拦截请求。
func TestProxy_InvalidJSONStillForwarded(t *testing.T) {
	ts, get := newCaptureUpstream(t)
	proxyTS, _ := startProxy(t, mustURL(t, ts.URL))

	const junk = "这||不是 JSON{{!!"
	resp, err := http.Post(proxyTS.URL+"/v1/messages?beta=true", "application/json", strings.NewReader(junk))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200（解析失败不影响转发）", resp.StatusCode)
	}
	if got := get(); string(got.body) != junk {
		t.Fatalf("非法 JSON 的请求体被改动: got %q, want %q", got.body, junk)
	}
}

// TestProxy_UpstreamUnavailable502：传输失败是网关自身的错误，必须是 Anthropic 形状（C10），
// 且按 §6.4 归为 Transient——给客户端 x-should-retry: true。
func TestProxy_UpstreamUnavailable502(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rawUp := up.URL
	up.Close() // 先起再关：拿到一个确定不可用的回环端口

	proxyTS, _ := startProxy(t, mustURL(t, rawUp))

	resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	if v := resp.Header.Get("X-Should-Retry"); v != "true" {
		t.Fatalf("X-Should-Retry = %q, want true（传输失败属 Transient，§6.4）", v)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json（C10）", ct)
	}
	b, _ := io.ReadAll(resp.Body)
	var shape struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b, &shape); err != nil {
		t.Fatalf("网关错误体不是 JSON（C10）: %v; body=%q", err, b)
	}
	if shape.Type != "error" || shape.Error.Type != "api_error" {
		t.Fatalf("错误形状不符: %+v", shape)
	}
}

// TestBuildUpstreamRequest_Replayable：单次 attempt 也要为后续重试铺路——
// 同一份字节可重放（GetBody），目标只由配置决定，Host 换成上游。
func TestBuildUpstreamRequest_Replayable(t *testing.T) {
	up := mustURL(t, "http://127.0.0.1:9001") // 不必真实监听：只看构造结果
	const body = `{"model":"m"}`
	snap := &Request{
		Method:   http.MethodPost,
		Path:     "/v1/messages",
		RawQuery: "beta=true",
		Header:   http.Header{"Anthropic-Version": []string{"2023-06-01"}},
		Body:     []byte(body),
	}
	out, err := buildUpstreamRequest(context.Background(), &Proxy{Upstream: up}, snap)
	if err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}

	if got := out.URL.String(); got != "http://127.0.0.1:9001/v1/messages?beta=true" {
		t.Fatalf("目标 URL = %q, want 配置上游 + 原样路径查询", got)
	}
	if out.Host != "127.0.0.1:9001" {
		t.Fatalf("Host = %q（必须换成上游）", out.Host)
	}
	if out.ContentLength != int64(len(body)) {
		t.Fatalf("ContentLength = %d, want %d", out.ContentLength, len(body))
	}
	if out.GetBody == nil {
		t.Fatal("GetBody 缺失——后续 attempt 无法重放同一份字节（§6.1）")
	}
	replay, err := out.GetBody()
	if err != nil {
		t.Fatalf("GetBody: %v", err)
	}
	defer func() { _ = replay.Close() }()
	replayBody, _ := io.ReadAll(replay)
	if string(replayBody) != body {
		t.Fatalf("重放字节不一致: %q", replayBody)
	}
	if out.Header.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatal("透传头丢失")
	}
	if out.Header.Get("Accept-Encoding") != "identity" {
		t.Fatal("Accept-Encoding 必须是 identity（设计 §6.1）")
	}
}

// TestProxy_ConcurrentRequests：共享一个 Proxy 并发打满，-race 下每个请求的字节
// 都完好（模拟 T3.9/T3.10 给网关打并行流量的最低标准）。
func TestProxy_ConcurrentRequests(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(body)
		w.Header().Set("X-Body-Sha256", hex.EncodeToString(sum[:]))
		_, _ = w.Write(body)
	}))
	defer up.Close()
	proxyTS, _ := startProxy(t, mustURL(t, up.URL))

	const n = 8
	rng := rand.New(rand.NewSource(42)) // 固定种子（testutil 挂账 T3.1）
	bodies := make([][]byte, n)
	for i := range bodies {
		bodies[i] = make([]byte, 4096)
		_, _ = rng.Read(bodies[i])
	}

	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/octet-stream", bytes.NewReader(bodies[i]))
			if err != nil {
				errs[i] = err
				return
			}
			defer func() { _ = resp.Body.Close() }()
			got, err := io.ReadAll(resp.Body)
			if err != nil {
				errs[i] = err
				return
			}
			if !bytes.Equal(got, bodies[i]) {
				errs[i] = fmt.Errorf("响应体与请求体不一致（%d vs %d 字节）", len(got), len(bodies[i]))
			}
			if resp.Header.Get("X-Body-Sha256") == "" {
				errs[i] = fmt.Errorf("响应缺 X-Body-Sha256 头")
			}
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("并发请求 %d: %v", i, err)
		}
	}
}

// TestProxy_EscapedPathPreserved 是审查 major-1 的回归测试：路径的转义形式
// 必须原样到达上游——%2F 是路径语义的一部分，被二次转义成 %252F 就是字节失真
// （验收 2「路径保留」含转义形式）。
func TestProxy_EscapedPathPreserved(t *testing.T) {
	ts, get := newCaptureUpstream(t)
	proxyTS, _ := startProxy(t, mustURL(t, ts.URL))

	cases := []struct {
		name      string
		target    string
		wantPath  string
		wantQuery string
	}{
		{"路径里的 %2F 原样保留", "/v1/messages%2Fx?beta=true", "/v1/messages%2Fx", "beta=true"},
		{"路径里的 %20 原样保留", "/v1/messages%20x?beta=true", "/v1/messages%20x", "beta=true"},
		{"普通路径不受影响", "/v1/messages?beta=true", "/v1/messages", "beta=true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := http.Post(proxyTS.URL+tc.target, "application/json", strings.NewReader(matrixBody))
			if err != nil {
				t.Fatalf("请求经代理失败: %v", err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			got := get()
			if got.path != tc.wantPath {
				t.Fatalf("上游收到路径 %q, want %q（转义形式必须原样）", got.path, tc.wantPath)
			}
			if got.rawQuery != tc.wantQuery {
				t.Fatalf("上游收到查询串 %q, want %q", got.rawQuery, tc.wantQuery)
			}
		})
	}
}

// TestBuildUpstreamRequest_StripsHopByHop 是 T1.4 审查 minor-2 的调用点断言：
// TestStripHopByHop 只白盒钉住函数本身，变异删掉 buildUpstreamRequest 里的调用
// 无人察觉（审查变异 M1 存活）。快照可能来自回放/chaos（含逐跳头），构造点必须二次防御。
func TestBuildUpstreamRequest_StripsHopByHop(t *testing.T) {
	up := mustURL(t, "http://127.0.0.1:9001")
	snap := &Request{
		Method: http.MethodPost,
		Path:   "/v1/messages",
		Header: http.Header{
			"Connection":          []string{"X-Hop, Keep-Alive"},
			"X-Hop":               []string{"listed"},
			"Keep-Alive":          []string{"timeout=5"},
			"Te":                  []string{"trailers"},
			"Trailer":             []string{"X-Sum"},
			"Transfer-Encoding":   []string{"chunked"},
			"Upgrade":             []string{"h2c"},
			"Proxy-Authorization": []string{"Basic ZmFrZQ=="},
			"Anthropic-Version":   []string{"2023-06-01"}, // 端到端头，必须保留
		},
		Body: []byte("{}"),
	}
	out, err := buildUpstreamRequest(context.Background(), &Proxy{Upstream: up}, snap)
	if err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}
	for _, k := range []string{
		"Connection", "X-Hop", "Keep-Alive", "Te", "Trailer",
		"Transfer-Encoding", "Upgrade", "Proxy-Authorization",
	} {
		if out.Header.Get(k) != "" {
			t.Errorf("逐跳头 %s 未在构造点去除（minor-2）", k)
		}
	}
	if out.Header.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatal("误删了端到端头")
	}
}
