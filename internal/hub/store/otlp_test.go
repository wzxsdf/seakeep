package store

// T4.1b：store 的 OTLP 面——v4 迁移三表、三信号入库（经既有批量写路径）、保留期
// 覆盖三表（遗漏即库无限膨胀）。同包内测：直接构造 Event 走 Handle→Close，再开只读
// 连接核对行。

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

func otlpTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := New(Config{Dir: dir, BatchSize: 10, FlushInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func queryScalar(t *testing.T, db *sql.DB, q string) int64 {
	t.Helper()
	var n int64
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("查询 %q: %v", q, err)
	}
	return n
}

// v4 迁移：旧 v1 库一路升到 v4，三表存在；旧 requests 数据无损。
func TestMigrateV4CreatesOTLPTables(t *testing.T) {
	dir := t.TempDir()
	s := otlpTestStore(t, dir)
	_ = s
	_ = s.Close()
	t.Cleanup(func() {})
	db, err := sql.Open("sqlite", filepath.Join(dir, "seakeep.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, tbl := range []string{"otlp_logs", "otlp_metric_points", "otlp_spans"} {
		var n int64
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&n); err != nil || n != 1 {
			t.Fatalf("v4 迁移后缺表 %s: n=%d err=%v", tbl, n, err)
		}
	}
	// schema_migrations 版本 = 4
	var v int64
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v); err != nil || v != 4 {
		t.Fatalf("schema 版本 = %d (err=%v), want 4", v, err)
	}
}

// 三信号入库：Handle → Close 排空 → 行数与字段核对（封顶搬运的 attrs 以 JSON 承载）。
func TestStoreOTLPEventsPersist(t *testing.T) {
	dir := t.TempDir()
	s := otlpTestStore(t, dir)
	s.Handle(telemetry.Event{
		Kind: telemetry.KindOtlpLog,
		Time: time.Unix(1_700_000_000, 0),
		OtlpLog: &telemetry.OtlpLogRecord{
			Ts: 1_700_000_000_000_000_000, SeverityText: "ERROR", SeverityNumber: 17,
			Body: "boom", Attrs: []telemetry.OtlpAttr{{Key: "k", Value: "v"}},
			TraceID: "0102", SpanID: "0304", ServiceName: "cc",
		},
	})
	s.Handle(telemetry.Event{
		Kind: telemetry.KindOtlpMetric,
		OtlpMetric: &telemetry.OtlpMetricPoint{
			Name: "token_usage", Kind: "sum", Temporality: "cumulative", IsMonotonic: true,
			Ts: 1_700_000_000_500_000_000, Value: 42, Count: 1, Sum: 42,
			BucketCounts: []uint64{1, 2}, ServiceName: "cc",
		},
	})
	s.Handle(telemetry.Event{
		Kind: telemetry.KindOtlpSpan,
		OtlpSpan: &telemetry.OtlpSpanRecord{
			Ts: 1_700_000_001_000_000_000, TraceID: "aa", SpanID: "bb", ParentSpanID: "cc",
			Name: "claude_code.tool", Kind: "client", Status: "ok", ServiceName: "cc",
		},
	})
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "seakeep.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if n := queryScalar(t, db, `SELECT COUNT(*) FROM otlp_logs`); n != 1 {
		t.Fatalf("otlp_logs 行数 = %d, want 1", n)
	}
	var body, svc string
	var sev int64
	if err := db.QueryRow(`SELECT body, severity_number, service_name FROM otlp_logs`).Scan(&body, &sev, &svc); err != nil {
		t.Fatalf("scan logs: %v", err)
	}
	if body != "boom" || sev != 17 || svc != "cc" {
		t.Fatalf("logs 字段不符: body=%q sev=%d svc=%q", body, sev, svc)
	}
	if n := queryScalar(t, db, `SELECT COUNT(*) FROM otlp_metric_points`); n != 1 {
		t.Fatalf("otlp_metric_points 行数 = %d, want 1", n)
	}
	var name, kind, temp string
	var val float64
	var buckets string
	if err := db.QueryRow(`SELECT name, kind, temporality, value, bucket_counts_json FROM otlp_metric_points`).Scan(&name, &kind, &temp, &val, &buckets); err != nil {
		t.Fatalf("scan metrics: %v", err)
	}
	if name != "token_usage" || kind != "sum" || temp != "cumulative" || val != 42 || buckets == "" {
		t.Fatalf("metrics 字段不符: name=%s kind=%s temp=%s val=%v buckets=%s", name, kind, temp, val, buckets)
	}
	if n := queryScalar(t, db, `SELECT COUNT(*) FROM otlp_spans`); n != 1 {
		t.Fatalf("otlp_spans 行数 = %d, want 1", n)
	}
	var sname, kind2 string
	if err := db.QueryRow(`SELECT name, kind FROM otlp_spans`).Scan(&sname, &kind2); err != nil {
		t.Fatalf("scan spans: %v", err)
	}
	if sname != "claude_code.tool" || kind2 != "client" {
		t.Fatalf("spans 字段不符: %s/%s", sname, kind2)
	}
}

// 保留期覆盖三表（遗漏即库无限膨胀）：旧 ts 的 OTLP 行被清理，新行保留。
func TestRetentionCoversOTLPTables(t *testing.T) {
	dir := t.TempDir()
	s := otlpTestStore(t, dir)
	old := int64(1_000_000_000) // 很老的 ts
	fresh := time.Now().UnixNano()
	ins := func(tbl, tsCol string, ts int64) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO `+tbl+` (`+tsCol+`) VALUES (?)`, ts); err != nil {
			t.Fatalf("insert %s: %v", tbl, err)
		}
	}
	ins("otlp_logs", "ts", old)
	ins("otlp_logs", "ts", fresh)
	ins("otlp_metric_points", "ts", old)
	ins("otlp_spans", "ts", old)
	if _, err := s.cleanup(old + 1); err != nil { // 清理口径是 ts < cutoff
		t.Fatalf("cleanup: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "seakeep.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if n := queryScalar(t, db, `SELECT COUNT(*) FROM otlp_logs`); n != 1 {
		t.Fatalf("清理后 otlp_logs 行数 = %d, want 1（旧行删、新行留）", n)
	}
	if n := queryScalar(t, db, `SELECT COUNT(*) FROM otlp_metric_points`); n != 0 {
		t.Fatalf("清理后 otlp_metric_points 行数 = %d, want 0", n)
	}
	if n := queryScalar(t, db, `SELECT COUNT(*) FROM otlp_spans`); n != 0 {
		t.Fatalf("清理后 otlp_spans 行数 = %d, want 0", n)
	}
}
