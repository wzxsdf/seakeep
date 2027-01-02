package cli

// T4.1b：serve 的 OTLP 接收装配——--otlp-listen 默认 127.0.0.1:4318（01 §配置示例同值）、
// 空串显式关闭、非回环装配期拒绝（不可协商项 5）；三端点解码错误面（400/415）；
// 事件经总线发布（遥测绝不影响请求——ADR-0010）。OTLP 端点在独立 handler 上
//（绝不挂主 mux——/v1/* 路径空间属于透传代理）。

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

const otlpLogsJSON = `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"cc"}}]},` +
	`"scopeLogs":[{"scope":{"name":"s"},"logRecords":[{"timeUnixNano":"1700000000000000000",` +
	`"severityText":"ERROR","severityNumber":17,"body":{"stringValue":"boom"}}]}]}]}`

// otlpHandlerOf 从装配产物取出 OTLP handler（type assertion——签名零变化）。
func otlpHandlerOf(t *testing.T, h http.Handler) http.Handler {
	t.Helper()
	op, ok := h.(interface{ OTLPHandler() http.Handler })
	if !ok {
		t.Fatal("装配产物未实现 OTLPHandler()（type assertion 失败）")
	}
	return op.OTLPHandler()
}

func TestServeOTLPFlagsParse(t *testing.T) {
	cmd := newServeCmd()
	if err := cmd.ParseFlags([]string{}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	v, err := cmd.Flags().GetString("otlp-listen")
	if err != nil || v != "127.0.0.1:4318" {
		t.Fatalf("--otlp-listen 默认 = %q (err=%v), want 127.0.0.1:4318（01 §配置示例同值）", v, err)
	}
	if err := cmd.ParseFlags([]string{"--otlp-listen="}); err != nil {
		t.Fatalf("ParseFlags empty: %v", err)
	}
	if v, _ := cmd.Flags().GetString("otlp-listen"); v != "" {
		t.Fatalf("--otlp-listen= 应为空串（显式关闭）, got %q", v)
	}
}

func TestServeOTLPEndpointsAndErrors(t *testing.T) {
	cap := &eventCapture{}
	h, closer, err := assembleServe(ServeOptions{
		Listen:     "127.0.0.1:8787",
		Upstream:   "http://127.0.0.1:1", // 不触上游——本测试只打 OTLP 端点
		OTLPListen: "127.0.0.1:4318",
		LogOut:     io.Discard,
	}, cap.handle)
	if err != nil {
		t.Fatalf("装配: %v", err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	oh := otlpHandlerOf(t, h)
	ts := httptest.NewServer(oh)
	t.Cleanup(ts.Close)

	post := func(path, ct, body string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return resp
	}
	// 合法 logs（JSON 编码）→ 200 + KindOtlpLog 事件
	resp := post("/v1/logs", "application/json", otlpLogsJSON)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("合法 logs = %d, want 200", resp.StatusCode)
	}
	cap.awaitEvents(t, telemetry.KindOtlpLog, 1)
	evs := cap.of(telemetry.KindOtlpLog)
	if len(evs) == 0 || evs[0].OtlpLog == nil || evs[0].OtlpLog.Body != "boom" {
		t.Fatalf("KindOtlpLog 事件缺失或字段不符: %+v", evs)
	}
	if evs[0].OtlpLog.ServiceName != "cc" {
		t.Fatalf("ServiceName = %q, want cc", evs[0].OtlpLog.ServiceName)
	}
	// 非法体 → 400（验收 4 的 HTTP 映射）
	resp = post("/v1/logs", "application/json", "{broken")
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法体 = %d, want 400", resp.StatusCode)
	}
	// 未知 Content-Type → 415
	resp = post("/v1/logs", "text/plain", "{}")
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("未知 ct = %d, want 415", resp.StatusCode)
	}
	// metrics / traces 端点在
	resp = post("/v1/metrics", "application/json", `{"resourceMetrics":[]}`)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("metrics 端点 = %d, want 200", resp.StatusCode)
	}
	resp = post("/v1/traces", "application/json", `{"resourceSpans":[]}`)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("traces 端点 = %d, want 200", resp.StatusCode)
	}
}

// 显式关闭（--otlp-listen=）：零改动形态——装配产物无 OTLPHandler。
func TestServeOTLPDisabledZeroChange(t *testing.T) {
	h, closer, err := assembleServe(ServeOptions{
		Listen:     "127.0.0.1:8787",
		Upstream:   "http://127.0.0.1:1",
		OTLPListen: "",
		LogOut:     io.Discard,
	})
	if err != nil {
		t.Fatalf("装配: %v", err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	if op, ok := h.(interface{ OTLPHandler() http.Handler }); !ok || op.OTLPHandler() != nil {
		t.Fatal("显式关闭后 OTLPHandler 应为 nil")
	}
}

// 非回环装配期拒绝（AGENTS 不可协商项 5；isLoopbackListen 同款先例）。
func TestServeOTLPNonLoopbackRejected(t *testing.T) {
	_, closer, err := assembleServe(ServeOptions{
		Listen:     "127.0.0.1:8787",
		Upstream:   "http://127.0.0.1:1",
		OTLPListen: "0.0.0.0:4318",
		LogOut:     io.Discard,
	})
	if err == nil {
		_ = closer.Close()
		t.Fatal("非回环 --otlp-listen 应装配期拒绝")
	}
	if !strings.Contains(err.Error(), "回环") {
		t.Fatalf("错误信息应点名回环: %v", err)
	}
}

// 主 mux 不得吞掉 OTLP 路径：/v1/traces 在主 handler 上不存在（透传代理的路径空间
// 不受 OTLP 污染——两台服务器语义）。
func TestServeOTLPNotOnMainMux(t *testing.T) {
	h, closer, err := assembleServe(ServeOptions{
		Listen:   "127.0.0.1:8787",
		Upstream: "http://127.0.0.1:1",
		LogOut:   io.Discard,
	})
	if err != nil {
		t.Fatalf("装配: %v", err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	resp, err := http.Post(ts.URL+"/v1/logs", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	// 主 handler 上 /v1/logs 会被代理转发到不可达上游（连接失败）——绝不返回 200
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("主 mux 不得承载 OTLP 端点（got 200——路径空间被污染）")
	}
}
