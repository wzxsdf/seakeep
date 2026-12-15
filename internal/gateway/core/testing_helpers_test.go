package core

// testing_helpers_test.go 是行为测试与契约测试共享的测试基建（T1.6 审查 nit-1 的
// 挂账兑现：原先分散在 proxy_test.go / pump_test.go，行为层重构会连带契约层编译
// 失败——现在抽到中立文件，授权边界清晰：改这里的签名必须同步全部使用方）。
// 纯移动，零行为变化（PR 按 §8.3 披露）。

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/sse"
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

// sseFrame 构造一个 SSE 帧（\n\n 分帧）。
func sseFrame(event, data string) []byte {
	return []byte("event: " + event + "\ndata: " + data + "\n\n")
}

// newEventStreamUpstream 起一个按 frames 顺序吐 SSE 帧的上游：帧间隔 gap，
// 记录每帧发出时刻（写前取时），handler 退出时关闭 done。
func newEventStreamUpstream(t *testing.T, frames [][]byte, gap time.Duration) (*httptest.Server, func() []time.Time, <-chan struct{}) {
	t.Helper()
	var mu sync.Mutex
	var times []time.Time
	done := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 带真实长度的 Content-Length：流式路径必须剥掉（§6.1 dropCL，审查 minor-3
		// 的回归陷阱——若代理漏剥，readAllViaProxy 的断言会抓到）
		total := 0
		for _, f := range frames {
			total += len(f)
		}
		w.Header().Set("Content-Length", strconv.Itoa(total))
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		for i, f := range frames {
			mu.Lock()
			times = append(times, time.Now())
			mu.Unlock()
			if _, err := w.Write(f); err != nil {
				break
			}
			if fl != nil {
				fl.Flush()
			}
			if gap > 0 && i < len(frames)-1 {
				time.Sleep(gap)
			}
		}
		close(done)
	}))
	t.Cleanup(ts.Close)
	return ts, func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Time(nil), times...)
	}, done
}

// startPumpProxy 起挂在 Proxy 上的测试代理，收集泵收尾结果与解析出的事件。
func startPumpProxy(t *testing.T, upstream *url.URL) (*httptest.Server, *Proxy, func() []PumpResult, func() []sse.Event) {
	t.Helper()
	p := NewProxy(upstream)
	var mu sync.Mutex
	var results []PumpResult
	var events []sse.Event
	p.OnPumpDone = func(r PumpResult) {
		mu.Lock()
		results = append(results, r)
		mu.Unlock()
	}
	p.OnStreamEvent = func(ev sse.Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}
	ts := httptest.NewServer(p)
	t.Cleanup(func() {
		p.Client.CloseIdleConnections()
		ts.Close()
	})
	return ts, p, func() []PumpResult {
			mu.Lock()
			defer mu.Unlock()
			return append([]PumpResult(nil), results...)
		}, func() []sse.Event {
			mu.Lock()
			defer mu.Unlock()
			return append([]sse.Event(nil), events...)
		}
}

// readAllViaProxy 经代理发一个标准 POST 并读到 EOF，返回收到的全部字节。
func readAllViaProxy(t *testing.T, target string) []byte {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(target+"/v1/messages?beta=true", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post %s: %v", target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	// minor-3 回归：SSE 响应不得携带 Content-Length（§6.1 流式无定长，代理必须剥掉；
	// 上游 newEventStreamUpstream 特意带了真实 CL）
	if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, "text/event-stream") {
		if cl := resp.Header.Get("Content-Length"); cl != "" {
			t.Errorf("流式响应带 Content-Length %q（dropCL 未生效）", cl)
		}
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读响应流: %v", err)
	}
	return body
}

// readFrameArrivals 逐帧读 SSE 流，返回每帧（空行）到达时刻。
func readFrameArrivals(t *testing.T, target string, n int) []time.Time {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(target+"/v1/messages?beta=true", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	br := bufio.NewReader(resp.Body)
	var ats []time.Time
	for len(ats) < n {
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("读第 %d 帧时失败: %v", len(ats), err)
		}
		if len(bytes.TrimSpace(line)) == 0 { // 空行 = 帧尾：此刻记「到达」
			ats = append(ats, time.Now())
		}
	}
	return ats
}

// waitForPumpResults 轮询等待泵收尾结果达到 n 个（轮询+截止时间，不 sleep 断言）。
func waitForPumpResults(t *testing.T, get func() []PumpResult, n int, timeout time.Duration) []PumpResult {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rs := get()
		if len(rs) >= n {
			return rs
		}
		if time.Now().After(deadline) {
			t.Fatalf("泵收尾结果 %d/%d 未在 %v 内上报", len(rs), n, timeout)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
