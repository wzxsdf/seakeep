package cli

// T4.2 验收 1 的机器替身（serve 端到端面）：OpenTelemetry Go SDK 造
// `claude_code.llm_request` span → TraceContext Inject 注入请求头 → serve 装配
// （OTLP handler 接收客户端 span + 代理路径产生网关 attempt span）→ closer.Close()
// 落库 → 查 otlp_spans：两侧同 trace_id、attempt span 的 parent_span_id == 客户端
// span id、service_name 区分两侧。SDK 仅测试引用（ADR-0007/白名单）；进程内不联网。

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const spanE2EUpstreamBody = `{"id":"msg_span","type":"message","role":"assistant","model":"claude-sonnet-4-5",` +
	`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",` +
	`"usage":{"input_tokens":1,"output_tokens":1}}`

const spanE2ERequestBody = `{"model":"claude-sonnet-4-5","max_tokens":64}`

func TestServeAttemptSpanJoinsClientTrace(t *testing.T) {
	dir := t.TempDir()
	var upTraceparent string // C12 透传原样牙（审查 nit-2）：上游侧捕获转发头
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		upTraceparent = r.Header.Get("Traceparent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(spanE2EUpstreamBody))
	}))
	t.Cleanup(up.Close)

	h, closer, err := assembleServe(ServeOptions{
		Listen:     "127.0.0.1:8787",
		Upstream:   up.URL,
		OTLPListen: "127.0.0.1:4318",
		DataDir:    dir,
		LogOut:     io.Discard,
	})
	if err != nil {
		t.Fatalf("装配: %v", err)
	}
	oh := otlpHandlerOf(t, h)
	ots := httptest.NewServer(oh)
	t.Cleanup(ots.Close) // 泄漏防线：SDK exporter 连接随回收

	ctx := context.Background()
	exp, terr := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(ots.URL+"/v1/traces"), otlptracehttp.WithInsecure())
	if terr != nil {
		t.Fatalf("trace exporter: %v", terr)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp),
		sdktrace.WithResource(resource.NewWithAttributes("https://opentelemetry.io/schemas/1.26.0",
			attribute.String("service.name", "claude-code"))))
	tracer := tp.Tracer("test")
	tctx, sp := tracer.Start(ctx, "claude_code.llm_request")
	sc := sp.SpanContext()

	// TraceContext Inject → 带 traceparent 的请求过代理（验收 1 的注入形态——非手工拼头）。
	hdr := http.Header{}
	propagation.TraceContext{}.Inject(tctx, propagation.HeaderCarrier(hdr))
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(spanE2ERequestBody))
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("代理请求 status = %d, want 200；body=%q", rec.Code, rec.Body.String())
	}
	if got := upTraceparent; got == "" || got != hdr.Get("Traceparent") {
		t.Fatalf("traceparent 透传变形: 上游收到 %q, want 入站原值 %q（C12 只读不改不剥——审查 nit-2）", got, hdr.Get("Traceparent"))
	}
	sp.End()
	if serr := tp.Shutdown(ctx); serr != nil {
		t.Fatalf("trace flush: %v", serr)
	}

	// 排空 store 队列落盘 → 查库核对两侧级联。
	if cerr := closer.Close(); cerr != nil {
		t.Fatalf("closer: %v", cerr)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "seakeep.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var cliTrace, cliSpan string
	if err := db.QueryRow(`SELECT trace_id, span_id FROM otlp_spans WHERE service_name = ?`, "claude-code").Scan(&cliTrace, &cliSpan); err != nil {
		t.Fatalf("客户端 span 未落库: %v", err)
	}
	if got := sc.SpanID().String(); got != cliSpan {
		t.Fatalf("客户端 span id 经 OTLP 落库 = %q, want SDK 侧 %q（往返保真）", cliSpan, got)
	}
	var gwTrace, gwSpan, gwParent, gwName string
	if err := db.QueryRow(`SELECT trace_id, span_id, parent_span_id, name FROM otlp_spans WHERE service_name = ?`, "seakeep-gateway").Scan(&gwTrace, &gwSpan, &gwParent, &gwName); err != nil {
		t.Fatalf("网关 attempt span 未落库: %v", err)
	}
	if gwName != "seakeep.attempt" {
		t.Fatalf("attempt span name = %q, want seakeep.attempt", gwName)
	}
	if gwTrace != cliTrace {
		t.Fatalf("trace 未续接: 网关 %q ≠ 客户端 %q（验收 1）", gwTrace, cliTrace)
	}
	if gwParent != cliSpan {
		t.Fatalf("父未挂接: 网关 parent_span_id %q ≠ 客户端 span_id %q（验收 1）", gwParent, cliSpan)
	}
	if gwSpan == gwParent || gwSpan == "" {
		t.Fatalf("网关 span id = %q, want 全新非空且 ≠ 父", gwSpan)
	}
}
