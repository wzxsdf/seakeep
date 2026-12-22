package core

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/retry"
)

// ---- T3.2 b 段：观测与分类接线 ----
// RequestInfo.Attempts / RetryWaitMS 回填（验收 3 的 core 侧）、诊断头
// x-seakeep-attempts / x-seakeep-ttft-ms（口径 5）、流内 error 分类
// 经 protocol.StreamErrorClass（口径 3）。

// waitingRetrier 在 scriptedRetrier 之上把 Wait 记为真实流逝（供 RetryWaitMS 断言）。
type observRetrier struct {
	mu    sync.Mutex
	ds    []retry.Decision
	i     int
	facts []retry.Facts
	waits []time.Duration
}

func (o *observRetrier) Decide(f retry.Facts) retry.Decision {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.facts = append(o.facts, f)
	d := o.ds[len(o.ds)-1]
	if o.i < len(o.ds) {
		d = o.ds[o.i]
		o.i++
	}
	return d
}

func (o *observRetrier) Wait(_ context.Context, d time.Duration) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.waits = append(o.waits, d)
	return true
}

func (o *observRetrier) waitedTotal() time.Duration {
	o.mu.Lock()
	defer o.mu.Unlock()
	var total time.Duration
	for _, d := range o.waits {
		total += d
	}
	return total
}

// 验收 3（core 侧）：窗口内重试后，RequestInfo.Attempts = 2、RetryWaitMS = 决策等待之和；
// 响应头带 x-seakeep-attempts（诊断头，口径 5）。
func TestRequestInfoAttemptsAndRetryWait(t *testing.T) {
	up, _ := scriptedStreamUpstream(t, func(n int) [][]byte {
		if n == 1 {
			return [][]byte{winStart, winErrEvent}
		}
		return winFull
	})
	r := &observRetrier{ds: []retry.Decision{{Retry: true, Wait: 250 * time.Millisecond}}}
	var info atomic.Value
	p := NewProxy(mustURL(t, up.URL))
	p.RetryFactory = func() RetryController { return r }
	p.OnRequestDone = func(ri RequestInfo) { info.Store(ri) }
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })

	status, body := windowPost(t, ts.URL)
	if status != 200 || !bytes.Equal(body, bytes.Join(winFull, nil)) {
		t.Fatalf("重试交付异常: status=%d len=%d", status, len(body))
	}
	ri := info.Load().(RequestInfo)
	if ri.Attempts != 2 {
		t.Fatalf("Attempts = %d, want 2（含失败 attempt）", ri.Attempts)
	}
	if ri.RetryWaitMS != 250 {
		t.Fatalf("RetryWaitMS = %d, want 250（决策等待之和）", ri.RetryWaitMS)
	}
}

// 诊断头：重试后的成功响应带 x-seakeep-attempts: 2；单次 attempt 带 1。
// x-seakeep-ttft-ms 必须存在且为非负数（01 §6.1 诊断头，01 §6.1）。
func TestDiagnosticHeaders(t *testing.T) {
	up, _ := scriptedStreamUpstream(t, func(n int) [][]byte {
		if n == 1 {
			return [][]byte{winStart, winErrEvent}
		}
		return winFull
	})
	r := &observRetrier{ds: []retry.Decision{{Retry: true}}}
	p := NewProxy(mustURL(t, up.URL))
	p.RetryFactory = func() RetryController { return r }
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(ts.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if got := resp.Header.Get("x-seakeep-attempts"); got != "2" {
		t.Fatalf("x-seakeep-attempts = %q, want 2", got)
	}
	if resp.Header.Get("x-seakeep-ttft-ms") == "" {
		t.Fatal("x-seakeep-ttft-ms 缺失（诊断头）")
	}

	// 单次 attempt：nil 工厂 → attempts 头为 1
	up2, _ := scriptedStreamUpstream(t, func(n int) [][]byte { return winFull })
	ts2 := httptest.NewServer(func() *Proxy { q := NewProxy(mustURL(t, up2.URL)); return q }())
	t.Cleanup(func() { ts2.Close() })
	resp2, err := client.Post(ts2.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post2: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp2.Body)
	if got := resp2.Header.Get("x-seakeep-attempts"); got != "1" {
		t.Fatalf("单次 x-seakeep-attempts = %q, want 1", got)
	}
}

// 口径 3 接线：前导内流内 error 的分类经 protocol.StreamErrorClass——
// overloaded_error 进决策时必须是 capacity（a 段占位 Transient 被替换）。
func TestStreamErrorClassifiedViaProtocol(t *testing.T) {
	overload := sseFrame("error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
	up, _ := scriptedStreamUpstream(t, func(n int) [][]byte {
		if n == 1 {
			return [][]byte{winStart, overload}
		}
		return winFull
	})
	r := &observRetrier{ds: []retry.Decision{{Retry: true}}}
	p := NewProxy(mustURL(t, up.URL))
	p.RetryFactory = func() RetryController { return r }
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })

	status, body := windowPost(t, ts.URL)
	if status != 200 || !bytes.Equal(body, bytes.Join(winFull, nil)) {
		t.Fatalf("交付异常: status=%d len=%d", status, len(body))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.facts) != 1 {
		t.Fatalf("决策次数 = %d, want 1", len(r.facts))
	}
	if got := r.facts[0].Class; got != "capacity" {
		t.Fatalf("流内 overloaded_error 的分类 = %q, want capacity（b 段接线后）", got)
	}
}

// 非流式失败响应同样带诊断头（attempts 反映真实尝试数）。
func TestDiagnosticHeadersNonStream(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprintf(w, `{"attempt":%d}`, n)
	}))
	t.Cleanup(func() { up.Close() })
	r := &observRetrier{ds: []retry.Decision{{Retry: true}, {Retry: false, Stop: retry.StopClassFinal}}}
	p := NewProxy(mustURL(t, up.URL))
	p.RetryFactory = func() RetryController { return r }
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(ts.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503（耗尽透传）", resp.StatusCode)
	}
	if got := resp.Header.Get("x-seakeep-attempts"); got != "2" {
		t.Fatalf("x-seakeep-attempts = %q, want 2", got)
	}
}
