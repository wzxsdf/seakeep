package cli

// T2.3 查询子命令测试（验收 1/3：临时库灌数 → 每命令 JSON 解析断言 + 表格子串断言）。
//
// 直调 run* 注入固定 now：usage/failures 的「本地自然日」窗口因此确定（含跨日样本）；
// 另有经 cobra Execute 的派发测试（注册、--data-dir 必填、位置参数校验）。
// 灌数走 store 正常写路径 + Close 排空（零丢失语义复用为确定性手段）。

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/wzxsdf/seakeep/internal/hub/store"
	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// cliNow 是本测试文件的固定「现在」（store 侧 qNow 同款手法）：事件时间与窗口
// 锚定同一时刻（跨日样本可控）。必须固定——首版用 time.Now()，00:00–03:00 跑时
// -1h/-30m 的事件锚点落进「昨天」，days:1 窗口 0 行必红（T2.3 审查 critical-1，
// 挂钟坑第 3 次复发，见 gotchas）。
var cliNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.Local)

func cliDayMidnight(offsetDays int) time.Time {
	mid := time.Date(cliNow.Year(), cliNow.Month(), cliNow.Day(), 0, 0, 0, 0, time.Local)
	return mid.AddDate(0, 0, offsetDays)
}

// cliEvAt 构造字段可断言的事件（字段值由 seed 推导）。
func cliEvAt(seed int, status int, ts time.Time) telemetry.Event {
	errStr := ""
	if status == 0 {
		errStr = "dial upstream: connection refused"
	}
	return telemetry.Event{
		Kind: telemetry.KindRequestDone, Time: ts, ReqID: uint64(seed),
		Method: "POST", Path: "/v1/messages", RawQuery: "beta=true",
		Model: "glm-5.3", Stream: seed%2 == 0, Status: status,
		ReqBytes: int64(100 + seed), RespBytes: int64(2000 + seed),
		RespContentType: "application/json", EstInputTokens: 10 * seed,
		Events: seed, DurationMS: int64(50 + seed), Err: errStr,
	}
}

// seedCLIStore 经正常写路径灌数，Close 排空保证全部落盘。
func seedCLIStore(t *testing.T, dir string, evs []telemetry.Event) {
	t.Helper()
	st, err := store.New(store.Config{Dir: dir, Now: func() time.Time { return cliNow }})
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	for _, e := range evs {
		st.Handle(e)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
}

func execSub(t *testing.T, cmd *cobra.Command, out *bytes.Buffer, args ...string) error {
	t.Helper()
	cmd.SetArgs(args)
	cmd.SetOut(out)
	cmd.SetErr(out)
	return cmd.Execute()
}

func TestQueryCommands_Registered(t *testing.T) {
	root := NewRoot()
	for _, name := range []string{"usage", "requests", "failures", "request"} {
		if _, _, err := root.Find([]string{name}); err != nil {
			t.Errorf("子命令 %s 未注册: %v", name, err)
		}
	}
}

func TestUsageCmd_DataDirRequired(t *testing.T) {
	var out bytes.Buffer
	if err := execSub(t, newUsageCmd(), &out); err == nil {
		t.Fatal("--data-dir 必填：缺省应报错")
	} else if !strings.Contains(err.Error(), "data-dir") {
		t.Fatalf("错误应指向 data-dir: %v", err)
	}
}

func TestUsageCmd_JSON(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, []telemetry.Event{
		cliEvAt(1, 200, cliNow.Add(-24*time.Hour)), // 昨天（--days 2 才进窗）
		cliEvAt(2, 200, cliNow.Add(-1*time.Hour)),
		cliEvAt(3, 500, cliNow.Add(-30*time.Minute)),
		cliEvAt(4, 0, cliNow.Add(-10*time.Minute)),
	})

	var out bytes.Buffer
	err := runUsage(&out, queryOpts{dataDir: dir, jsonOut: true, days: 2}, cliNow)
	if err != nil {
		t.Fatalf("runUsage --json: %v", err)
	}
	var u store.Usage
	if err := json.Unmarshal(out.Bytes(), &u); err != nil {
		t.Fatalf("JSON 解析: %v\nraw=%s", err, out.String())
	}
	// 聚合：4 请求 / 2 失败 / tokens=10*(1+2+3+4)=100 / 时延 [51,52,53,54]
	if u.Requests != 4 || u.Failures != 2 || u.EstInputTokens != 100 || u.Truncated != 0 {
		t.Fatalf("聚合不符: %+v", u)
	}
	if u.DurationP50MS != 52 || u.DurationP95MS != 53 || u.DurationMaxMS != 54 {
		t.Fatalf("分位数不符: p50=%d p95=%d max=%d（期望 52/53/54）",
			u.DurationP50MS, u.DurationP95MS, u.DurationMaxMS)
	}
	if !u.Since.Equal(cliDayMidnight(-1)) || !u.Until.Equal(cliDayMidnight(1)) {
		t.Fatalf("窗口不符: since=%v until=%v（期望 %v ~ %v）", u.Since, u.Until, cliDayMidnight(-1), cliDayMidnight(1))
	}
}

func TestUsageCmd_Table(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, []telemetry.Event{
		cliEvAt(2, 200, cliNow.Add(-1*time.Hour)),
		cliEvAt(3, 500, cliNow.Add(-30*time.Minute)),
		cliEvAt(4, 0, cliNow.Add(-10*time.Minute)),
	})

	var out bytes.Buffer
	if err := runUsage(&out, queryOpts{dataDir: dir, days: 1}, cliNow); err != nil {
		t.Fatalf("runUsage 表格: %v", err)
	}
	s := out.String()
	// 中文表头 + 时区诚实标注 + 数值（tokens=90、请求数 3、失败数 2）
	for _, want := range []string{"窗口", "本地时区", "请求数", "失败数", "预估输入", "截断", "3", "2", "90"} {
		if !strings.Contains(s, want) {
			t.Errorf("表格输出缺 %q:\n%s", want, s)
		}
	}
}

func TestUsageCmd_MissingDB(t *testing.T) {
	var out bytes.Buffer
	err := runUsage(&out, queryOpts{dataDir: filepath.Join(t.TempDir(), "nope"), days: 1}, cliNow)
	if err == nil {
		t.Fatal("库不存在应报错")
	}
	if !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("错误应含「不存在」: %v", err)
	}
}

func TestRequestsCmd_JSONAndTable(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, []telemetry.Event{
		cliEvAt(1, 200, cliNow.Add(-3*time.Hour)),
		cliEvAt(2, 200, cliNow.Add(-2*time.Hour)),
		cliEvAt(3, 200, cliNow.Add(-1*time.Hour)),
	})

	var out bytes.Buffer
	if err := runRequests(&out, queryOpts{dataDir: dir, jsonOut: true, limit: 2}); err != nil {
		t.Fatalf("runRequests --json: %v", err)
	}
	var rows []store.RequestRow
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatalf("JSON 解析: %v\nraw=%s", err, out.String())
	}
	if len(rows) != 2 || rows[0].ReqID != 3 || rows[1].ReqID != 2 {
		t.Fatalf("limit=2 应取最新 2 条（req_id [3 2]），实际 %+v", rows)
	}
	if rows[0].ID != 3 || rows[0].Status != 200 || rows[0].ReqBytes != 103 ||
		rows[0].EstInputTokens != 30 || rows[0].DurationMS != 53 || rows[0].Model != "glm-5.3" {
		t.Fatalf("字段不符: %+v", rows[0])
	}

	var tbl bytes.Buffer
	if err := runRequests(&tbl, queryOpts{dataDir: dir, limit: 2}); err != nil {
		t.Fatalf("runRequests 表格: %v", err)
	}
	for _, want := range []string{"请求ID", "路径", "glm-5.3", "/v1/messages"} {
		if !strings.Contains(tbl.String(), want) {
			t.Errorf("表格输出缺 %q:\n%s", want, tbl.String())
		}
	}

	// 空库形态：表格「无记录」、JSON []
	empty := t.TempDir()
	seedCLIStore(t, empty, nil)
	var outE bytes.Buffer
	if err := runRequests(&outE, queryOpts{dataDir: empty, jsonOut: true, limit: 5}); err != nil {
		t.Fatalf("runRequests 空库: %v", err)
	}
	if strings.TrimSpace(outE.String()) != "[]" {
		t.Fatalf("空库 JSON 应为 []，实际 %q", outE.String())
	}
	var tblE bytes.Buffer
	if err := runRequests(&tblE, queryOpts{dataDir: empty, limit: 5}); err != nil {
		t.Fatalf("runRequests 空库表格: %v", err)
	}
	if !strings.Contains(tblE.String(), "无记录") {
		t.Fatalf("空库表格应提示无记录:\n%s", tblE.String())
	}
}

func TestFailuresCmd_JSONAndTable(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, []telemetry.Event{
		cliEvAt(1, 200, cliNow.Add(-3*time.Hour)), // 成功：不出现
		cliEvAt(2, 500, cliNow.Add(-2*time.Hour)),
		cliEvAt(3, 0, cliNow.Add(-1*time.Hour)),
	})

	var out bytes.Buffer
	if err := runFailures(&out, queryOpts{dataDir: dir, jsonOut: true, days: 1, limit: 10}, cliNow); err != nil {
		t.Fatalf("runFailures --json: %v", err)
	}
	var rows []store.RequestRow
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatalf("JSON 解析: %v\nraw=%s", err, out.String())
	}
	if len(rows) != 2 || rows[0].Status != 0 || rows[1].Status != 500 {
		t.Fatalf("失败集合不符（期望最新在前 [0 500]）: %+v", rows)
	}
	if rows[0].Err == "" {
		t.Fatal("未达上游行应带错误摘要")
	}

	var tbl bytes.Buffer
	if err := runFailures(&tbl, queryOpts{dataDir: dir, days: 1, limit: 10}, cliNow); err != nil {
		t.Fatalf("runFailures 表格: %v", err)
	}
	for _, want := range []string{"错误", "dial upstream: connection refused"} {
		if !strings.Contains(tbl.String(), want) {
			t.Errorf("表格输出缺 %q:\n%s", want, tbl.String())
		}
	}
}

func TestRequestCmd_JSONTableAndErrors(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, []telemetry.Event{cliEvAt(7, 200, cliNow.Add(-1*time.Hour))})

	var out bytes.Buffer
	if err := runRequest(&out, queryOpts{dataDir: dir, jsonOut: true}, "1"); err != nil {
		t.Fatalf("runRequest --json: %v", err)
	}
	var r store.RequestRow
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("JSON 解析: %v\nraw=%s", err, out.String())
	}
	if r.ID != 1 || r.ReqID != 7 || r.Status != 200 || r.ReqBytes != 107 ||
		r.EstInputTokens != 70 || r.DurationMS != 57 || r.Model != "glm-5.3" ||
		r.Path != "/v1/messages" || r.Query != "beta=true" || r.Stream {
		t.Fatalf("字段不符: %+v", r)
	}

	var tbl bytes.Buffer
	if err := runRequest(&tbl, queryOpts{dataDir: dir}, "1"); err != nil {
		t.Fatalf("runRequest 表格: %v", err)
	}
	for _, want := range []string{"请求ID", "状态", "200", "glm-5.3"} {
		if !strings.Contains(tbl.String(), want) {
			t.Errorf("表格输出缺 %q:\n%s", want, tbl.String())
		}
	}

	// 未找到 → 明确错误（生产形态即非零退出码）
	var miss bytes.Buffer
	if err := runRequest(&miss, queryOpts{dataDir: dir}, "999"); err == nil {
		t.Fatal("不存在的 id 应报错")
	} else if !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("错误应含「不存在」: %v", err)
	}
	// 非数字 id
	var bad bytes.Buffer
	if err := runRequest(&bad, queryOpts{dataDir: dir}, "abc"); err == nil {
		t.Fatal("非数字 id 应报错")
	} else if !strings.Contains(err.Error(), "不是合法") {
		t.Fatalf("错误应说明 id 格式: %v", err)
	}
	// cobra 层：位置参数缺失
	var noarg bytes.Buffer
	if err := execSub(t, newRequestCmd(), &noarg); err == nil {
		t.Fatal("缺位置参数应报错")
	}
}
