package core

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/retry"
)

// ---- T3.2 a 段：前导缓冲与安全重试窗口（ADR-0004）----
// 决策位注入（RetryFactory，nil = 现状单次语义）；生产接线归 b 段。
// 窗口语义：首个内容证据之前的原始字节进有界缓冲、绝不写给客户端；窗口内失败
// （建连/HTTP 失败响应/前导断开/前导内流内 error）→ 决策 → 重试或按失败源如实交付；
// 进入 Streaming 后任何失败不重试、不伪造（验收 2）。

// scriptedRetrier 按序吐出注入的决策（耗尽后重复最后一个），并记录每次收到的
// 分类事实与等待请求——测试用它把「决策」变成确定剧本。每请求一个实例。
type scriptedRetrier struct {
	mu     sync.Mutex
	ds     []retry.Decision
	i      int
	facts  []retry.Facts
	waited []time.Duration
}

func (s *scriptedRetrier) Decide(f retry.Facts) retry.Decision {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.facts = append(s.facts, f)
	d := s.ds[len(s.ds)-1]
	if s.i < len(s.ds) {
		d = s.ds[s.i]
		s.i++
	}
	return d
}

func (s *scriptedRetrier) Wait(_ context.Context, d time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waited = append(s.waited, d)
	return true
}

func retryNow() retry.Decision { return retry.Decision{Retry: true} }

// startWindowProxy 用裸 NewProxy 装配（不经 startPumpProxy 的 hook 包装），
// 可选 OnRequestDone 观测。构造完成后再进 httptest，杜绝装配竞态。
func startWindowProxy(t *testing.T, upstream *url.URL, factory func() RetryController, onDone func(RequestInfo)) *httptest.Server {
	t.Helper()
	p := NewProxy(upstream)
	p.RetryFactory = factory
	if onDone != nil {
		p.OnRequestDone = onDone
	}
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })
	return ts
}

// windowPost 发一个标准 /v1/messages 请求并返回状态码与完整响应体。
func windowPost(t *testing.T, target string) (int, []byte) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(target+"/v1/messages?beta=true", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读响应体: %v", err)
	}
	return resp.StatusCode, body
}

// scriptedStreamUpstream 按「每次调用的剧本」响应 SSE：脚本返回 nil 表示原样断开
// （EOF），返回帧序列则写完即断。供窗口测试构造多 attempt 场景。
func scriptedStreamUpstream(t *testing.T, script func(n int) [][]byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := int(calls.Add(1))
		w.Header().Set("Content-Type", "text/event-stream")
		for _, f := range script(n) {
			_, _ = w.Write(f)
		}
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}))
	t.Cleanup(func() { ts.Close() })
	return ts, &calls
}

var (
	winStart = sseFrame("message_start", `{"message":{"id":"msg_win"}}`)
	winFull  = [][]byte{
		winStart,
		sseFrame("content_block_start", `{"index":0,"type":"text"}`),
		sseFrame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"ok"}}`),
		sseFrame("content_block_stop", `{"index":0}`),
		sseFrame("message_delta", `{"delta":{"stop_reason":"end_turn"}}`),
		sseFrame("message_stop", `{}`),
	}
	winErrEvent = sseFrame("error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
)

// 验收 1（core 层形态）：第一个 attempt 在 message_start 之后发流内 error 再断开 →
// 客户端完全看不到失败 attempt（字节等式只可能是第二个 attempt 的完整成功流）。
func TestWindowInStreamErrorRetriedInvisibly(t *testing.T) {
	up, calls := scriptedStreamUpstream(t, func(n int) [][]byte {
		if n == 1 {
			return [][]byte{winStart, winErrEvent} // 前导内 error 后断开
		}
		return winFull
	})
	var info atomic.Value
	ts := startWindowProxy(t, mustURL(t, up.URL), func() RetryController {
		return &scriptedRetrier{ds: []retry.Decision{retryNow()}}
	}, func(ri RequestInfo) { info.Store(ri) })

	status, body := windowPost(t, ts.URL)
	if status != 200 {
		t.Fatalf("status = %d, want 200", status)
	}
	want := bytes.Join(winFull, nil)
	if !bytes.Equal(body, want) {
		t.Fatalf("客户端字节不是成功流原文（失败 attempt 泄漏或被改写）：got %d bytes, want %d bytes", len(body), len(want))
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("上游被调用 %d 次, want 2（一次失败 + 一次成功）", got)
	}
	ri := info.Load().(RequestInfo)
	if ri.Status != 200 || ri.Truncated || ri.Err != nil {
		t.Fatalf("收尾快照不干净: status=%d truncated=%v err=%v", ri.Status, ri.Truncated, ri.Err)
	}
	// 跨 attempt 事实归属：Events 只含成功 attempt 的事件（失败 attempt 的 2 帧不计入）
	if ri.Events != 6 {
		t.Fatalf("Events = %d, want 6（只算交付 attempt）", ri.Events)
	}
}

// 验收 2：首个 content_block_start 之后的任何失败不重试——决策器一次都不被咨询，
// 客户端收到的就是截断前的原始字节（无伪造的 message_stop）。
func TestWindowNoRetryAfterContentStarted(t *testing.T) {
	truncated := [][]byte{
		winStart,
		sseFrame("content_block_start", `{"index":0,"type":"text"}`),
		sseFrame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"half"}}`),
	}
	up, calls := scriptedStreamUpstream(t, func(n int) [][]byte { return truncated })
	r := &scriptedRetrier{ds: []retry.Decision{retryNow()}}
	ts := startWindowProxy(t, mustURL(t, up.URL), func() RetryController { return r }, nil)

	status, body := windowPost(t, ts.URL)
	if status != 200 {
		t.Fatalf("status = %d, want 200（头已在窗口出口写出）", status)
	}
	want := bytes.Join(truncated, nil)
	if !bytes.Equal(body, want) {
		t.Fatalf("截断流被改写/伪造收尾: got %d bytes, want %d bytes", len(body), len(want))
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("上游被调用 %d 次, want 1（窗口外不重试）", got)
	}
	r.mu.Lock()
	consulted := len(r.facts)
	r.mu.Unlock()
	if consulted != 0 {
		t.Fatalf("决策器被咨询 %d 次, want 0（内容开始后失败不走决策）", consulted)
	}
}

// 口径 2：无内容块的完整流（message_stop 在前导内到达，如空消息）按成功在窗口出口
// 一次性放行——不是失败，决策器不被咨询，字节等式保持。
func TestWindowCompleteStreamWithoutContentFlushed(t *testing.T) {
	noContent := [][]byte{
		winStart,
		sseFrame("message_delta", `{"delta":{"stop_reason":"end_turn"}}`),
		sseFrame("message_stop", `{}`),
	}
	up, calls := scriptedStreamUpstream(t, func(n int) [][]byte { return noContent })
	r := &scriptedRetrier{ds: []retry.Decision{retryNow()}}
	ts := startWindowProxy(t, mustURL(t, up.URL), func() RetryController { return r }, nil)

	status, body := windowPost(t, ts.URL)
	if status != 200 {
		t.Fatalf("status = %d, want 200", status)
	}
	want := bytes.Join(noContent, nil)
	if !bytes.Equal(body, want) {
		t.Fatalf("无内容完整流未原样放行: got %d bytes, want %d bytes", len(body), len(want))
	}
	if got := calls.Load(); got != 1 || func() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.facts) }() != 0 {
		t.Fatalf("成功流不应触发重试路径: calls=%d", calls.Load())
	}
}

// 前导内 EOF（未见内容也未见 message_stop）= Transient 可重试；attempt 上限耗尽 →
// 网关形状错误（此刻客户端零字节，502 是安全且符合 C10 的交付）。
func TestWindowPreambleEOFExhaustedGatewayError(t *testing.T) {
	up, calls := scriptedStreamUpstream(t, func(n int) [][]byte {
		return [][]byte{winStart} // 每次都是 start 后断开
	})
	r := &scriptedRetrier{ds: []retry.Decision{retryNow(), retryNow(),
		{Retry: false, Stop: retry.StopAttemptsExhausted}}}
	ts := startWindowProxy(t, mustURL(t, up.URL), func() RetryController { return r }, nil)

	status, body := windowPost(t, ts.URL)
	if status != http.StatusBadGateway || !strings.Contains(string(body), "api_error") {
		t.Fatalf("耗尽后应得网关 502 api_error 形状, got status=%d body=%q", status, body)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("上游被调用 %d 次, want 3", got)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.facts) != 3 {
		t.Fatalf("决策器被咨询 %d 次, want 3", len(r.facts))
	}
	for i, f := range r.facts {
		if f.Class != "transient" {
			t.Fatalf("facts[%d].Class = %q, want transient（传输层失败分类）", i, f.Class)
		}
	}
}

// nil 工厂 = 现状单次语义：决策器根本不存在，同样失败一次 attempt 即交付网关错误
// （契约测试黑盒直打的就是这条路径，零改动红线）。
func TestWindowNilFactorySingleAttempt(t *testing.T) {
	up, calls := scriptedStreamUpstream(t, func(n int) [][]byte {
		return [][]byte{winStart}
	})
	ts := startWindowProxy(t, mustURL(t, up.URL), nil, nil)

	status, body := windowPost(t, ts.URL)
	if status != http.StatusBadGateway || !strings.Contains(string(body), "api_error") {
		t.Fatalf("nil 工厂保持单次语义: status=%d body=%q", status, body)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("上游被调用 %d 次, want 1", got)
	}
}

// 口径 6：非流式响应同进窗口——可重试的失败响应被丢弃重来，成功 attempt 的
// 响应头与体原样交付（客户端看不到失败 attempt）。
func TestWindowNonStreamStatusRetry(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"attempt":1}`))
			return
		}
		_, _ = w.Write([]byte(`{"attempt":2,"ok":true}`))
	}))
	t.Cleanup(func() { up.Close() })

	r := &scriptedRetrier{ds: []retry.Decision{retryNow()}}
	ts := startWindowProxy(t, mustURL(t, up.URL), func() RetryController { return r }, nil)

	status, body := windowPost(t, ts.URL)
	if status != 200 || string(body) != `{"attempt":2,"ok":true}` {
		t.Fatalf("非流式重试交付: status=%d body=%q", status, body)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("上游被调用 %d 次, want 2", got)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.facts) != 1 || r.facts[0].Class != "transient" {
		t.Fatalf("facts = %+v, want 一次且 Class=transient（500 分类）", r.facts)
	}
}

// 非流式耗尽 = 透传最后一次上游响应（C7 语义在耗尽分支同样成立）。
func TestWindowNonStreamExhaustedPassthroughLastResponse(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(fmt.Sprintf(`{"attempt":%d}`, n)))
	}))
	t.Cleanup(func() { up.Close() })

	r := &scriptedRetrier{ds: []retry.Decision{retryNow(), retryNow(),
		{Retry: false, Stop: retry.StopClassFinal}}}
	ts := startWindowProxy(t, mustURL(t, up.URL), func() RetryController { return r }, nil)

	status, body := windowPost(t, ts.URL)
	if status != http.StatusServiceUnavailable || string(body) != `{"attempt":3}` {
		t.Fatalf("耗尽后应透传最后一次上游响应: status=%d body=%q", status, body)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("上游被调用 %d 次, want 3", got)
	}
}

// 前导缓冲有界（AGENTS：无上限缓冲禁止）：超限判定为网关侧中止，直接给网关形状
// 错误、不进重试决策（上限装配可调，默认常量钉住）。
func TestWindowPreambleLimitAborts(t *testing.T) {
	flood := make([][]byte, 64)
	for i := range flood {
		flood[i] = sseFrame("ping", `{"type":"ping"}`)
	}
	up, calls := scriptedStreamUpstream(t, func(n int) [][]byte {
		return append(append([][]byte{winStart}, flood...),
			sseFrame("content_block_start", `{"index":0,"type":"text"}`))
	})
	r := &scriptedRetrier{ds: []retry.Decision{retryNow()}}
	p := NewProxy(mustURL(t, up.URL))
	p.PreambleLimit = 256 // 64 个 ping ≈ 3.5 KiB，远超此限
	p.RetryFactory = func() RetryController { return r }
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })

	status, body := windowPost(t, ts.URL)
	if status != http.StatusBadGateway || !strings.Contains(string(body), "api_error") {
		t.Fatalf("前导超限应得网关 502 api_error, got status=%d body=%q", status, body)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("上游被调用 %d 次, want 1（超限中止不重试）", got)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.facts) != 0 {
		t.Fatalf("决策器被咨询 %d 次, want 0（超限是中止不是重试）", len(r.facts))
	}
	if DefaultPreambleLimit != 1<<20 {
		t.Fatalf("DefaultPreambleLimit = %d, want 1 MiB", int64(DefaultPreambleLimit))
	}
}

// 并发（-race）：每请求独立的工厂实例——8 个并发请求各持各的决策器与缓冲，
// 互不串扰；共享面（Proxy 字段只读）不产生竞态。
func TestWindowConcurrentRequests(t *testing.T) {
	up, _ := scriptedStreamUpstream(t, func(n int) [][]byte {
		if n%2 == 1 {
			return [][]byte{winStart, winErrEvent}
		}
		return winFull
	})
	ts := startWindowProxy(t, mustURL(t, up.URL), func() RetryController {
		return &scriptedRetrier{ds: []retry.Decision{retryNow()}}
	}, nil)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, body := windowPost(t, ts.URL)
			if status != 200 || !bytes.Equal(body, bytes.Join(winFull, nil)) {
				// t.Errorf 在 goroutine 中安全
				t.Errorf("并发请求结果异常: status=%d len=%d", status, len(body))
			}
		}()
	}
	wg.Wait()
}
