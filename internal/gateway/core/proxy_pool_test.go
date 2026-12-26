package core

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/route"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.5b：dispatch 池化接线（口径 1/2/4/5；验收 1–4 的端到端面）----
// 主坏 → 熔断开门 → 后续请求切备对客户端透明（验收 1/3）；主恢复 → 半开探测成功 →
// 切回（验收 2）；池全开 → 503 + Retry-After + x-should-retry（口径 5）；
// RequestInfo.Routes 逐 attempt 承载（验收 4，不进库列——Stalled 先例）。
// 熔断门槛收紧（MinRequests=4）以缩短驱动长度；时钟注入 FakeClock（冻结 → 冷却期确定）。

var poolBody = `{"model":"claude-sonnet-4-5","max_tokens":8,"stream":true,"messages":[{"role":"user","content":"hi"}]}`

// poolSuccess 是完整成功 SSE 流（winFull 语义的本地复制——不跨测试文件引用剧本变量）。
var poolSuccess = [][]byte{
	sseFrame("message_start", `{"message":{"id":"msg_pool"}}`),
	sseFrame("content_block_start", `{"index":0,"type":"text"}`),
	sseFrame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"ok"}}`),
	sseFrame("content_block_stop", `{"index":0}`),
	sseFrame("message_delta", `{"delta":{"stop_reason":"end_turn"}}`),
	sseFrame("message_stop", `{}`),
}

func poolStreamHandler(healthy *atomic.Bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if !healthy.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"down"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, f := range poolSuccess {
			_, _ = w.Write(f)
		}
	})
}

// newPoolProxy 构造两上游代理（primary 可翻转健康 / backup 恒健康）；
// MinRequests=4、OpenFor=2s、Clock=FakeClock（冻结 → 冷却期确定性）。
func newPoolProxy(t *testing.T, primaryUp, backupUp *httptest.Server, clk *testutil.FakeClock, onDone func(RequestInfo)) *httptest.Server {
	t.Helper()
	p := NewProxy(mustURL(t, backupUp.URL))
	p.Upstreams = []*url.URL{
		mustURL(t, primaryUp.URL),
		mustURL(t, backupUp.URL),
	}
	p.Clock = clk
	cfg := route.Defaults()
	cfg.Circuit.MinRequests = 4
	cfg.Circuit.OpenFor = 2 * time.Second
	p.Circuit = cfg
	if onDone != nil {
		p.OnRequestDone = onDone
	}
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })
	return ts
}

func poolPost(t *testing.T, tsURL string) (int, []byte, http.Header) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(tsURL+"/v1/messages", "application/json", strings.NewReader(poolBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body, resp.Header
}

// 验收 1+3：主坏 → 学习期 4 个请求如实透传 500（熔断累计）→ 第 5 个请求切备 200
// （透明：完整流 + attempts:1）；Routes 承载 {主, failover_open}（验收 4）。
func TestPoolFailsOverTransparently(t *testing.T) {
	var primaryHealth atomic.Bool // false = 主坏
	primaryUp := httptest.NewServer(poolStreamHandler(&primaryHealth))
	t.Cleanup(func() { primaryUp.Close() })
	backupHealth := &atomic.Bool{}
	backupHealth.Store(true)
	backupUp := httptest.NewServer(poolStreamHandler(backupHealth))
	t.Cleanup(func() { backupUp.Close() })

	var info atomic.Value
	clk := testutil.NewFakeClock(time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC))
	ts := newPoolProxy(t, primaryUp, backupUp, clk, func(ri RequestInfo) { info.Store(ri) })

	for i := 0; i < 4; i++ {
		st, _, _ := poolPost(t, ts.URL)
		if st != http.StatusInternalServerError {
			t.Fatalf("学习期第 %d 个请求应如实透传主上游 500, got %d", i+1, st)
		}
	}
	// 第 5 个：主 breaker 已开（4 失败 ∧ ratio 1.0）→ 切备，客户端只见 200 完整流
	st, body, hdr := poolPost(t, ts.URL)
	if st != http.StatusOK {
		t.Fatalf("切备请求应 200, got %d", st)
	}
	if want := bytes.Join(poolSuccess, nil); !bytes.Equal(body, want) {
		t.Fatalf("切备应交付完整流: len=%d", len(body))
	}
	if got := hdr.Get("X-Seakeep-Attempts"); got != "1" {
		t.Fatalf("切备请求 attempts = %q, want 1", got)
	}
	ri := info.Load().(RequestInfo)
	if len(ri.Routes) != 1 {
		t.Fatalf("Routes = %v, want 恰一条（单 attempt）", ri.Routes)
	}
	backupHost, _ := url.Parse(backupUp.URL)
	if ri.Routes[0].Upstream != backupHost.Host || ri.Routes[0].Reason != "failover_open" {
		t.Fatalf("Routes[0] = %+v, want {备 %s, failover_open}（记录的是被选中的上游）", ri.Routes[0], backupHost.Host)
	}
}

// 验收 2：主恢复（handler 翻转）→ 冷却到期 → 请求回主半开探测（ReasonPrimary）→
// 3 探测全成关闭 → 后续仍主——全程客户端 200（透明）。
func TestPoolRecoverySwitchesBack(t *testing.T) {
	var primaryHealth atomic.Bool
	primaryUp := httptest.NewServer(poolStreamHandler(&primaryHealth))
	t.Cleanup(func() { primaryUp.Close() })
	backupHealth := &atomic.Bool{}
	backupHealth.Store(true)
	backupUp := httptest.NewServer(poolStreamHandler(backupHealth))
	t.Cleanup(func() { backupUp.Close() })

	var info atomic.Value
	clk := testutil.NewFakeClock(time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC))
	ts := newPoolProxy(t, primaryUp, backupUp, clk, func(ri RequestInfo) { info.Store(ri) })

	for i := 0; i < 4; i++ {
		_, _, _ = poolPost(t, ts.URL) // 学习期：主 500
	}
	if st, _, _ := poolPost(t, ts.URL); st != http.StatusOK {
		t.Fatalf("切备应 200, got %d", st)
	}
	// 主恢复 + 冷却到期（冻结时钟推进 3s > OpenFor 2s → 主进入探测位，主优先回探）
	primaryHealth.Store(true)
	clk.Advance(3 * time.Second)
	for i := 0; i < 3; i++ {
		st, _, _ := poolPost(t, ts.URL)
		if st != http.StatusOK {
			t.Fatalf("主探测 %d 应 200（切回透明）, got %d", i+1, st)
		}
	}
	ri := info.Load().(RequestInfo)
	primaryHost2, _ := url.Parse(primaryUp.URL)
	if ri.Routes[0].Upstream != primaryHost2.Host || ri.Routes[0].Reason != "primary" {
		t.Fatalf("回主请求 Routes[0] = %+v, want {主, primary}", ri.Routes[0])
	}
	// 3 探测全成 → closed；仍回主
	if _, body, _ := poolPost(t, ts.URL); !bytes.Contains(body, []byte("message_stop")) {
		t.Fatal("关闭后请求应仍由主交付完整流")
	}
}

// 口径 5：池全开 → 503 + Retry-After（min hint 整秒）+ x-should-retry: true + C10 形状。
func TestPoolAllOpenReturns503(t *testing.T) {
	var primaryHealth atomic.Bool
	primaryUp := httptest.NewServer(poolStreamHandler(&primaryHealth))
	t.Cleanup(func() { primaryUp.Close() })
	var backupHealth atomic.Bool // 备也坏
	backupUp := httptest.NewServer(poolStreamHandler(&backupHealth))
	t.Cleanup(func() { backupUp.Close() })

	clk := testutil.NewFakeClock(time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC))
	ts := newPoolProxy(t, primaryUp, backupUp, clk, nil)

	for i := 0; i < 4; i++ {
		_, _, _ = poolPost(t, ts.URL) // 主累计 4 失败 → 开
	}
	for i := 0; i < 4; i++ {
		st, _, _ := poolPost(t, ts.URL)
		if st != http.StatusInternalServerError {
			t.Fatalf("备学习期第 %d 个应透传 500, got %d", i+1, st)
		}
	}
	// 双双打开 → 503
	st, body, hdr := poolPost(t, ts.URL)
	if st != http.StatusServiceUnavailable {
		t.Fatalf("全开应 503, got %d", st)
	}
	if got := hdr.Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q, want 2（min hint 整秒向上取整）", got)
	}
	if got := hdr.Get("X-Should-Retry"); got != "true" {
		t.Fatalf("x-should-retry = %q, want true", got)
	}
	if !strings.Contains(string(body), "api_error") {
		t.Fatalf("503 体应为 C10 形状（含 api_error）: %q", body[:min(80, len(body))])
	}
}

// 验收 4 的另一半：单上游（不启用池）→ Routes 不承载（口径 1：现状语义零改动）。
func TestSingleUpstreamLeavesRoutesEmpty(t *testing.T) {
	health := &atomic.Bool{}
	health.Store(true)
	up := httptest.NewServer(poolStreamHandler(health))
	t.Cleanup(func() { up.Close() })

	var info atomic.Value
	p := NewProxy(mustURL(t, up.URL))
	p.OnRequestDone = func(ri RequestInfo) { info.Store(ri) }
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })

	if st, _, _ := poolPost(t, ts.URL); st != http.StatusOK {
		t.Fatalf("单上游应 200, got %d", st)
	}
	if ri := info.Load().(RequestInfo); len(ri.Routes) != 0 {
		t.Fatalf("单上游 Routes 应为空, got %v", ri.Routes)
	}
}

// 异常交付喂熔断（验收 1 的另一半）：主上游交付头+三帧后静默 → stream_idle 中止
// （stalled）→ Transient 计入窗口；MinRequests 次后主开门 → 后续请求切备拿**完整**流。
// 这条测试钉住「交付出口的记账把 stalled/truncated 视为上游不健康证据」——
// 若异常交付被记成 None（假成功），主永不开门、请求永远吃截断流。
func TestPoolStalledFeedsFailover(t *testing.T) {
	started := make(chan struct{})
	primaryUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, f := range poolSuccess[:3] {
			_, _ = w.Write(f)
		}
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		close(started)
		<-r.Context().Done() // 之后静默——idle 看门狗中止（stalled）
	}))
	t.Cleanup(func() { primaryUp.Close() })
	backupHealth := &atomic.Bool{}
	backupHealth.Store(true)
	backupUp := httptest.NewServer(poolStreamHandler(backupHealth))
	t.Cleanup(func() { backupUp.Close() })

	p := NewProxy(mustURL(t, backupUp.URL))
	p.Upstreams = []*url.URL{mustURL(t, primaryUp.URL), mustURL(t, backupUp.URL)}
	cfg := route.Defaults()
	cfg.Circuit.MinRequests = 4
	p.Circuit = cfg
	p.Timeouts = DefaultTimeouts()
	p.Timeouts.StreamIdle = 300 * time.Millisecond // 真实时钟：300ms 静默即中止
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })

	for i := 0; i < 4; i++ {
		client := &http.Client{Timeout: 10 * time.Second}
		resp, err := client.Post(ts.URL+"/v1/messages", "application/json", strings.NewReader(poolBody))
		if err != nil {
			t.Fatalf("stalled 学习期第 %d 个请求: %v", i+1, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	// 第 5 个：主已开门 → 切备 → 完整流（含 message_stop）
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(ts.URL+"/v1/messages", "application/json", strings.NewReader(poolBody))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if !bytes.Contains(body, []byte("message_stop")) {
		t.Fatalf("切备请求应拿到完整流（含 message_stop）——若仍走主则异常交付未被记账: len=%d", len(body))
	}
}
