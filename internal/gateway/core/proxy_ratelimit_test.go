package core

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/circuit"
	"github.com/wzxsdf/seakeep/internal/gateway/ratelimit"
	"github.com/wzxsdf/seakeep/internal/gateway/route"
	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.6b：dispatch 准入与限流接线（口径 1/4/5/6；验收 4 端到端面）----
// 排序（01 明文）：先全局并发准入（请求级恰一次，重试不重复计）→ Pick → 扣上游桶
//（RPM/TPM，仍请求级一次）→ circuit.Allow；限流拒绝**不换上游**（配额≠故障）→
// 429 + Retry-After 整秒 + x-should-retry: true + C10 形状。
// 429 观测面按 T3.5b nit-1 教训回填：hs.status/hs.attempts 在拒绝路径即设置。

// bodyOfTotalLen 构造纯 ASCII 请求体，总长恰为 4×est 字节——HeuristicEstimator 的
// 估值恰为 est（ceil(len/4)，整除无余量），TPM 探针数字因此精确可控。
func bodyOfTotalLen(est int) []byte {
	const prefix = `{"model":"claude-sonnet-4-5","max_tokens":8,"messages":[{"role":"user","content":"`
	const suffix = `"}]}`
	pad := 4*est - len(prefix) - len(suffix)
	if pad < 0 {
		pad = 0
	}
	return []byte(prefix + strings.Repeat("a", pad) + suffix)
}

// nonStreamUsageHandler 返回带 usage 的非流式 200（T2.4a 非流式 ParseResponse 形状）。
func nonStreamUsageHandler(input, output int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"msg_rl","type":"message","role":"assistant","model":"claude-sonnet-4-5",`+
			`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",`+
			`"usage":{"input_tokens":%d,"output_tokens":%d}}`, input, output)
	})
}

// blockingUpstream 阻塞型上游：进入 handler 发 entered 信号后等 release（close 广播）
// ——并发占用场景的占位器。release 后该请求以非流式 200 收尾。
func blockingUpstream(t *testing.T) (*httptest.Server, <-chan struct{}, func()) {
	t.Helper()
	release := make(chan struct{})
	entered := make(chan struct{}, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		entered <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, entered, func() { close(release) }
}

// postJSON 向代理发非流式请求（带 X-Api-Key——RPM 桶键）。网络错误返回 err 不 Fatal
// （调用方在主测试 goroutine 断言，避免非测试 goroutine 调 Fatalf）。
func postJSON(target string, body []byte, client *http.Client) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, target+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", "rl-test-key")
	return client.Do(req)
}

// rlProxyTestClient 带超时的测试客户端（排队挂死形态下 5s 出红而非挂测试）。
func rlProxyTestClient() *http.Client { return &http.Client{Timeout: 5 * time.Second} }

func TestDispatchRPMReject429(t *testing.T) {
	// 口径 4/验收 4：RPM 拒绝 → 429 + Retry-After 整秒 + x-should-retry + C10；
	// 观测面回填（T3.5b nit-1 教训）：request_done 记 status=429、attempts=0。
	up := httptest.NewServer(nonStreamUsageHandler(10, 5))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	p.RPMLimiter = ratelimit.NewRPMLimiter(1, testutil.NewFakeClock(time.Unix(0, 0)))
	var doneStatus int32
	var doneAttempts int
	p.OnRequestDone = func(info RequestInfo) {
		doneStatus = int32(info.Status)
		doneAttempts = info.Attempts
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	resp, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
	if err != nil {
		t.Fatalf("第 1 请求: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("第 1 请求（token 充足）= %d, want 200", resp.StatusCode)
	}
	_ = resp.Body.Close()

	resp2, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
	if err != nil {
		t.Fatalf("第 2 请求: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("第 2 请求（桶空）= %d, want 429", resp2.StatusCode)
	}
	if ra := resp2.Header.Get("Retry-After"); ra == "" {
		t.Fatal("429 缺 Retry-After 头")
	}
	if v := resp2.Header.Get("X-Should-Retry"); v != "true" {
		t.Fatalf("X-Should-Retry = %q, want true", v)
	}
	b, _ := io.ReadAll(resp2.Body)
	if !strings.Contains(string(b), "rate_limit_error") {
		t.Fatalf("429 体缺 rate_limit_error（C10 形状）: %s", b)
	}
	if doneStatus != http.StatusTooManyRequests {
		t.Fatalf("request_done status = %d, want 429（拒绝路径观测回填——T3.5b nit-1 教训）", doneStatus)
	}
	if doneAttempts != 1 {
		t.Fatalf("request_done attempts = %d, want 1（拒绝发生在第 1 attempt——未触上游但 attempt 已发生）", doneAttempts)
	}
}

func TestDispatchRPMRejectNotCircuitFailure(t *testing.T) {
	// 口径 4：限流是配额不是故障——拒绝不喂熔断。MinRequests=1/FailureRatio=0.5
	// 收紧判别力：若 429 被误记 Transient，主上游即开门 → 第 4 请求切备（红）。
	var up1Calls, up2Calls atomic.Int32
	up1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		up1Calls.Add(1)
		nonStreamUsageHandler(10, 5).ServeHTTP(w, r)
	}))
	t.Cleanup(up1.Close)
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		up2Calls.Add(1)
		nonStreamUsageHandler(10, 5).ServeHTTP(w, r)
	}))
	t.Cleanup(up2.Close)

	p := NewProxy(mustURL(t, up1.URL))
	p.Upstreams = []*url.URL{mustURL(t, up1.URL), mustURL(t, up2.URL)}
	p.Circuit = route.Config{Circuit: circuit.Config{
		MinRequests: 1, FailureRatio: 0.5, OpenFor: time.Hour, MaxOpen: time.Hour,
	}}
	p.RPMLimiter = ratelimit.NewRPMLimiter(2, testutil.NewFakeClock(time.Unix(0, 0)))
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	// 两个 token 恰好被 1/2 请求消费；第 3 请求 RPM 拒。
	for i := 0; i < 2; i++ {
		resp, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
		if err != nil {
			t.Fatalf("请求 %d: %v", i+1, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("请求 %d = %d, want 200", i+1, resp.StatusCode)
		}
	}
	resp3, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
	if err != nil {
		t.Fatalf("第 3 请求: %v", err)
	}
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("第 3 请求 = %d, want 429（桶空）", resp3.StatusCode)
	}

	// 第 4 请求：主桶仍空 → 仍应 429（若 429 误喂熔断致主开门，会切备 200——红）。
	resp4, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
	if err != nil {
		t.Fatalf("第 4 请求: %v", err)
	}
	_ = resp4.Body.Close()
	if resp4.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("第 4 请求 = %d, want 429（限流拒绝不得喂熔断、不得切备）", resp4.StatusCode)
	}
	if up2Calls.Load() != 0 {
		t.Fatalf("备上游被调 %d 次（切备发生 = 限流拒绝被误记熔断失败）", up2Calls.Load())
	}
	if up1Calls.Load() != 2 {
		t.Fatalf("主上游调用 %d 次, want 2（恰两条 200）", up1Calls.Load())
	}
}

func TestDispatchTPMSettleRefundAndReject(t *testing.T) {
	// 验收 3 端到端：预扣 est=100（400B 体）→ usage 实际 50（40+10）→ 结算补回 50 →
	// tokens = 1000-100+50 = 950；est=1951 的后续请求恰跨债务下限 → 429。
	// 结算挂 OnRequestDone 路径（口径 5 拍板）——测试必须接线 hook（serve 形态恒接）。
	up := httptest.NewServer(nonStreamUsageHandler(40, 10))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	p.TPMLedger = ratelimit.NewTPMLedger(1000, testutil.NewFakeClock(time.Unix(0, 0)))
	p.OnRequestDone = func(RequestInfo) {} // hook 路径：settleTPM 的载体（口径 5）
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	resp, err := postJSON(srv.URL, bodyOfTotalLen(100), client)
	if err != nil {
		t.Fatalf("请求 A: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("请求 A = %d, want 200", resp.StatusCode)
	}
	_ = resp.Body.Close()

	resp2, err := postJSON(srv.URL, bodyOfTotalLen(1951), client)
	if err != nil {
		t.Fatalf("est=1951 请求: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("est=1951 请求 = %d, want 429（950-1951=-1001 跨下限；结算补回若未发生则 900 更早拒）", resp2.StatusCode)
	}
	if ra := resp2.Header.Get("Retry-After"); ra != "1" {
		t.Fatalf("Retry-After = %q, want 1（hint ceil((1951-950-1000)/(1000/60))）", ra)
	}
}

func TestDispatchTPMNoUsageRetainsEstimate(t *testing.T) {
	// 口径 5：无 usage（错误响应）→ 凭据按预扣额留存不冲正 → tokens = 1000-100 = 900；
	// est=1901 的后续请求恰跨下限（900-1901=-1001）→ 429（若被错误冲回则 1000-1001 放行）。
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"down"}}`))
	}))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	p.TPMLedger = ratelimit.NewTPMLedger(1000, testutil.NewFakeClock(time.Unix(0, 0)))
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	resp, err := postJSON(srv.URL, bodyOfTotalLen(100), client)
	if err != nil {
		t.Fatalf("请求 A: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("请求 A = %d, want 500（上游错误透传）", resp.StatusCode)
	}

	resp2, err := postJSON(srv.URL, bodyOfTotalLen(1901), client)
	if err != nil {
		t.Fatalf("est=1901 请求: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("est=1901 请求 = %d, want 429（无 usage 凭据留存——被错误冲回则放行）", resp2.StatusCode)
	}
}

func TestDispatchAdmissionQueueTimeout429(t *testing.T) {
	// 口径 1/验收 4：全局并发满 → 排队 → QueueTimeout 到点 → 429 + Retry-After: 1；
	// 先到请求仍在飞（上游阻塞），超时后释放，其 200 不受影响。
	up, entered, release := blockingUpstream(t)
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	p := NewProxy(mustURL(t, up.URL))
	p.Admitter = ratelimit.NewLimiter(ratelimit.Config{MaxInflight: 1, QueueTimeout: 50 * time.Millisecond}, clk)
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	type result struct {
		code int
		hdr  string
	}
	res1 := make(chan result, 1)
	go func() {
		resp, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
		if err != nil {
			res1 <- result{code: -1, hdr: err.Error()}
			return
		}
		code := resp.StatusCode
		_ = resp.Body.Close()
		res1 <- result{code: code}
	}()
	<-entered // request1 已进入上游（全局槽已被其持有）

	res2 := make(chan result, 1)
	go func() {
		resp, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
		if err != nil {
			res2 <- result{code: -1, hdr: err.Error()}
			return
		}
		code := resp.StatusCode
		hdr := resp.Header.Get("Retry-After") + "/" + resp.Header.Get("X-Should-Retry")
		_ = resp.Body.Close()
		res2 <- result{code: code, hdr: hdr}
	}()

	// 同步点：request2 的排队定时器已注册（request1 走快速路径不挂定时器）。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && clk.PendingTimers() < 1 {
		time.Sleep(time.Millisecond)
	}
	if clk.PendingTimers() < 1 {
		t.Fatal("排队定时器未注册（准入拒绝路径未按预期排队）")
	}
	clk.Advance(50 * time.Millisecond)

	r2 := <-res2
	if r2.code != http.StatusTooManyRequests {
		t.Fatalf("排队超时请求 = %d (%s), want 429", r2.code, r2.hdr)
	}
	if !strings.Contains(r2.hdr, "1/true") {
		t.Fatalf("排队超时 429 头 = %q, want Retry-After: 1 + x-should-retry: true", r2.hdr)
	}

	release()
	r1 := <-res1
	if r1.code != http.StatusOK {
		t.Fatalf("先到请求 = %d (%s), want 200（排队超时不得波及在飞请求）", r1.code, r1.hdr)
	}
}

func TestDispatchSessionKeyFuncUsed(t *testing.T) {
	// 口径 1：每会话层按注入的 SessionKeyFunc 分桶——不同会话互不挤占。
	//（若键未接线、全部落 "" 单桶，第二个并发会在 QueueTimeout 后 429——红。）
	up, _, release := blockingUpstream(t)
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	p := NewProxy(mustURL(t, up.URL))
	p.Admitter = ratelimit.NewLimiter(ratelimit.Config{PerSessionInflight: 1, QueueTimeout: 50 * time.Millisecond}, clk)
	var seq atomic.Int32
	p.SessionKeyFunc = func(_ http.Header, _ anthropic.RequestMeta) string {
		return fmt.Sprintf("s%d", seq.Add(1))
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	type result struct {
		code int
		hdr  string
	}
	res1 := make(chan result, 1)
	res2 := make(chan result, 1)
	go func() {
		resp, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
		if err != nil {
			res1 <- result{code: -1, hdr: err.Error()}
			return
		}
		code := resp.StatusCode
		_ = resp.Body.Close()
		res1 <- result{code: code}
	}()
	go func() {
		resp, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
		if err != nil {
			res2 <- result{code: -1, hdr: err.Error()}
			return
		}
		code := resp.StatusCode
		_ = resp.Body.Close()
		res2 <- result{code: code}
	}()
	release()
	r1, r2 := <-res1, <-res2
	if r1.code != http.StatusOK || r2.code != http.StatusOK {
		t.Fatalf("不同会话并发 = %d(%s)/%d(%s), want 200/200（SessionKeyFunc 未生效则第二个排队超时）",
			r1.code, r1.hdr, r2.code, r2.hdr)
	}
}

func TestDispatchRateLimitRejectedCallback(t *testing.T) {
	// 口径 6：拒绝观测回调——kind 标明来源（rpm/tpm/admission）、upstream 标明桶。
	up := httptest.NewServer(nonStreamUsageHandler(10, 5))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	p.RPMLimiter = ratelimit.NewRPMLimiter(1, testutil.NewFakeClock(time.Unix(0, 0)))
	var gotKind, gotUp string
	called := false
	p.OnRateLimited = func(kind, upstream string) {
		called = true
		gotKind, gotUp = kind, upstream
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()

	resp, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
	if err != nil {
		t.Fatalf("第 1 请求: %v", err)
	}
	_ = resp.Body.Close()
	resp2, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
	if err != nil {
		t.Fatalf("第 2 请求: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("第 2 请求 = %d, want 429", resp2.StatusCode)
	}
	if !called {
		t.Fatal("OnRateLimited 未被调用（拒绝观测断线）")
	}
	if gotKind != "rpm" {
		t.Fatalf("回调 kind = %q, want rpm", gotKind)
	}
	if gotUp == "" {
		t.Fatal("回调 upstream 为空（桶粒度观测断线）")
	}
}

func TestDispatchRateLimitDisabledZeroConfig(t *testing.T) {
	// 口径 6：默认全 0 = 组件全 nil = 现状零改动（高频请求不受任何限流面影响；
	// NewProxy 签名不动——T1.4 契约）。
	up := httptest.NewServer(nonStreamUsageHandler(10, 5))
	t.Cleanup(up.Close)
	p := NewProxy(mustURL(t, up.URL))
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	client := rlProxyTestClient()
	for i := 0; i < 20; i++ {
		resp, err := postJSON(srv.URL, bodyOfTotalLen(10), client)
		if err != nil {
			t.Fatalf("请求 %d: %v", i+1, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("请求 %d = %d, want 200（未启用限流不得拒）", i+1, resp.StatusCode)
		}
	}
}
