package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ---- T3.6b：serve 四 flag 与装配（口径 6；默认全 0 = 现状零改动）----

func TestServeRatelimitFlagsParse(t *testing.T) {
	cmd := newServeCmd()
	if err := cmd.ParseFlags([]string{
		"--max-inflight", "8",
		"--per-session-inflight", "2",
		"--rpm", "60",
		"--tpm", "100000",
	}); err != nil {
		t.Fatalf("ParseFlags: %v（T3.6b 四个限流 flag 应存在）", err)
	}
	for _, f := range []string{"max-inflight", "per-session-inflight", "rpm", "tpm"} {
		v, err := cmd.Flags().GetInt(f)
		if err != nil || v == 0 {
			t.Fatalf("flag %s = %d (err=%v), want 非零", f, v, err)
		}
	}
}

func TestServeRatelimitAssemblesAndLimits(t *testing.T) {
	// 装配 + 端到端限流：rpm=1 → 第 2 请求 429 + /metrics 计数 1（拒绝观测接线）。
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	t.Cleanup(up.Close)
	h, closer, err := assembleServe(ServeOptions{
		Listen:   "127.0.0.1:8787",
		Upstream: up.URL,
		RPM:      1,
		LogOut:   io.Discard,
	})
	if err != nil {
		t.Fatalf("带限流装配: %v", err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(func() { _ = closer.Close(); ts.Close() })

	resp, err := http.Post(ts.URL+"/v1/messages", "application/json",
		strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("第 1 请求: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("第 1 请求 = %d, want 200", resp.StatusCode)
	}

	resp2, err := http.Post(ts.URL+"/v1/messages", "application/json",
		strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("第 2 请求: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("第 2 请求 = %d, want 429（rpm=1 已耗尽）", resp2.StatusCode)
	}
	if v := resp2.Header.Get("X-Should-Retry"); v != "true" {
		t.Fatalf("X-Should-Retry = %q, want true", v)
	}

	// 拒绝观测：/metrics 的无标签 counter 记到 1。
	mresp, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer func() { _ = mresp.Body.Close() }()
	mb, _ := io.ReadAll(mresp.Body)
	if !strings.Contains(string(mb), "seakeep_ratelimit_rejected_total 1") {
		t.Fatalf("/metrics 缺 seakeep_ratelimit_rejected_total 1（拒绝观测断线）:\n%s", mb)
	}
}

func TestServeRatelimitValidateError(t *testing.T) {
	// 口径 6：装配期校验——负值显式失败（配置解析失败优于静默降级，ADR-0010）。
	_, closer, err := assembleServe(ServeOptions{
		Listen:      "127.0.0.1:8787",
		Upstream:    "http://127.0.0.1:1",
		MaxInflight: -1,
		LogOut:      io.Discard,
	})
	if err == nil {
		if closer != nil {
			_ = closer.Close()
		}
		t.Fatal("MaxInflight=-1 应装配期报错")
	}
	if closer != nil {
		_ = closer.Close()
	}
	if !strings.Contains(err.Error(), "ratelimit") {
		t.Fatalf("报错应指明 ratelimit 来源: %v", err)
	}
}
