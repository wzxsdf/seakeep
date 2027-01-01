package cli

// T4.1b 往返真实形态（验收 1 的 serve 端到端面）：OpenTelemetry Go SDK exporter →
// serve 装配的 OTLP handler → 总线 → store v4 三表 → 查库核对。SDK 仅测试引用
//（ADR-0007/白名单）；进程内不联网（httptest）。验收 2（真实 Claude Code 导出）
// 由人跑（挂账）——本测试是它的机器可复验替身。

import (
	"context"
	"database/sql"
	"io"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func TestServeOTLPRoundTripSDKToStore(t *testing.T) {
	dir := t.TempDir()
	h, closer, err := assembleServe(ServeOptions{
		Listen:     "127.0.0.1:8787",
		Upstream:   "http://127.0.0.1:1",
		OTLPListen: "127.0.0.1:4318",
		DataDir:    dir,
		LogOut:     io.Discard,
	})
	if err != nil {
		t.Fatalf("装配: %v", err)
	}
	oh := otlpHandlerOf(t, h)
	ts := httptest.NewServer(oh)
	t.Cleanup(ts.Close) // 泄漏防线：SDK exporter 的连接与服务 goroutine 随之回收
	ctx := context.Background()

	// traces
	texp, terr := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(ts.URL+"/v1/traces"), otlptracehttp.WithInsecure())
	if terr != nil {
		t.Fatalf("trace exporter: %v", terr)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(texp),
		sdktrace.WithResource(resource.NewWithAttributes("https://opentelemetry.io/schemas/1.26.0",
			attribute.String("service.name", "claude-code"))))
	_, sp := tp.Tracer("test").Start(ctx, "claude_code.llm_request")
	sp.End()
	if serr := tp.Shutdown(ctx); serr != nil {
		t.Fatalf("trace flush: %v", serr)
	}
	// metrics（cumulative + delta 双 exporter——验收 3 的库侧形态）
	newMexp := func(delta bool) *sdkmetric.PeriodicReader {
		opts := []otlpmetrichttp.Option{
			otlpmetrichttp.WithEndpointURL(ts.URL + "/v1/metrics"), otlpmetrichttp.WithInsecure(),
		}
		if delta {
			opts = append(opts, otlpmetrichttp.WithTemporalitySelector(
				func(sdkmetric.InstrumentKind) metricdata.Temporality { return metricdata.DeltaTemporality }))
		}
		exp, merr := otlpmetrichttp.New(ctx, opts...)
		if merr != nil {
			t.Fatalf("metric exporter: %v", merr)
		}
		return sdkmetric.NewPeriodicReader(exp, sdkmetric.WithInterval(time.Hour))
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(newMexp(false)),
		sdkmetric.WithReader(newMexp(true)))
	meter := mp.Meter("test")
	cnt, _ := meter.Float64Counter("token_usage")
	cnt.Add(ctx, 7)
	if merr := mp.Shutdown(ctx); merr != nil {
		t.Fatalf("metric flush: %v", merr)
	}
	// logs
	lexp, lerr := otlploghttp.New(ctx,
		otlploghttp.WithEndpointURL(ts.URL+"/v1/logs"), otlploghttp.WithInsecure())
	if lerr != nil {
		t.Fatalf("log exporter: %v", lerr)
	}
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(lexp)))
	logger := lp.Logger("test")
	var rec otellog.Record
	rec.SetSeverity(otellog.SeverityError)
	rec.SetBody(attribute.StringValue("api_error"))
	logger.Emit(ctx, rec)
	if lerr := lp.Shutdown(ctx); lerr != nil {
		t.Fatalf("log flush: %v", lerr)
	}

	// 关闭装配（排空 store 队列落盘）→ 查库
	if cerr := closer.Close(); cerr != nil {
		t.Fatalf("closer: %v", cerr)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "seakeep.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	assertCount(t, db, "otlp_spans", 1)
	var spanName string
	if err := db.QueryRow(`SELECT name FROM otlp_spans`).Scan(&spanName); err != nil || spanName != "claude_code.llm_request" {
		t.Fatalf("span 行不符: name=%q err=%v", spanName, err)
	}
	for _, temp := range []string{"cumulative", "delta"} {
		var n int64
		if err := db.QueryRow(`SELECT COUNT(*) FROM otlp_metric_points WHERE temporality=?`, temp).Scan(&n); err != nil || n < 1 {
			t.Fatalf("otlp_metric_points %s 行数 = %d (err=%v), want ≥1（验收 3 库侧）", temp, n, err)
		}
	}
	assertCount(t, db, "otlp_logs", 1)
	var logBody string
	if err := db.QueryRow(`SELECT body FROM otlp_logs`).Scan(&logBody); err != nil || logBody != "api_error" {
		t.Fatalf("log 行不符: body=%q err=%v", logBody, err)
	}
}

func assertCount(t *testing.T, db *sql.DB, tbl string, want int64) {
	t.Helper()
	var n int64
	if err := db.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil || n != want {
		t.Fatalf("%s 行数 = %d (err=%v), want %d", tbl, n, err, want)
	}
}
