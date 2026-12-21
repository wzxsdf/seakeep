package store

// T2.5a 红阶段：会话逐轮查询（idx_requests_session 钉死走线）、缓存命中率聚合
//（口径：只统计拿到上游 usage 的请求；分母 = 未缓存输入 + 缓存读 + 两类缓存写）、
// v3 迁移的三列分层哈希。固定时钟 + 固定窗口（queries_test 同款手法）。

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// turnEv 构造带分层哈希的事件（会话逐轮测试用）。
func turnEv(reqID uint64, session string, ts time.Time, status int, in, out, cr, cw5, cw1 int64,
	sys []string, sysTotal int, tools []string, toolsTotal int, msgs []string, msgTotal int) telemetry.Event {
	return telemetry.Event{
		Kind: telemetry.KindRequestDone, Time: ts, ReqID: reqID,
		Method: "POST", Path: "/v1/messages", Model: "glm-5.3", Status: status,
		SessionID:   session,
		InputTokens: in, OutputTokens: out, CacheReadTokens: cr, CacheWrite5mTokens: cw5, CacheWrite1hTokens: cw1,
		SystemHashes: sys, SystemTotal: sysTotal,
		ToolsHashes: tools, ToolsTotal: toolsTotal,
		MessageHashes: msgs, MessageTotal: msgTotal,
	}
}

func TestQuerySessionTurns_OrderAndFilter(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, []telemetry.Event{
		turnEv(1, "sess-a", qDay(0, 9, 0), 200, 100, 10, 400, 100, 0,
			[]string{"s1"}, 1, []string{"t1", "t2"}, 2, []string{"m1", "m2"}, 2),
		turnEv(2, "sess-b", qDay(0, 9, 30), 200, 50, 5, 0, 0, 0,
			[]string{"s1"}, 1, nil, 0, []string{"m1", "m2", "m3"}, 3),
		turnEv(3, "sess-a", qDay(0, 10, 0), 200, 200, 20, 900, 0, 0,
			[]string{"s1"}, 1, []string{"t1", "t2"}, 2, []string{"m1", "m2", "m3", "m4"}, 4),
		turnEv(4, "sess-a", qDay(-1, 23, 0), 200, 999, 0, 0, 0, 0, // 昨天：窗外
			[]string{"s0"}, 1, nil, 0, []string{"m0"}, 1),
		qe(5, qDay(0, 11, 0), 0, 50), // 未达上游、无会话：不进任何会话的逐轮
	})
	db := mustOpenReadOnly(t, dir)

	turns, err := QuerySessionTurns(db, "sess-a", qDay(0, 0, 0), qDay(1, 0, 0))
	if err != nil {
		t.Fatalf("QuerySessionTurns: %v", err)
	}
	if len(turns) != 2 {
		t.Fatalf("sess-a 窗口内应 2 轮，实际 %d: %+v", len(turns), turns)
	}
	if turns[0].ID == turns[1].ID || turns[0].Time.After(turns[1].Time) {
		t.Fatalf("逐轮必须按 ts 升序: %+v", turns)
	}
	if turns[0].SystemHashes[0] != "s1" || turns[0].SystemTotal != 1 {
		t.Fatalf("第 1 轮 system 序列不符: %+v", turns[0])
	}
	if !reflect.DeepEqual(turns[0].ToolsHashes, []string{"t1", "t2"}) || turns[0].ToolsTotal != 2 {
		t.Fatalf("第 1 轮 tools 序列不符: %+v", turns[0])
	}
	if !reflect.DeepEqual(turns[1].MessageHashes, []string{"m1", "m2", "m3", "m4"}) || turns[1].MessageTotal != 4 {
		t.Fatalf("第 2 轮 messages 序列不符: %+v", turns[1])
	}
	if turns[1].CacheReadTokens != 900 || turns[1].InputTokens != 200 {
		t.Fatalf("第 2 轮 usage 不符: %+v", turns[1])
	}

	// 不存在的会话：空切片（非 nil）
	empty, err := QuerySessionTurns(db, "nope", qDay(0, 0, 0), qDay(1, 0, 0))
	if err != nil {
		t.Fatalf("QuerySessionTurns 不存在会话: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("不存在会话应返回空切片: %+v", empty)
	}
}

func TestExplain_SessionTurnsPlan(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, usageFixture())
	db := mustOpenReadOnly(t, dir)

	// 防漂移牙齿（T2.5a 审查 nit-1 写实，注释随 T2.5b §8.3 披露）：本断言钉的是
	// 「查询与 idx_requests_session 的显式绑定」——去掉 INDEXED BY 时优化器在此
	// 数据分布下也会自然选同一索引（断言不红）；真正会响的机制是「索引被删 →
	// INDEXED BY 引用报错、查询响亮失败」。T2.3 failures 那条的牙齿才是
	// 「优化器漂移先红」——两处机制不同，都有效。
	plan := explainPlan(t, db, sqlSessionTurns, "sess-a", 1, 2)
	if !strings.Contains(plan, "idx_requests_session") {
		t.Fatalf("逐轮查询未走 idx_requests_session\nplan:\n%s\nquery:\n%s", plan, sqlSessionTurns)
	}
}

func TestQueryCacheSummary(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, []telemetry.Event{
		// sess-a：t1 全写缓存、t2 命中——两行都有 usage，计入命中率
		turnEv(1, "sess-a", qDay(0, 9, 0), 200, 500, 10, 0, 500, 0,
			[]string{"s1"}, 1, nil, 0, []string{"m1", "m2"}, 2),
		turnEv(2, "sess-a", qDay(0, 10, 0), 200, 500, 10, 500, 0, 0,
			[]string{"s1"}, 1, nil, 0, []string{"m1", "m2", "m3"}, 3),
		// sess-b：单轮命中
		turnEv(3, "sess-b", qDay(0, 11, 0), 200, 800, 5, 200, 0, 0,
			nil, 0, nil, 0, []string{"m1"}, 1),
		// 无会话的成功行：进聚合、不进按会话
		turnEv(4, "", qDay(0, 12, 0), 200, 100, 1, 0, 0, 0, nil, 0, nil, 0, nil, 0),
		qe(5, qDay(0, 13, 0), 0, 50),                              // 未达上游：无 usage——计入请求数、不入命中率
		usageEv(6, "glm-5.3", qDay(-1, 10, 0), 999, 999, 0, 0, 0), // 昨天：窗外
	})
	db := mustOpenReadOnly(t, dir)

	cs, err := QueryCacheSummary(db, qDay(0, 0, 0), qDay(1, 0, 0))
	if err != nil {
		t.Fatalf("QueryCacheSummary: %v", err)
	}
	if cs.Requests != 5 {
		t.Fatalf("窗口请求数 = %d, want 5", cs.Requests)
	}
	if cs.UsageRequests != 4 {
		t.Fatalf("计命中率请求数 = %d, want 4（失败行无 usage，不入）", cs.UsageRequests)
	}
	// 口径分母/分子只统计有 usage 的行：输入 500+500+800+100=1900、缓存读 500+200=700、写5m 500
	if cs.InputTokens != 1900 || cs.CacheReadTokens != 700 || cs.CacheWrite5mTokens != 500 || cs.CacheWrite1hTokens != 0 {
		t.Fatalf("合计口径不符: %+v", cs)
	}
	want := []CacheBySession{
		{SessionID: "sess-a", Requests: 2, UsageRequests: 2, InputTokens: 1000, CacheReadTokens: 500, CacheWrite5mTokens: 500},
		{SessionID: "sess-b", Requests: 1, UsageRequests: 1, InputTokens: 800, CacheReadTokens: 200},
	}
	if !reflect.DeepEqual(cs.BySession, want) {
		t.Fatalf("按会话拆分不符:\n got %+v\nwant %+v", cs.BySession, want)
	}

	// 空窗：空切片、全零
	empty, err := QueryCacheSummary(db, qDay(2, 0, 0), qDay(3, 0, 0))
	if err != nil {
		t.Fatalf("QueryCacheSummary 空窗: %v", err)
	}
	if empty.BySession == nil || len(empty.BySession) != 0 || empty.Requests != 0 {
		t.Fatalf("空窗应为空拆分: %+v", empty)
	}
}

func TestExplain_CacheSummaryPlans(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, usageFixture())
	db := mustOpenReadOnly(t, dir)

	for name, query := range map[string]string{"聚合": sqlCacheAgg, "按会话": sqlCacheBySession} {
		plan := explainPlan(t, db, query, 1, 2)
		if !strings.Contains(plan, "idx_requests_ts") {
			t.Fatalf("%s 查询未走 idx_requests_ts\nplan:\n%s\nquery:\n%s", name, plan, query)
		}
	}
}

func TestMigrate_V3LayerColumns(t *testing.T) {
	db := openRaw(t, t.TempDir())
	if _, err := migrate(db, productionMigrations()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// v3 三列 + 三个 total：写入可用、默认值如实
	if _, err := db.Exec(`INSERT INTO requests (req_id, ts, system_hashes, system_total, message_hashes, message_total)
		VALUES (1, 1, '["aaaaaaaaaaaaaaaa","bbbbbbbbbbbbbbbb"]', 2, '["cccccccccccccccc"]', 1)`); err != nil {
		t.Fatalf("v3 列写入失败: %v", err)
	}
	var sys, msg string
	var sysTotal, msgTotal, defTotal int
	var defHashes string
	if err := db.QueryRow(`SELECT system_hashes, system_total, message_hashes, message_total FROM requests WHERE req_id = 1`).
		Scan(&sys, &sysTotal, &msg, &msgTotal); err != nil {
		t.Fatalf("读回 v3 列: %v", err)
	}
	if sys != `["aaaaaaaaaaaaaaaa","bbbbbbbbbbbbbbbb"]` || sysTotal != 2 || msg != `["cccccccccccccccc"]` || msgTotal != 1 {
		t.Fatalf("v3 列值不符: sys=%s sysTotal=%d msg=%s msgTotal=%d", sys, sysTotal, msg, msgTotal)
	}
	// 不写哈希的行：默认 '[]' / 0
	if _, err := db.Exec(`INSERT INTO requests (req_id, ts) VALUES (2, 2)`); err != nil {
		t.Fatalf("无哈希写入失败: %v", err)
	}
	if err := db.QueryRow(`SELECT system_hashes, system_total, tools_total FROM requests WHERE req_id = 2`).
		Scan(&defHashes, &defTotal, &msgTotal); err != nil {
		t.Fatalf("读默认值: %v", err)
	}
	if defHashes != "[]" || defTotal != 0 {
		t.Fatalf("默认值应为 '[]' / 0: %q %d", defHashes, defTotal)
	}
}
