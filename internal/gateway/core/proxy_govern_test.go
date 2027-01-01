package core

// T3.7b 接线测试：客户端重试识别 → attempt 预算注入（口径 4）→ Pick 偏好跳过
// lastFailedUpstream → 429 观察喂风暴窗 + 放行闸（口径 5）→ recover 兜底（口径 7
// 并入 T3.5b minor-1）→ 全开 503 观测回填（T3.5b nit-1）。

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/circuit"
	"github.com/wzxsdf/seakeep/internal/gateway/ratelimit"
	"github.com/wzxsdf/seakeep/internal/gateway/retry"
	"github.com/wzxsdf/seakeep/internal/gateway/route"
	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/sse"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// governBody 治理测试的固定请求体：同字节重发 = 同指纹（口径 2 原始体哈希）。
func governBody() []byte {
	return []byte(`{"model":"m1","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
}

// governSessionKey 会话键取头（测试口径：与 T3.6b 测试同款注入形态）。
func governSessionKey(h http.Header, _ anthropic.RequestMeta) string {
	return h.Get("X-Claude-Code-Session-Id")
}

func governPost(t *testing.T, srvURL, session string, client *http.Client) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srvURL+"/v1/messages", bytes.NewReader(governBody()))
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if session != "" {
		req.Header.Set("X-Claude-Code-Session-Id", session)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("请求: %v", err)
	}
	return resp
}

// budgetCtrl 记录预算的假决策器：Decide 前 left 次放行重试（Wait 即时放行），之后停。
// MaxAttempts 语义 = 总尝试数（含首次）→ left = ma−1。
type budgetCtrl struct{ left int }

func (b *budgetCtrl) Decide(retry.Facts) retry.Decision {
	if b.left <= 0 {
		return retry.Decision{Stop: retry.StopAttemptsExhausted}
	}
	b.left--
	return retry.Decision{Retry: true}
}

func (b *budgetCtrl) Wait(context.Context, time.Duration) bool { return true }

func err500Body(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"boom"}}`))
}

func intsEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// awaitFire 等本请求的 OnRequestDone（fire 在 dispatch 返回之后——即 Depart 之
// 后）。串行连发的测试必须等它：否则下一请求的 Arrive 撞上前一请求的在飞条目，
// 按设计「在飞重复不计」会被当并发而非重试（口径 3）。
func awaitFire(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("等待 OnRequestDone 超时")
	}
}

// TestGovernBudgetInjectionDecaysAttempts（口径 4/验收 1 算法面的接线形态）：同一请求
// 连发 3 次 → 识别 2 次 → 预算 4,3,2 → 上游收到 4+3+2 = 9 ≪ 3×4=12。工厂必须走
// RetryFactoryFor（预算注入），RetryFactory 不再被调。
func TestGovernBudgetInjectionDecaysAttempts(t *testing.T) {
	var hits int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		err500Body(w)
	}))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	p.Tracker = retry.NewTracker(retry.TrackerConfig{}, nil)
	p.SessionKeyFunc = governSessionKey
	var mu sync.Mutex
	var forBudgets []int
	p.RetryFactoryFor = func(ma int) RetryController {
		mu.Lock()
		forBudgets = append(forBudgets, ma)
		mu.Unlock()
		return &budgetCtrl{left: ma - 1}
	}
	p.RetryFactory = func() RetryController {
		t.Error("识别为客户端重试时应走 RetryFactoryFor（预算注入），RetryFactory 不应被调")
		return &budgetCtrl{left: 3}
	}
	fire := make(chan struct{}, 16)
	p.OnRequestDone = func(RequestInfo) { fire <- struct{}{} }
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	for i := 0; i < 3; i++ {
		resp := governPost(t, srv.URL, "s1", client)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		awaitFire(t, fire)
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("第 %d 请求 = %d, want 500（耗尽透传）: %s", i+1, resp.StatusCode, body)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !intsEqual(forBudgets, []int{4, 3, 2}) {
		t.Fatalf("预算序列 = %v, want [4 3 2]（口径 4：每识别一次减 1）", forBudgets)
	}
	if got := atomic.LoadInt32(&hits); got != 9 {
		t.Fatalf("上游收到请求数 = %d, want 9（4+3+2 ≪ 3×4=12——E3 的接线形态）", got)
	}
}

// 口径 3：空会话键不识别——count 恒 0 → 预算恒基准（无衰减）。
func TestGovernUnkeyedNoDecay(t *testing.T) {
	var hits int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		err500Body(w)
	}))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	p.Tracker = retry.NewTracker(retry.TrackerConfig{}, nil)
	p.SessionKeyFunc = governSessionKey
	var mu sync.Mutex
	var forBudgets []int
	p.RetryFactoryFor = func(ma int) RetryController {
		mu.Lock()
		forBudgets = append(forBudgets, ma)
		mu.Unlock()
		return &budgetCtrl{left: ma - 1}
	}
	fire := make(chan struct{}, 16)
	p.OnRequestDone = func(RequestInfo) { fire <- struct{}{} }
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	for i := 0; i < 2; i++ {
		resp := governPost(t, srv.URL, "", client) // 无会话头，请求体也无 metadata
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		awaitFire(t, fire)
	}
	mu.Lock()
	defer mu.Unlock()
	if !intsEqual(forBudgets, []int{4, 4}) {
		t.Fatalf("空会话键预算 = %v, want [4 4]（count 恒 0，恒基准）", forBudgets)
	}
	if got := atomic.LoadInt32(&hits); got != 8 {
		t.Fatalf("上游收到 = %d, want 8（4+4）", got)
	}
}

// RetryFactoryFor 未装配时回退既有 RetryFactory（签名不动、nil 语义不变）。
func TestGovernNilFactoryForFallsBack(t *testing.T) {
	var hits int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		err500Body(w)
	}))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	p.Tracker = retry.NewTracker(retry.TrackerConfig{}, nil)
	p.SessionKeyFunc = governSessionKey
	var mu sync.Mutex
	var factoryCalls []int
	p.RetryFactory = func() RetryController {
		mu.Lock()
		factoryCalls = append(factoryCalls, 1)
		mu.Unlock()
		return &budgetCtrl{left: 3}
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	for i := 0; i < 2; i++ {
		resp := governPost(t, srv.URL, "s1", client)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(factoryCalls) != 2 {
		t.Fatalf("RetryFactoryFor 未装配应走既有 RetryFactory ×2, got %d", len(factoryCalls))
	}
	if got := atomic.LoadInt32(&hits); got != 8 {
		t.Fatalf("上游收到 = %d, want 8（4+4，工厂语义不变）", got)
	}
}

// 口径 4：基准可注入（RetryBaseAttempts）且下限 1。
func TestGovernBaseAttemptsOverrideAndFloor(t *testing.T) {
	var hits int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		err500Body(w)
	}))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	p.Tracker = retry.NewTracker(retry.TrackerConfig{}, nil)
	p.SessionKeyFunc = governSessionKey
	p.RetryBaseAttempts = 2
	var mu sync.Mutex
	var forBudgets []int
	p.RetryFactoryFor = func(ma int) RetryController {
		mu.Lock()
		forBudgets = append(forBudgets, ma)
		mu.Unlock()
		return &budgetCtrl{left: ma - 1}
	}
	fire := make(chan struct{}, 16)
	p.OnRequestDone = func(RequestInfo) { fire <- struct{}{} }
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	for i := 0; i < 3; i++ {
		resp := governPost(t, srv.URL, "s1", client)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		awaitFire(t, fire)
	}
	mu.Lock()
	defer mu.Unlock()
	if !intsEqual(forBudgets, []int{2, 1, 1}) {
		t.Fatalf("预算序列 = %v, want [2 1 1]（基准 2 + 下限 1）", forBudgets)
	}
	if got := atomic.LoadInt32(&hits); got != 4 {
		t.Fatalf("上游收到 = %d, want 4（2+1+1）", got)
	}
}

// 口径 4「优先换上游」：识别为重试的请求 Pick 跳过 lastFailedUpstream——r1 全在主
// 失败后，r2 的首个 attempt 直接落备（主零新增命中）。
func TestGovernPickAvoidsLastFailedUpstream(t *testing.T) {
	var hitsA, hitsB int32
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hitsA, 1)
		err500Body(w)
	}))
	t.Cleanup(upA.Close)
	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hitsB, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","id":"ok"}`))
	}))
	t.Cleanup(upB.Close)
	p := NewProxy(mustURL(t, upA.URL))
	p.Upstreams = []*url.URL{mustURL(t, upA.URL), mustURL(t, upB.URL)}
	p.Circuit = route.Defaults()
	p.Clock = testutil.NewFakeClock(time.Unix(1_000_000, 0))
	p.Tracker = retry.NewTracker(retry.TrackerConfig{}, nil)
	p.SessionKeyFunc = governSessionKey
	p.RetryFactoryFor = func(ma int) RetryController { return &budgetCtrl{left: ma - 1} }
	var mu sync.Mutex
	var lastInfo RequestInfo
	fire := make(chan struct{}, 16)
	p.OnRequestDone = func(info RequestInfo) {
		mu.Lock()
		lastInfo = info
		mu.Unlock()
		fire <- struct{}{}
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	resp := governPost(t, srv.URL, "s1", client)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	awaitFire(t, fire)
	if got := atomic.LoadInt32(&hitsA); got != 4 {
		t.Fatalf("r1 主上游命中 = %d, want 4（全部 attempt 在主）", got)
	}
	if got := atomic.LoadInt32(&hitsB); got != 0 {
		t.Fatalf("r1 备上游命中 = %d, want 0", got)
	}

	resp2 := governPost(t, srv.URL, "s1", client)
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	awaitFire(t, fire)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("r2 = %d, want 200（识别重试 → 跳过刚失败的主 → 备成功）: %s", resp2.StatusCode, body2)
	}
	if got := atomic.LoadInt32(&hitsA); got != 4 {
		t.Fatalf("r2 后主上游命中 = %d, want 4（不撞同一个刚失败的上游）", got)
	}
	if got := atomic.LoadInt32(&hitsB); got != 1 {
		t.Fatalf("r2 备上游命中 = %d, want 1", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lastInfo.Routes) == 0 || lastInfo.Routes[0].Upstream != mustURL(t, upB.URL).Host {
		t.Fatalf("r2 路由 = %v, want 首选备 %s", lastInfo.Routes, mustURL(t, upB.URL).Host)
	}
}

// 口径 5：429 观察喂风暴窗（进入 + 排队放行 + 占比退出，快参数真实时钟端到端）。
func TestGovernStormFeedEnterGateExit(t *testing.T) {
	var mode int32 // 0 = 429 throttle，1 = 200
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if atomic.LoadInt32(&mode) == 0 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"type":"message","id":"ok"}`))
	}))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	storm, err := ratelimit.NewStorm(ratelimit.StormConfig{
		Window: 60 * time.Second, MinSamples: 2, EnterRatio: 0.5, ExitRatio: 0.3,
		ZeroStreak: 30 * time.Second, DefaultGap: 50 * time.Millisecond,
		MaxGap: 200 * time.Millisecond, QueueTimeout: time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("NewStorm: %v", err)
	}
	p.Storm = storm
	p.RetryFactory = func() RetryController { return &budgetCtrl{left: 0} }
	p.RetryFactoryFor = func(int) RetryController { return &budgetCtrl{left: 0} }
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()
	host := mustURL(t, up.URL).Host

	// 5 × 429：样本 5 ≥ 2、占比 1.0 ≥ 0.5 → 进入风暴
	for i := 0; i < 5; i++ {
		resp := governPost(t, srv.URL, "s1", client)
		if resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("第 %d 请求 = %d, want 429（上游原样）", i+1, resp.StatusCode)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if !storm.Active(host) {
		t.Fatal("5×429 后应进入风暴模式（喂窗缺失？）")
	}

	// 风暴中的新请求过放行闸：串行放行，间隔 DefaultGap 50ms——第 6 个请求应可感知等待
	atomic.StoreInt32(&mode, 1)
	start := time.Now()
	resp := governPost(t, srv.URL, "s1", client)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("风暴中放行请求 = %d, want 200: %s", resp.StatusCode, body)
	}
	if el := time.Since(start); el < 40*time.Millisecond {
		t.Fatalf("风暴中放行耗时 = %v, want ≥40ms（间隔闸 50ms 的端到端实证）", el)
	}

	// 补 20 × 200：占比 5/25 = 0.2 < 0.3 → 滞回退出
	for i := 0; i < 20; i++ {
		resp := governPost(t, srv.URL, "s2", client)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("补成功第 %d 请求 = %d, want 200", i+1, resp.StatusCode)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if storm.Active(host) {
		t.Fatal("占比跌破 0.3 后应退出风暴模式（退出路径缺失？）")
	}
}

// 口径 5：闸排队超时 → 网关 429（ADR-0010 超时即 429）+ Retry-After = 所需等待整秒
// + 观测回调 kind=storm；不换上游、不喂熔断（nil 池无熔断，单上游语义零改动）。
func TestGovernStormGateQueueTimeout429(t *testing.T) {
	var mode int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if atomic.LoadInt32(&mode) == 0 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"type":"message","id":"ok"}`))
	}))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	storm, err := ratelimit.NewStorm(ratelimit.StormConfig{
		Window: 60 * time.Second, MinSamples: 2, EnterRatio: 0.5, ExitRatio: 0.3,
		ZeroStreak: 30 * time.Second, DefaultGap: time.Second,
		MaxGap: 2 * time.Second, QueueTimeout: 100 * time.Millisecond,
	}, nil)
	if err != nil {
		t.Fatalf("NewStorm: %v", err)
	}
	p.Storm = storm
	p.RetryFactory = func() RetryController { return &budgetCtrl{left: 0} }
	p.RetryFactoryFor = func(int) RetryController { return &budgetCtrl{left: 0} }
	var mu sync.Mutex
	var rejectKinds []string
	p.OnRateLimited = func(kind, _ string) {
		mu.Lock()
		rejectKinds = append(rejectKinds, kind)
		mu.Unlock()
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	// 2 × 429 → 进入风暴（样本 2、占比 1.0）
	for i := 0; i < 2; i++ {
		resp := governPost(t, srv.URL, "s1", client)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	// 并发 2 个：一个过闸触上游，一个排队 100ms 超时 → 网关 429
	type result struct {
		status int
		ra     string
		el     time.Duration
	}
	run := func() result {
		start := time.Now()
		resp := governPost(t, srv.URL, "s2", client)
		ra := resp.Header.Get("Retry-After")
		st := resp.StatusCode
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return result{st, ra, time.Since(start)}
	}
	done := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() { done <- run() }()
	}
	r1, r2 := <-done, <-done
	mu.Lock()
	defer mu.Unlock()
	stormRejects := 0
	for _, k := range rejectKinds {
		if k == "storm" {
			stormRejects++
		}
	}
	if stormRejects != 1 {
		t.Fatalf("storm 排队超时拒绝 = %d, want 1（间隔 1s ≫ 排队上限 100ms，恰一个被拒）: kinds=%v", stormRejects, rejectKinds)
	}
	// 判别器用 Retry-After 头（网关 429 带、上游 429 不带）——不依赖时序归因
	var queued, passed *result
	if r1.ra == "1" {
		queued, passed = &r1, &r2
	} else if r2.ra == "1" {
		queued, passed = &r2, &r1
	} else {
		t.Fatalf("两响应均无 Retry-After: (%d,%q) / (%d,%q)", r1.status, r1.ra, r2.status, r2.ra)
	}
	if queued.status != http.StatusTooManyRequests {
		t.Fatalf("排队超时状态 = %d, want 429", queued.status)
	}
	// 快速失败形态（a 段设计）：所需等待（1s）超过排队上限（100ms）即立刻拒绝带
	// hint，不空等——el 断言上限而非下限。
	if queued.el >= 50*time.Millisecond {
		t.Fatalf("排队超时耗时 = %v, want <50ms（等待注定超限时快速失败带 hint，不空等）", queued.el)
	}
	if passed.ra != "" {
		t.Fatalf("过闸请求 = (%d, %q), want 上游原样 429（无 Retry-After）", passed.status, passed.ra)
	}
}

// 口径 7 并入 T3.5b minor-1（recover 兜底·头未写出形态）：前导期 panic → 502 网关
// 形状 + 熔断记账恰一次（半开探测名额不滞留——漏记则 Probing 卡死）。
func TestGovernRecoverBeforeHeaderReturns502(t *testing.T) {
	var mode int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.LoadInt32(&mode) == 0 {
			err500Body(w)
			return
		}
		fl, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(sseFrame("message_start", `{"type":"message_start","message":{"id":"m","role":"assistant"}}`))
		if fl != nil {
			fl.Flush()
		}
		<-r.Context().Done() // 保持打开：panic 后网关关闭上游 Body，此处随即退出
	}))
	t.Cleanup(up.Close)
	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","id":"ok"}`))
	}))
	t.Cleanup(upB.Close)

	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	p := NewProxy(mustURL(t, up.URL))
	p.Upstreams = []*url.URL{mustURL(t, up.URL), mustURL(t, upB.URL)}
	cfg := route.Defaults()
	cfg.Circuit.Probes = 1 // 判别器：单个 Record 即完成半开（默认 3 需三次成功，无法区分「漏记」）
	p.Circuit = cfg
	p.Clock = clk
	reg := route.NewRegistry(p.Upstreams, cfg, clk)
	var bPrimary *circuit.Breaker
	reg.Wire = func(b *circuit.Breaker, u *url.URL, _ string) {
		if u.Host == mustURL(t, up.URL).Host {
			bPrimary = b
		}
	}
	p.Pool = reg
	var mu sync.Mutex
	var lastInfo RequestInfo
	p.OnRequestDone = func(info RequestInfo) {
		mu.Lock()
		lastInfo = info
		mu.Unlock()
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	// 20 × 500（无会话键）→ 主上游熔断打开；推进冷却期 → 探测位
	for i := 0; i < 20; i++ {
		resp := governPost(t, srv.URL, "", client)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if bPrimary.State() != circuit.StateOpen {
		t.Fatalf("20×500 后主熔断应 open, got %v", bPrimary.State())
	}
	clk.Advance(10 * time.Minute)

	// 探测请求：SSE 前导期 tap panic（头未写出）→ recover → 502 + Record(Fatal) 完成半开
	atomic.StoreInt32(&mode, 1)
	p.OnStreamEvent = func(sse.Event) { panic("boom: 前导期网关内部错误") }
	resp := governPost(t, srv.URL, "", client)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("前导期 panic = %d, want 502（头未写出 → 网关形状兜底）: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "api_error") {
		t.Fatalf("502 体应为 C10 形状: %s", body)
	}
	mu.Lock()
	defer mu.Unlock()
	if lastInfo.Status != http.StatusBadGateway {
		t.Fatalf("request_done status = %d, want 502", lastInfo.Status)
	}
	if lastInfo.Err == nil || !strings.Contains(lastInfo.Err.Error(), "panic") {
		t.Fatalf("request_done err = %v, want 含 panic 摘要", lastInfo.Err)
	}
	// 记账恰一次的核心证据：半开探测完成 → 回 closed（漏记则卡在 half_open/probing）
	if bPrimary.State() != circuit.StateClosed || bPrimary.Probing() {
		t.Fatalf("panic 后熔断态 = %v probing=%v, want closed（Record 漏记则探测名额滞留——T3.5b minor-1）",
			bPrimary.State(), bPrimary.Probing())
	}
}

// recover 兜底·头已写出形态：窗口出口后的 panic 只能断流——客户端拿到已交付的帧 +
// 连接收尾，绝不伪造 message_stop（不可协商项 2）。
func TestGovernRecoverAfterHeaderStreamsTruncated(t *testing.T) {
	frames := [][]byte{
		sseFrame("message_start", `{"type":"message_start","message":{"id":"m","role":"assistant"}}`),
		sseFrame("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		sseFrame("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a"}}`),
		sseFrame("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`),
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, f := range frames {
			if _, err := w.Write(f); err != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
		<-r.Context().Done()
	}))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	var n int32
	p.OnStreamEvent = func(ev sse.Event) {
		if atomic.AddInt32(&n, 1) == 4 {
			panic("boom: 交付中网关内部错误")
		}
	}
	var mu sync.Mutex
	var lastInfo RequestInfo
	p.OnRequestDone = func(info RequestInfo) {
		mu.Lock()
		lastInfo = info
		mu.Unlock()
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	resp := governPost(t, srv.URL, "", client)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态 = %d, want 200（头已写出，如实）", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body) // 读到 EOF（断流）
	_ = resp.Body.Close()
	s := string(body)
	if !strings.Contains(s, "message_start") || !strings.Contains(s, "content_block_start") {
		t.Fatalf("已交付帧缺失: %q", s)
	}
	if strings.Contains(s, "message_stop") {
		t.Fatalf("panic 断流后不得出现 message_stop（不可协商项 2）: %q", s)
	}
	mu.Lock()
	defer mu.Unlock()
	if lastInfo.Err == nil || !strings.Contains(lastInfo.Err.Error(), "panic") {
		t.Fatalf("request_done err = %v, want 含 panic 摘要（断流不伪造完成）", lastInfo.Err)
	}
}

// 口径 7 并入 T3.5b nit-1：全开 503 路径观测回填——request_done 记 status=503、
// attempts=1（此前记 code="0"）。
func TestGovernAllOpen503ObservationBackfill(t *testing.T) {
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { err500Body(w) }))
	t.Cleanup(upA.Close)
	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { err500Body(w) }))
	t.Cleanup(upB.Close)
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	p := NewProxy(mustURL(t, upA.URL))
	p.Upstreams = []*url.URL{mustURL(t, upA.URL), mustURL(t, upB.URL)}
	p.Circuit = route.Defaults()
	p.Clock = clk
	var mu sync.Mutex
	var lastInfo RequestInfo
	p.OnRequestDone = func(info RequestInfo) {
		mu.Lock()
		lastInfo = info
		mu.Unlock()
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	// 20 → A 开；再 20 → B 开（A 打开后 Pick 落 B）；时钟不动 → 双双未到期
	for i := 0; i < 40; i++ {
		resp := governPost(t, srv.URL, "", client)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	resp := governPost(t, srv.URL, "", client)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("全开 = %d, want 503: %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("全开 503 缺 Retry-After")
	}
	mu.Lock()
	defer mu.Unlock()
	if lastInfo.Status != http.StatusServiceUnavailable {
		t.Fatalf("request_done status = %d, want 503（T3.5b nit-1 观测回填）", lastInfo.Status)
	}
	if lastInfo.Attempts != 1 {
		t.Fatalf("request_done attempts = %d, want 1", lastInfo.Attempts)
	}
}
