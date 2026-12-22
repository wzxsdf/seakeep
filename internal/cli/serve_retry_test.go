package cli

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/retry"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.2 b 段：serve 侧真实接线（口径 1/4/5/6）----
// RetryController 适配 retry.Policy（等待走注入时钟）；serve flag --retry-attempts/
// --retry-budget；装配后非流式 500-一次-后-200 全链路重试成功。

func TestRetryControllerWaitUsesInjectedClock(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	rc, err := newRetryController(4, 120*time.Second, clk)
	if err != nil {
		t.Fatalf("newRetryController: %v", err)
	}
	done := make(chan bool, 1)
	go func() { done <- rc.Wait(context.Background(), time.Second) }()
	// 同步点：等被测 goroutine 注册定时器（否则 Advance 可能跑在注册之前）。
	deadline := time.Now().Add(2 * time.Second)
	for clk.PendingTimers() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("Wait 未注册定时器")
		}
		runtime.Gosched()
	}
	clk.Advance(time.Second)
	select {
	case got := <-done:
		if !got {
			t.Fatal("Advance 越过截止后 Wait 应返回 true")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Wait 未被假时钟唤醒")
	}
}

func TestRetryControllerWaitRespectsContextCancel(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	rc, err := newRetryController(4, 120*time.Second, clk)
	if err != nil {
		t.Fatalf("newRetryController: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- rc.Wait(ctx, time.Minute) }()
	cancel()
	select {
	case got := <-done:
		if got {
			t.Fatal("ctx 取消后 Wait 应返回 false（放弃重试）")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Wait 未响应取消")
	}
}

func TestRetryControllerDecideDelegates(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	rc, err := newRetryController(2, 120*time.Second, clk)
	if err != nil {
		t.Fatalf("newRetryController: %v", err)
	}
	if d := rc.Decide(retry.FactsFromResponse(500, nil, nil, clk.Now())); !d.Retry {
		t.Fatalf("500 应可重试: %+v", d)
	}
	if d := rc.Decide(retry.FactsFromResponse(404, nil, nil, clk.Now())); d.Retry {
		t.Fatalf("404 不应重试: %+v", d)
	}
}

func TestServeRetryFlags(t *testing.T) {
	cmd := newServeCmd()
	if err := cmd.ParseFlags([]string{"--retry-attempts", "2", "--retry-budget", "5s"}); err != nil {
		t.Fatalf("ParseFlags: %v（b 段应新增 --retry-attempts/--retry-budget）", err)
	}
	if got := cmd.Flags().Lookup("retry-attempts").Value.String(); got != "2" {
		t.Fatalf("--retry-attempts 解析 = %q, want 2", got)
	}
	if got := cmd.Flags().Lookup("retry-budget").Value.String(); got != "5s" {
		t.Fatalf("--retry-budget 解析 = %q, want 5s", got)
	}
}

// 全链路：装配了重试的 serve 对「500 一次后 200」的上游完成不可见重试——
// 客户端拿到 200，上游被调用两次，诊断头 x-seakeep-attempts: 2（验收 3）。
func TestServeRetryEndToEnd(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"type":"api_error"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(func() { up.Close() })

	h, closer, err := assembleServe(ServeOptions{
		Listen:        "127.0.0.1:8787",
		Upstream:      up.URL,
		LogOut:        io.Discard,
		RetryAttempts: 2,
		RetryBudget:   30 * time.Second,
	})
	if err != nil {
		t.Fatalf("assembleServe: %v", err)
	}
	ts := httptest.NewServer(h)
	defer func() { ts.Close(); _ = closer.Close() }()

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Post(ts.URL+"/v1/messages", "application/json", strings.NewReader(`{"model":"m"}`))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || strings.TrimSpace(string(body)) != `{"ok":true}` {
		t.Fatalf("重试未对客户端不可见: status=%d body=%q", resp.StatusCode, body)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("上游被调用 %d 次, want 2", got)
	}
	if got := resp.Header.Get("x-seakeep-attempts"); got != "2" {
		t.Fatalf("x-seakeep-attempts = %q, want 2", got)
	}
}
