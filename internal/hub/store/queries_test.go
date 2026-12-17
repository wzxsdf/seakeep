package store

// T2.3 读侧测试（验收 1：临时库逐字段断言；验收 2：EXPLAIN 走线断言防漂移）。
//
// 灌数走 Store 正常写路径 + Close 排空（「Close 零丢失」是 T2.2 验收，直接复用为
// 确定性灌数手段）；固定时钟注入 cfg.Now——保留期清理按同一时钟，固定历史时间戳
// 不会被误删（store_test 的 ev() 用相对时间的同一教训）。
//
// EXPLAIN 断言引用与实现相同的 SQL 常量：查询改写而索引没跟上时这里立刻红
//（验收 2 的防漂移机制）。走线已实证：failures 用 INDEXED BY 显式钉走
// idx_requests_status（优化器自由选择时倾向 ts 索引，见 sqlFailures 注释）。

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// qNow 是查询测试的固定「现在」（本地时区口径）：事件与时间窗都锚在它附近。
var qNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.Local)

// qDay 返回 qNow 所在月的 16+d 日 hour:m0（本地时区）。
func qDay(d, hour, m int) time.Time {
	return time.Date(2026, 12, 16+d, hour, m, 0, 0, time.Local)
}

// qe 构造字段可精确断言的事件（字段值由 seed 推导，见断言处的算式）。
func qe(seed int, ts time.Time, status int, durMS int64) telemetry.Event {
	errStr := ""
	if status == 0 {
		errStr = "dial upstream: connection refused" // 未达上游的典型形态
	}
	return telemetry.Event{
		Kind: telemetry.KindRequestDone, Time: ts, ReqID: uint64(seed),
		Method: "POST", Path: "/v1/messages", RawQuery: "beta=true",
		Model:    fmt.Sprintf("model-%d", seed%3),
		Stream:   seed%2 == 0,
		Status:   status,
		ReqBytes: int64(100 + seed), RespBytes: int64(2000 + seed),
		RespContentType: "application/json", EstInputTokens: 10 * seed,
		Events: seed, Truncated: seed%4 == 0,
		DurationMS: durMS, FirstByte: time.Duration(durMS) * time.Millisecond,
		Err: errStr,
	}
}

// seedQueryDB 经正常写路径灌数，Close 排空保证全部落盘（确定性）。
func seedQueryDB(t *testing.T, dir string, evs []telemetry.Event) {
	t.Helper()
	st, err := New(Config{Dir: dir, Now: func() time.Time { return qNow }})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, e := range evs {
		st.Handle(e)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func mustOpenReadOnly(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := OpenReadOnly(dir)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// usageFixture 是四事件固定样本：昨天 1 成功；今天 2 成功 / 1 上游 5xx / 1 未达上游。
func usageFixture() []telemetry.Event {
	return []telemetry.Event{
		qe(1, qDay(-1, 10, 0), 200, 10), // 昨天：成功（今日窗口外）
		qe(2, qDay(0, 9, 0), 200, 100),  // 今天：成功
		qe(3, qDay(0, 11, 0), 500, 200), // 今天：上游 5xx
		qe(4, qDay(0, 11, 30), 0, 50),   // 今天：未达上游（seed 4 → truncated=true）
	}
}

func TestQueryUsage_TodayWindow(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, usageFixture())
	db := mustOpenReadOnly(t, dir)

	since, until := qDay(0, 0, 0), qDay(1, 0, 0)
	u, err := QueryUsage(db, since, until)
	if err != nil {
		t.Fatalf("QueryUsage: %v", err)
	}
	if u.Requests != 3 || u.Failures != 2 || u.EstInputTokens != 90 || u.Truncated != 1 {
		t.Fatalf("聚合不符: requests=%d failures=%d tokens=%d truncated=%d（期望 3/2/90/1）",
			u.Requests, u.Failures, u.EstInputTokens, u.Truncated)
	}
	// 时延分位数：今日窗口 [100,200,50] → 排序 [50,100,200]；
	// 口径 sorted[int(p*(n-1))]：p50=idx1=100，p95=idx1=100，max=200。
	if u.DurationP50MS != 100 || u.DurationP95MS != 100 || u.DurationMaxMS != 200 {
		t.Fatalf("分位数不符: p50=%d p95=%d max=%d（期望 100/100/200）",
			u.DurationP50MS, u.DurationP95MS, u.DurationMaxMS)
	}
	if !u.Since.Equal(since) || !u.Until.Equal(until) {
		t.Fatalf("窗口回填不符: since=%v until=%v", u.Since, u.Until)
	}

	// 宽窗（--days 2 形态）：昨天的成功行进入聚合
	u2, err := QueryUsage(db, qDay(-1, 0, 0), until)
	if err != nil {
		t.Fatalf("QueryUsage 宽窗: %v", err)
	}
	if u2.Requests != 4 || u2.EstInputTokens != 100 {
		t.Fatalf("宽窗聚合不符: requests=%d tokens=%d（期望 4/100）", u2.Requests, u2.EstInputTokens)
	}
}

func TestQueryUsage_EmptyWindow(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, usageFixture())
	db := mustOpenReadOnly(t, dir)

	// 空窗（明天）：全零，分位数不产出 NaN/负数
	u, err := QueryUsage(db, qDay(1, 0, 0), qDay(2, 0, 0))
	if err != nil {
		t.Fatalf("QueryUsage: %v", err)
	}
	if u.Requests != 0 || u.Failures != 0 || u.EstInputTokens != 0 || u.Truncated != 0 ||
		u.DurationP50MS != 0 || u.DurationP95MS != 0 || u.DurationMaxMS != 0 {
		t.Fatalf("空窗应全零: %+v", u)
	}
}

func TestQueryRecent_OrderAndFields(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, []telemetry.Event{
		qe(5, qDay(0, 9, 0), 200, 100),
		qe(6, qDay(0, 11, 0), 200, 120),
		qe(7, qDay(-1, 10, 0), 200, 30),
	})
	db := mustOpenReadOnly(t, dir)

	rows, err := QueryRecent(db, 2)
	if err != nil {
		t.Fatalf("QueryRecent: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("limit=2 应返回 2 行，实际 %d", len(rows))
	}
	// 最新在前（ts DESC）：seed 6 (11:00) → seed 5 (09:00)
	if rows[0].ReqID != 6 || rows[1].ReqID != 5 {
		t.Fatalf("顺序不符: req_id=[%d %d]，期望 [6 5]", rows[0].ReqID, rows[1].ReqID)
	}
	// 逐字段（seed 6 的算式）：id 是库内 rowid，与落盘顺序一致（seed 6 第二条插入 → id=2）
	r := rows[0]
	if r.ID != 2 || r.ReqID != 6 || !r.Time.Equal(qDay(0, 11, 0)) ||
		r.Method != "POST" || r.Path != "/v1/messages" || r.Query != "beta=true" ||
		r.Model != "model-0" || !r.Stream || r.Status != 200 ||
		r.ReqBytes != 106 || r.RespBytes != 2006 || r.RespContentType != "application/json" ||
		r.EstInputTokens != 60 || r.Events != 6 || r.ParseErrs != 0 || r.Truncated ||
		r.DurationMS != 120 || r.FirstByte != 120*time.Millisecond || r.Err != "" {
		t.Fatalf("字段不符: %+v", r)
	}
}

func TestQueryRecent_EmptyAndBadLimit(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, nil) // 空库
	db := mustOpenReadOnly(t, dir)

	rows, err := QueryRecent(db, 5)
	if err != nil {
		t.Fatalf("QueryRecent 空库: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("空库应返回 0 行，实际 %d", len(rows))
	}
	if _, err := QueryRecent(db, 0); err == nil {
		t.Fatal("limit<=0 应报错")
	}
}

func TestQueryFailures_OnlyFailuresNewestFirst(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, usageFixture())
	db := mustOpenReadOnly(t, dir)

	since := qDay(0, 0, 0)
	rows, err := QueryFailures(db, since, 10)
	if err != nil {
		t.Fatalf("QueryFailures: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("应返回 2 条失败，实际 %d", len(rows))
	}
	// 最新在前：seed 4 (11:30, status=0) → seed 3 (11:00, status=500)；成功行不出现
	if rows[0].Status != 0 || rows[1].Status != 500 {
		t.Fatalf("失败集合不符: [%d %d]，期望 [0 500]", rows[0].Status, rows[1].Status)
	}
	if rows[0].Err == "" {
		t.Fatal("status=0 行应带网关侧错误摘要")
	}
	// limit 生效：1 条 = 最新失败
	rows1, err := QueryFailures(db, since, 1)
	if err != nil {
		t.Fatalf("QueryFailures limit=1: %v", err)
	}
	if len(rows1) != 1 || rows1[0].Status != 0 {
		t.Fatalf("limit=1 应取最新失败 status=0，实际 %+v", rows1)
	}
}

func TestQueryByID_FoundAndMissing(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, []telemetry.Event{qe(8, qDay(0, 10, 0), 418, 77)})
	db := mustOpenReadOnly(t, dir)

	r, err := QueryByID(db, 1) // 首行 rowid=1
	if err != nil {
		t.Fatalf("QueryByID: %v", err)
	}
	if r.ID != 1 || r.ReqID != 8 || r.Status != 418 || r.DurationMS != 77 ||
		r.EstInputTokens != 80 || r.Model != "model-2" || !r.Stream || // seed 8 偶数 → stream
		r.RespBytes != 2008 || !r.Time.Equal(qDay(0, 10, 0)) {
		t.Fatalf("字段不符: %+v", r)
	}
	_, err = QueryByID(db, 99999)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("未找到应包 sql.ErrNoRows，实际 %v", err)
	}
}

func TestOpenReadOnly_MissingDBClearErrorNoCreation(t *testing.T) {
	// 只读打开不存在的库会静默建空库（modernc 行为）——必须先判存在并给出
	// 「serve 未以 --data-dir 启动过」的提示；且不得创建文件（坑在任务包）。
	dir := t.TempDir()
	_, err := OpenReadOnly(dir)
	if err == nil {
		t.Fatal("库不存在应报错")
	}
	if !strings.Contains(err.Error(), "不存在") || !strings.Contains(err.Error(), "--data-dir") {
		t.Fatalf("错误应含「不存在」与 serve 提示: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "seakeep.db")); !os.IsNotExist(statErr) {
		t.Fatal("OpenReadOnly 不得创建库文件")
	}
}

// explainPlan 跑 EXPLAIN QUERY PLAN，拼接 detail 列（第 4 列；前三列是 id/parent/notused）。
func explainPlan(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN %q: %v", query, err)
	}
	defer func() { _ = rows.Close() }()
	var sb strings.Builder
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("EXPLAIN scan: %v", err)
		}
		sb.WriteString(detail)
		sb.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("EXPLAIN rows: %v", err)
	}
	return sb.String()
}

// TestExplain_Plans 是验收 2：四个查询常量的索引走线断言（引用同一常量——
// 查询改写而索引没跟上时这里立刻红）。
func TestExplain_Plans(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, usageFixture())
	db := mustOpenReadOnly(t, dir)

	cases := []struct {
		name  string
		query string
		args  []any
		want  string
	}{
		{"usage聚合走ts索引", sqlUsageAgg, []any{1, 2}, "idx_requests_ts"},
		{"usage时延走ts索引", sqlUsageDurations, []any{1, 2}, "idx_requests_ts"},
		{"requests列表走ts索引", sqlRecent, []any{20}, "idx_requests_ts"},
		{"failures走status索引", sqlFailures, []any{1, 20}, "idx_requests_status"},
		{"byID走主键", sqlByID, []any{1}, "INTEGER PRIMARY KEY"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := explainPlan(t, db, tc.query, tc.args...)
			if !strings.Contains(plan, tc.want) {
				t.Fatalf("走线断言失败：plan 不含 %q\nplan:\n%s\nquery:\n%s", tc.want, plan, tc.query)
			}
		})
	}
}
