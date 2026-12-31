package cli

// T3.7b：serve 装配——--retry-govern 默认启用（口径 6）、false 一键回退现状；
// 观测面（counter/gauge/两条 Kind 事件）与 Routes 进事件/日志字段（口径 7）。

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

func governServeBody() string {
	return `{"model":"m1","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`
}

func governServePost(t *testing.T, srvURL, session string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srvURL+"/v1/messages", strings.NewReader(governServeBody()))
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Claude-Code-Session-Id", session)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求: %v", err)
	}
	return resp
}

type eventCapture struct {
	mu     sync.Mutex
	events []telemetry.Event
}

func (c *eventCapture) handle(e telemetry.Event) {
	c.mu.Lock()
	c.events = append(c.events, e)
	c.mu.Unlock()
}

func (c *eventCapture) of(kind telemetry.Kind) []telemetry.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []telemetry.Event
	for _, e := range c.events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func (c *eventCapture) count(kind telemetry.Kind) int { return len(c.of(kind)) }

// awaitEvents 轮询 + 截止（AGENTS 允许形态；总线是异步的——事件到达即证明该请求
// 的 OnRequestDone 已 fire，即上一请求的 Tracker.Depart 已落账，串行连发的下一
// 请求才不会被「在飞重复不计」判成并发）。
func (c *eventCapture) awaitEvents(t *testing.T, kind telemetry.Kind, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c.count(kind) >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待 %v 事件达到 %d 超时（现 %d）", kind, n, c.count(kind))
}

// --retry-govern flag 默认 true（口径 6：默认启用；ServeOptions 零值 = 显式关，
// 程序化装配的语义——flag 才是「默认」的载体）。
func TestServeRetryGovernFlagDefault(t *testing.T) {
	cmd := newServeCmd()
	if err := cmd.ParseFlags([]string{}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	v, err := cmd.Flags().GetBool("retry-govern")
	if err != nil || !v {
		t.Fatalf("--retry-govern 默认 = %v (err=%v), want true（默认启用）", v, err)
	}
	if err := cmd.ParseFlags([]string{"--retry-govern=false"}); err != nil {
		t.Fatalf("ParseFlags off: %v", err)
	}
	if v, _ := cmd.Flags().GetBool("retry-govern"); v {
		t.Fatal("--retry-govern=false 应能一键回退")
	}
}

// 默认启用：同一请求连发 3 次 → 预算 2,1,1（--retry-attempts 2 基准）→ 上游 4 次；
// client_retry 识别事件 ×2、counter=2。
func TestServeRetryGovernDefaultBudget(t *testing.T) {
	var hits int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error"}}`))
	}))
	t.Cleanup(up.Close)
	cap := &eventCapture{}
	h, closer, err := assembleServe(ServeOptions{
		Listen:        "127.0.0.1:8787",
		Upstream:      up.URL,
		RetryAttempts: 2,
		RetryGovern:   true, // flag 默认 true 的装配形态（ServeOptions 零值 = 关）
		LogOut:        io.Discard,
	}, cap.handle)
	if err != nil {
		t.Fatalf("装配: %v", err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(func() { _ = closer.Close(); ts.Close() })

	for i := 0; i < 3; i++ {
		resp := governServePost(t, ts.URL, "s1")
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		cap.awaitEvents(t, telemetry.KindRequestDone, i+1)
	}
	if hits != 4 {
		t.Fatalf("上游收到 = %d, want 4（预算 2+1+1）", hits)
	}
	evs := cap.of(telemetry.KindClientRetry)
	if len(evs) != 2 {
		t.Fatalf("KindClientRetry 事件 = %d, want 2", len(evs))
	}
	if evs[0].ClientRetryCount != 1 || evs[1].ClientRetryCount != 2 {
		t.Fatalf("识别序数 = %d/%d, want 1/2", evs[0].ClientRetryCount, evs[1].ClientRetryCount)
	}
	if len(evs[0].Fingerprint) != 16 {
		t.Fatalf("指纹 = %q, want 16 hex", evs[0].Fingerprint)
	}
	if evs[0].SessionID != "s1" {
		t.Fatalf("事件会话键 = %q, want s1", evs[0].SessionID)
	}
	// counter（口径 6 验收 2）：/metrics 可见
	resp, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatalf("/metrics: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	mb, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(mb), "seakeep_client_retry_detected_total 2") {
		t.Fatalf("/metrics 缺 client_retry counter=2: %s", mb)
	}
}

// --retry-govern=false 一键回退：零治理（预算恒基准、零事件、counter=0）。
func TestServeRetryGovernOffZeroChange(t *testing.T) {
	var hits int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error"}}`))
	}))
	t.Cleanup(up.Close)
	cap := &eventCapture{}
	h, closer, err := assembleServe(ServeOptions{
		Listen:        "127.0.0.1:8787",
		Upstream:      up.URL,
		RetryAttempts: 2,
		RetryGovern:   false,
		LogOut:        io.Discard,
	}, cap.handle)
	if err != nil {
		t.Fatalf("装配: %v", err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(func() { _ = closer.Close(); ts.Close() })

	for i := 0; i < 2; i++ {
		resp := governServePost(t, ts.URL, "s1")
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		cap.awaitEvents(t, telemetry.KindRequestDone, i+1)
	}
	if hits != 4 {
		t.Fatalf("上游收到 = %d, want 4（2+2，无衰减）", hits)
	}
	if evs := cap.of(telemetry.KindClientRetry); len(evs) != 0 {
		t.Fatalf("关闭后不得有识别事件: %d", len(evs))
	}
}

// 风暴进入：25 × 429（单 attempt 不重试）→ gauge=1 + KindStorm 进入事件 + counter=24。
// 退出路径的端到端证据在 core 快参数测试（DefaultStormConfig 退出需大量成功样本，
// serve 层不重复耗时）。
func TestServeStormGaugeAndEvent(t *testing.T) {
	var hits int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits++
		w.Header().Set("Content-Type", "application/json")
		if hits <= 25 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"rate_limit_error"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"type":"message","id":"ok"}`))
	}))
	t.Cleanup(up.Close)
	cap := &eventCapture{}
	h, closer, err := assembleServe(ServeOptions{
		Listen:        "127.0.0.1:8787",
		Upstream:      up.URL,
		RetryAttempts: 1, // 单 attempt：请求数 = 样本数，无重试等待
		RetryGovern:   true,
		LogOut:        io.Discard,
	}, cap.handle)
	if err != nil {
		t.Fatalf("装配: %v", err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(func() { _ = closer.Close(); ts.Close() })

	host := mustServeUpstreamHost(t, up.URL)
	for i := 0; i < 25; i++ {
		resp := governServePost(t, ts.URL, "s1")
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		cap.awaitEvents(t, telemetry.KindRequestDone, i+1)
	}
	resp, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatalf("/metrics: %v", err)
	}
	mb, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(mb), "seakeep_storm_active 1") {
		t.Fatalf("25×429 后 gauge 应为 1: %s", mb)
	}
	storms := cap.of(telemetry.KindStorm)
	if len(storms) != 1 || !storms[0].StormActive || storms[0].Upstream != host {
		t.Fatalf("KindStorm 事件 = %+v, want 恰一次 (host=%s, active=true)", storms, host)
	}
	if retries := cap.of(telemetry.KindClientRetry); len(retries) != 24 {
		t.Fatalf("KindClientRetry 事件 = %d, want 24", len(retries))
	}
}

// 口径 7：Routes 进事件与日志字段（不进库列）。
func TestServeRoutesEventAndLogField(t *testing.T) {
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","id":"a"}`))
	}))
	t.Cleanup(upA.Close)
	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","id":"b"}`))
	}))
	t.Cleanup(upB.Close)
	cap := &eventCapture{}
	var logBuf bytes.Buffer
	h, closer, err := assembleServe(ServeOptions{
		Listen:    "127.0.0.1:8787",
		Upstreams: []string{upA.URL, upB.URL},
		LogOut:    &logBuf,
	}, cap.handle)
	if err != nil {
		t.Fatalf("装配: %v", err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(func() { _ = closer.Close(); ts.Close() })

	resp := governServePost(t, ts.URL, "s1")
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	cap.awaitEvents(t, telemetry.KindRequestDone, 1) // 总线异步：等投递再断言（自愈④同款）

	host := mustServeUpstreamHost(t, upA.URL)
	done := cap.of(telemetry.KindRequestDone)
	if len(done) != 1 {
		t.Fatalf("request_done 事件 = %d, want 1", len(done))
	}
	if len(done[0].Routes) == 0 || done[0].Routes[0] != host+":primary" {
		t.Fatalf("事件 Routes = %v, want [%s:primary]", done[0].Routes, host)
	}
	if !strings.Contains(logBuf.String(), `"routes"`) {
		t.Fatalf("日志缺 routes 字段: %s", logBuf.String())
	}
}

func mustServeUpstreamHost(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("解析 %q: %v", raw, err)
	}
	return u.Host
}
