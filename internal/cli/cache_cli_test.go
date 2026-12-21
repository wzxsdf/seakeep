package cli

// T2.5a：cache 子命令测试——聚合（命中率口径）、逐轮时间线（变化层判定）、空窗与
// 未找到会话的诚实形态、flag 装配。固定时钟 + 临时库（query_cli_test 同款手法）：
// 需要确定性时间窗的用例直接调 runCache 并注入 cliNow；cobra 只测 flag 与装配
//（执行路径会取真实挂钟 time.Now，与固定 fixture 差 5 天必红——挂钟坑第 3 次复发
// 的教训，见 gotchas）。

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// cliTurnEv 构造带会话与分层哈希的事件。
func cliTurnEv(reqID uint64, session string, ts time.Time, status int, in, out, cr, cw5, cw1 int64,
	sys, tools, msgs []string) telemetry.Event {
	return telemetry.Event{
		Kind: telemetry.KindRequestDone, Time: ts, ReqID: reqID,
		Method: "POST", Path: "/v1/messages", Model: "glm-5.3", Status: status,
		SessionID:   session,
		InputTokens: in, OutputTokens: out, CacheReadTokens: cr, CacheWrite5mTokens: cw5, CacheWrite1hTokens: cw1,
		SystemHashes: sys, SystemTotal: len(sys),
		ToolsHashes: tools, ToolsTotal: len(tools),
		MessageHashes: msgs, MessageTotal: len(msgs),
	}
}

// cacheJSON / cacheSessionJSON 是聚合输出的镜像（测试自己解析，不依赖实现类型）。
type cacheJSON struct {
	Since              string             `json:"since"`
	Until              string             `json:"until"`
	Requests           int64              `json:"requests"`
	UsageRequests      int64              `json:"usage_requests"`
	HitRate            *float64           `json:"hit_rate"`
	InputTokens        int64              `json:"input_tokens"`
	CacheReadTokens    int64              `json:"cache_read_tokens"`
	CacheWrite5mTokens int64              `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64              `json:"cache_write_1h_tokens"`
	BySession          []cacheSessionJSON `json:"by_session"`
}

type cacheSessionJSON struct {
	SessionID          string   `json:"session_id"`
	Requests           int64    `json:"requests"`
	UsageRequests      int64    `json:"usage_requests"`
	HitRate            *float64 `json:"hit_rate"`
	InputTokens        int64    `json:"input_tokens"`
	CacheReadTokens    int64    `json:"cache_read_tokens"`
	CacheWrite5mTokens int64    `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64    `json:"cache_write_1h_tokens"`
}

// runCacheJSON 以固定时钟执行聚合形态并解析 JSON。
func runCacheJSON(t *testing.T, opts queryOpts) cacheJSON {
	t.Helper()
	var buf bytes.Buffer
	if err := runCache(&buf, opts, cliNow); err != nil {
		t.Fatalf("runCache: %v", err)
	}
	var out cacheJSON
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("解析 cache --json 输出: %v\n原始输出: %s", err, buf.String())
	}
	return out
}

func cacheFixture() []telemetry.Event {
	s1 := []string{"sys1"}
	t2 := []string{"tool-a", "tool-b"}
	m2 := []string{"m1", "m2"}
	m3 := []string{"m1", "m2", "m3"}
	return []telemetry.Event{
		cliTurnEv(1, "sess-a", cliNow.Add(-2*time.Hour), 200, 500, 10, 0, 500, 0, s1, t2, m2),
		cliTurnEv(2, "sess-a", cliNow.Add(-1*time.Hour), 200, 500, 10, 500, 0, 0, s1, t2, m3),
		cliTurnEv(3, "sess-b", cliNow.Add(-30*time.Minute), 200, 900, 5, 100, 0, 0, s1, t2, m2),
		cliEvAt(4, 0, cliNow.Add(-20*time.Minute)), // 未达上游：无 usage（cliEvAt 模型 model-1）
	}
}

func TestCacheCmd_AggregateJSON(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, cacheFixture())
	out := runCacheJSON(t, queryOpts{dataDir: dir, days: 1, jsonOut: true})
	if out.Since == "" || out.Until == "" {
		t.Fatalf("JSON 顶层应有小写 since/until 键: %q %q", out.Since, out.Until)
	}
	if out.Requests != 4 {
		t.Fatalf("requests = %d, want 4", out.Requests)
	}
	if out.UsageRequests != 3 {
		t.Fatalf("usage_requests = %d, want 3（失败行无 usage 不计）", out.UsageRequests)
	}
	// 口径：分母 = 输入 500+500+900 + 缓存读 0+500+100 + 写5m 500 = 3000；分子 = 600 → 0.2
	if out.HitRate == nil || *out.HitRate != 0.2 {
		t.Fatalf("hit_rate = %v, want 0.2", out.HitRate)
	}
	if out.InputTokens != 1900 || out.CacheReadTokens != 600 || out.CacheWrite5mTokens != 500 || out.CacheWrite1hTokens != 0 {
		t.Fatalf("token 合计不符: %+v", out)
	}
	if len(out.BySession) != 2 || out.BySession[0].SessionID != "sess-a" || out.BySession[1].SessionID != "sess-b" {
		t.Fatalf("按会话应为 session_id 升序两行: %+v", out.BySession)
	}
	if out.BySession[0].HitRate == nil || *out.BySession[0].HitRate != 0.25 {
		t.Fatalf("sess-a 命中率应 0.25: %v", out.BySession[0].HitRate)
	}
	if out.BySession[1].HitRate == nil || *out.BySession[1].HitRate != 0.1 {
		t.Fatalf("sess-b 命中率应 0.1: %v", out.BySession[1].HitRate)
	}
}

func TestCacheCmd_AggregateTable(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, cacheFixture())
	var buf bytes.Buffer
	if err := runCache(&buf, queryOpts{dataDir: dir, days: 1}, cliNow); err != nil {
		t.Fatalf("runCache: %v", err)
	}
	for _, want := range []string{"命中率", "计命中率", "按会话", "sess-a", "sess-b"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("表格缺 %q:\n%s", want, buf.String())
		}
	}
}

// timelineJSON / turnJSON / diffJSON 是逐轮输出的镜像。
type timelineJSON struct {
	Since   string     `json:"since"`
	Until   string     `json:"until"`
	Session string     `json:"session"`
	Turns   []turnJSON `json:"turns"`
	HitRate *float64   `json:"hit_rate"`
}

type turnJSON struct {
	ID                 int64    `json:"id"`
	Time               string   `json:"time"`
	Status             int64    `json:"status"`
	Model              string   `json:"model"`
	InputTokens        int64    `json:"input_tokens"`
	OutputTokens       int64    `json:"output_tokens"`
	CacheReadTokens    int64    `json:"cache_read_tokens"`
	CacheWrite5mTokens int64    `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64    `json:"cache_write_1h_tokens"`
	SystemTotal        int      `json:"system_total"`
	ToolsTotal         int      `json:"tools_total"`
	MessageTotal       int      `json:"message_total"`
	Diff               diffJSON `json:"diff"`
}

type diffJSON struct {
	System         string `json:"system"`
	Tools          string `json:"tools"`
	Messages       string `json:"messages"`
	TailUnverified bool   `json:"tail_unverified"`
}

func timelineFixture() []telemetry.Event {
	s1 := []string{"sys1"}
	t2 := []string{"tool-a"}
	m2 := []string{"m1", "m2"}
	m3 := []string{"m1", "m2", "m3"}
	m2changed := []string{"m1", "m2-edited", "m3"}
	return []telemetry.Event{
		cliTurnEv(1, "sess-a", cliNow.Add(-3*time.Hour), 200, 500, 10, 0, 500, 0, s1, t2, m2),
		cliTurnEv(2, "sess-a", cliNow.Add(-2*time.Hour), 200, 500, 10, 500, 0, 0, s1, t2, m3),
		cliTurnEv(3, "sess-a", cliNow.Add(-1*time.Hour), 500, 0, 0, 0, 0, 0, s1, t2, m2changed), // 失败：无 usage
	}
}

func runTimelineJSON(t *testing.T, dir, session string) timelineJSON {
	t.Helper()
	var buf bytes.Buffer
	opts := queryOpts{dataDir: dir, days: 1, jsonOut: true, session: session}
	if err := runCache(&buf, opts, cliNow); err != nil {
		t.Fatalf("runCache --session: %v", err)
	}
	var out timelineJSON
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("解析逐轮 JSON: %v\n原始输出: %s", err, buf.String())
	}
	return out
}

func TestCacheCmd_SessionTimelineJSON(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, timelineFixture())
	out := runTimelineJSON(t, dir, "sess-a")
	if out.Since == "" || out.Until == "" {
		t.Fatalf("逐轮 JSON 顶层应有小写 since/until 键")
	}
	if out.Session != "sess-a" || len(out.Turns) != 3 {
		t.Fatalf("会话/轮数不符: session=%s turns=%d", out.Session, len(out.Turns))
	}
	// 首轮：无前轮，判定全为「未知」（空串）
	if out.Turns[0].Diff.System != "" || out.Turns[0].Diff.Messages != "" {
		t.Fatalf("首轮判定应为空: %+v", out.Turns[0].Diff)
	}
	if out.Turns[1].Diff.System != "unchanged" || out.Turns[1].Diff.Tools != "unchanged" ||
		out.Turns[1].Diff.Messages != "append_only" || out.Turns[1].Diff.TailUnverified {
		t.Fatalf("第 2 轮判定不符: %+v", out.Turns[1].Diff)
	}
	if out.Turns[2].Diff.Messages != "prefix_changed" || out.Turns[2].Status != 500 {
		t.Fatalf("第 3 轮判定/状态不符: %+v", out.Turns[2])
	}
	if out.Turns[1].MessageTotal != 3 || out.Turns[1].SystemTotal != 1 || out.Turns[1].CacheReadTokens != 500 {
		t.Fatalf("第 2 轮字段不符: %+v", out.Turns[1])
	}
	// 会话命中率：t1+t2 有 usage，500 / (1000+1000) = 0.25；失败行不计
	if out.HitRate == nil || *out.HitRate != 0.25 {
		t.Fatalf("会话命中率 = %v, want 0.25", out.HitRate)
	}
}

func TestCacheCmd_SessionTable(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, timelineFixture())
	var buf bytes.Buffer
	opts := queryOpts{dataDir: dir, days: 1, session: "sess-a"}
	if err := runCache(&buf, opts, cliNow); err != nil {
		t.Fatalf("runCache --session: %v", err)
	}
	for _, want := range []string{"首轮", "仅追加", "前缀变化", "命中率"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("逐轮表格缺 %q:\n%s", want, buf.String())
		}
	}
}

func TestCacheCmd_SessionNotFound(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, timelineFixture())
	var buf bytes.Buffer
	opts := queryOpts{dataDir: dir, days: 1, session: "nope"}
	err := runCache(&buf, opts, cliNow)
	if err == nil {
		t.Fatalf("不存在的会话应非零退出")
	}
	if !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("错误应含「不存在」: %v", err)
	}
}

func TestCacheCmd_EmptyWindowJSON(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, nil) // 空库
	out := runCacheJSON(t, queryOpts{dataDir: dir, days: 1, jsonOut: true})
	if out.Requests != 0 || out.UsageRequests != 0 || out.HitRate != nil {
		t.Fatalf("空窗应 requests=0 且 hit_rate=null: %+v", out)
	}
	if out.BySession == nil || len(out.BySession) != 0 {
		t.Fatalf("空窗按会话应为空切片: %+v", out.BySession)
	}
}

func TestCacheCmd_DataDirRequired(t *testing.T) {
	var out bytes.Buffer
	if err := execSub(t, newCacheCmd(), &out); err == nil {
		t.Fatal("--data-dir 必填：缺省应报错")
	}
}

func TestCacheFlags(t *testing.T) {
	cmd := newCacheCmd()
	if cmd.Flags().Lookup("data-dir") == nil {
		t.Fatalf("--data-dir 未注册")
	}
	for _, name := range []string{"days", "json", "session"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Fatalf("--%s 未注册", name)
		}
	}
	if def := cmd.Flags().Lookup("days").DefValue; def != "1" {
		t.Fatalf("--days 默认 = %q, want 1", def)
	}
}
