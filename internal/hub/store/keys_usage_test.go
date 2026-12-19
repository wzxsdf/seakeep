package store

// T2.4a 的落库测试：§8.2 关联键 + 真实 usage 入 requests（迁移 v2 的 7 个新列）、
// tool_uses 表与回链（同批 / 跨批两种时序）、保留期清理连带子表、读侧投影、生产清单
// 的 v1 → v2 升级。同步一律「轮询 + 截止时间」（手册 §6.3），禁 sleep 后断言。

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// keyedEv 是带全量关联键、真实 usage 与一条 tool_use 的事件（值由 tag 推导，便于逐列断言）。
func keyedEv(reqID uint64, tag string) telemetry.Event {
	return telemetry.Event{
		Kind: telemetry.KindRequestDone, Time: time.Now(), ReqID: reqID,
		Method: "POST", Path: "/v1/messages", Model: "glm-5.3", Stream: true, Status: 200,
		// §8.2 六键 + T1.7 白名单里的三个 Agent 头
		UpstreamRequestID: "req_up_" + tag,
		ClientRequestID:   "creq_" + tag,
		SessionID:         "sess_" + tag,
		SessionSource:     telemetry.SessionSourceHeader,
		AgentID:           "agent_" + tag,
		ParentAgentID:     "parent_" + tag,
		PromptID:          "prompt_" + tag,
		RequestClass:      "class_" + tag,
		Traceparent:       "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		// 真实 usage 五项
		InputTokens: 18850, OutputTokens: 32, CacheReadTokens: 64, CacheWrite5mTokens: 3, CacheWrite1hTokens: 1,
		ToolUses: []telemetry.ToolUse{{Index: 0, ToolUseID: "toolu_" + tag, ToolName: "Read"}},
	}
}

// resultEv 是携带 tool_result 的后续请求（不产出 tool_use）。
func resultEv(reqID uint64, toolUseIDs ...string) telemetry.Event {
	e := keyedEv(reqID, "r")
	e.ToolUses = nil
	e.ToolResultIDs = toolUseIDs
	return e
}

// newColumns 是迁移 v2 给 requests 加的列（顺序即断言顺序）。
var newColumns = []string{
	"upstream_request_id", "session_id", "session_source", "agent_id", "parent_agent_id",
	"prompt_id", "request_class", "client_request_id", "traceparent",
	"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_5m_tokens", "cache_write_1h_tokens",
}

// scanRow 读一行（列名即契约——断言面不依赖表列的物理顺序），值按 cols 顺序返回。
func scanRow(t *testing.T, db *sql.DB, table string, where string, arg any, cols ...string) []any {
	t.Helper()
	ptrs := make([]any, len(cols))
	for i := range ptrs {
		ptrs[i] = new(any)
	}
	q := `SELECT ` + strings.Join(cols, ", ") + ` FROM ` + table + ` WHERE ` + where
	if err := db.QueryRow(q, arg).Scan(ptrs...); err != nil {
		t.Fatalf("读 %s（%s）: %v", table, where, err)
	}
	out := make([]any, len(cols))
	for i, p := range ptrs {
		out[i] = *p.(*any)
	}
	return out
}

// asStr / asInt 把驱动返回值规范成可比较形式（TEXT → string，INTEGER → int64）。
func asStr(v any) string {
	s, _ := v.(string)
	return s
}

func asInt(v any) int64 {
	n, _ := v.(int64)
	return n
}

// toolUseRow 是 tool_uses 表一行的断言视图。
type toolUseRow struct {
	requestID       int64 // 产出该 tool_use 的 requests.id
	blockIndex      int64
	toolUseID       string
	toolName        string
	resultRequestID int64 // 首个携带对应 tool_result 的请求；0 = 尚未见
}

func toolUseRows(t *testing.T, db *sql.DB, where string, args ...any) []toolUseRow {
	t.Helper()
	rows, err := db.Query(`SELECT request_id, block_index, tool_use_id, tool_name, result_request_id
		FROM tool_uses WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		t.Fatalf("tool_uses SELECT: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []toolUseRow
	for rows.Next() {
		var r toolUseRow
		if err := rows.Scan(&r.requestID, &r.blockIndex, &r.toolUseID, &r.toolName, &r.resultRequestID); err != nil {
			t.Fatalf("tool_uses 扫描: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("tool_uses 遍历: %v", err)
	}
	return out
}

// TestStore_WritesKeysAndUsage（验收 1/2 的落库面）：全键事件逐列相等；
// 无键事件的新列取默认值（空串 / 0）。
func TestStore_WritesKeysAndUsage(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) { c.BatchSize = 1; c.FlushInterval = time.Hour })
	db := openDB(t, dir)
	st.Handle(keyedEv(1, "a"))
	st.Handle(ev(2)) // 既有样本：无键、无 usage
	if !waitUntil(func() bool { return rowCount(t, db) == 2 }) {
		t.Fatalf("两行未落盘")
	}

	want := []any{
		"req_up_a", "sess_a", "header", "agent_a", "parent_a",
		"prompt_a", "class_a", "creq_a", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		int64(18850), int64(32), int64(64), int64(3), int64(1),
	}
	got := scanRow(t, db, "requests", "req_id = ?", int64(1), newColumns...)
	for i, c := range newColumns {
		if got[i] != want[i] {
			t.Errorf("列 %s = %#v, want %#v", c, got[i], want[i])
		}
	}
	got2 := scanRow(t, db, "requests", "req_id = ?", int64(2), newColumns...)
	for i, c := range newColumns {
		var zero any // TEXT 列默认 ''，INTEGER 列默认 0
		if i < 9 {
			zero = ""
		} else {
			zero = int64(0)
		}
		if got2[i] != zero {
			t.Errorf("无键事件列 %s = %#v, want 默认值 %#v", c, got2[i], zero)
		}
	}
}

// TestStore_ToolUse_SameBatchLink（验收 3，时序一）：产出 tool_use 的请求与携带
// tool_result 的请求落在同一批——同事务内逐行插入取 rowid，再写子表与回链。
func TestStore_ToolUse_SameBatchLink(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) { c.BatchSize = 2; c.FlushInterval = time.Hour })
	db := openDB(t, dir)
	st.Handle(keyedEv(1, "a"))
	st.Handle(resultEv(2, "toolu_a"))
	if !waitUntil(func() bool { return rowCount(t, db) == 2 }) {
		t.Fatalf("两行未落盘")
	}
	rows := toolUseRows(t, db, "1=1")
	want := []toolUseRow{{requestID: 1, blockIndex: 0, toolUseID: "toolu_a", toolName: "Read", resultRequestID: 2}}
	if len(rows) != 1 || rows[0] != want[0] {
		t.Fatalf("tool_uses 行不符:\n got %+v\nwant %+v", rows, want)
	}
}

// TestStore_ToolUse_CrossBatchLink（验收 3，时序二）：tool_use 先落盘（回链为 0），
// 后续批次里的 tool_result 请求把回链补上。
func TestStore_ToolUse_CrossBatchLink(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) { c.BatchSize = 1; c.FlushInterval = time.Hour })
	db := openDB(t, dir)
	st.Handle(keyedEv(1, "a"))
	if !waitUntil(func() bool { return len(toolUseRows(t, db, "tool_use_id = ?", "toolu_a")) == 1 }) {
		t.Fatalf("tool_use 行未落盘")
	}
	if rows := toolUseRows(t, db, "tool_use_id = ?", "toolu_a"); rows[0].resultRequestID != 0 {
		t.Fatalf("tool_result 尚未出现时回链应为 0: %+v", rows[0])
	}
	st.Handle(resultEv(2, "toolu_a"))
	if !waitUntil(func() bool {
		return toolUseRows(t, db, "tool_use_id = ?", "toolu_a")[0].resultRequestID == 2
	}) {
		t.Fatalf("跨批回链未补上: %+v", toolUseRows(t, db, "1=1"))
	}
}

// TestStore_ToolUse_UnknownResultAndFirstWins：库里没有产出方的 tool_result 不建行、
// 不报错；同一 tool_use_id 被多个请求携带时回链取**首个**。
func TestStore_ToolUse_UnknownResultAndFirstWins(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) { c.BatchSize = 1; c.FlushInterval = time.Hour })
	db := openDB(t, dir)
	st.Handle(keyedEv(1, "a"))
	st.Handle(resultEv(2, "toolu_a", "toolu_unknown"))
	st.Handle(resultEv(3, "toolu_a"))
	if !waitUntil(func() bool { return rowCount(t, db) == 3 }) {
		t.Fatalf("三行未落盘")
	}
	rows := toolUseRows(t, db, "1=1")
	if len(rows) != 1 {
		t.Fatalf("未知 tool_use_id 不得建行: %+v", rows)
	}
	if rows[0].resultRequestID != 2 {
		t.Fatalf("回链应取首个携带者 2: %+v", rows[0])
	}
	if st.Dropped() != 0 {
		t.Fatalf("正常路径不应丢弃: Dropped=%d", st.Dropped())
	}
}

// TestStore_RetentionCascadesToolUses：保留期清理连带子表——过期请求及其 tool_uses
// 行在同一事务删除，未过期的不受影响。
func TestStore_RetentionCascadesToolUses(t *testing.T) {
	old := time.Unix(1700000000, 0)
	now := old.Add(15 * 24 * time.Hour)
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) {
		c.Now = func() time.Time { return now }
		c.Retention = 14 * 24 * time.Hour
		c.BatchSize = 1
		c.FlushInterval = time.Hour
	})
	db := openDB(t, dir)
	eOld, eNew := keyedEv(1, "old"), keyedEv(2, "new")
	eOld.Time, eNew.Time = old, now
	st.Handle(eOld)
	st.Handle(eNew)
	if !waitUntil(func() bool { return rowCount(t, db) == 2 }) {
		t.Fatalf("两行未落盘")
	}
	st.mu.Lock()
	cut := st.cfg.Now().Add(-st.cfg.Retention).UnixNano()
	st.mu.Unlock()
	if _, err := st.cleanup(cut); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if got := rowCount(t, db); got != 1 {
		t.Fatalf("清理后 requests 应剩 1，实际 %d", got)
	}
	rows := toolUseRows(t, db, "1=1")
	if len(rows) != 1 || rows[0].toolUseID != "toolu_new" {
		t.Fatalf("过期请求的 tool_uses 行应连带删除、新行的保留: %+v", rows)
	}
}

// TestQueryToolUsesByRequest：读侧——产出侧（request_id）与消费侧（result_request_id）
// 都能查到；无关联的 id 得空切片。
func TestQueryToolUsesByRequest(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) { c.BatchSize = 2; c.FlushInterval = time.Hour })
	st.Handle(keyedEv(1, "a"))
	st.Handle(resultEv(2, "toolu_a"))
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	db := openDB(t, dir)

	produced, err := QueryToolUsesByRequest(db, 1)
	if err != nil || len(produced) != 1 || produced[0].ToolUseID != "toolu_a" ||
		produced[0].RequestID != 1 || produced[0].ResultRequestID != 2 || produced[0].ToolName != "Read" {
		t.Fatalf("产出侧查询不符: %+v err=%v", produced, err)
	}
	consumed, err := QueryToolUsesByRequest(db, 2)
	if err != nil || len(consumed) != 1 || consumed[0].RequestID != 1 || consumed[0].ResultRequestID != 2 {
		t.Fatalf("消费侧查询不符: %+v err=%v", consumed, err)
	}
	none, err := QueryToolUsesByRequest(db, 999)
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("无关联 id 应得空切片（非 nil）: %#v err=%v", none, err)
	}
}

// TestQueryByID_KeysAndUsage：RequestRow 投影带上 7 个既有键列 + v2 的 7 个新列。
func TestQueryByID_KeysAndUsage(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) { c.BatchSize = 1; c.FlushInterval = time.Hour })
	st.Handle(keyedEv(1, "a"))
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	db := openDB(t, dir)
	r, err := QueryByID(db, 1)
	if err != nil {
		t.Fatalf("QueryByID: %v", err)
	}
	if r.UpstreamRequestID != "req_up_a" || r.SessionID != "sess_a" || r.SessionSource != "header" ||
		r.AgentID != "agent_a" || r.ParentAgentID != "parent_a" || r.PromptID != "prompt_a" ||
		r.RequestClass != "class_a" || r.ClientRequestID != "creq_a" ||
		r.Traceparent != "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01" {
		t.Fatalf("关联键投影不符: %+v", r)
	}
	if r.InputTokens != 18850 || r.OutputTokens != 32 || r.CacheReadTokens != 64 ||
		r.CacheWrite5mTokens != 3 || r.CacheWrite1hTokens != 1 {
		t.Fatalf("usage 投影不符: %+v", r)
	}
}

// TestMigrate_UpgradeV1ToV2WithProduction（验收 4）：带数据的 v1 库用**生产清单**升级
// ——旧行可读、新列取默认值、tool_uses 可用、重复执行幂等。
func TestMigrate_UpgradeV1ToV2WithProduction(t *testing.T) {
	dir := t.TempDir()
	v1 := productionMigrations()[0] // 清单首项永远是 v1（已发布版本不改写）

	db := openRaw(t, dir)
	if _, err := migrate(db, []migration{v1}); err != nil {
		t.Fatalf("建 v1: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO requests (req_id, ts, model, session_id) VALUES (7, 7, 'glm-5.3', 'sess_v1')`); err != nil {
		t.Fatalf("v1 插入: %v", err)
	}
	_ = db.Close()

	db2, err := sql.Open("sqlite", filepath.Join(dir, "seakeep.db"))
	if err != nil {
		t.Fatalf("重开: %v", err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	want := productionMigrations()[len(productionMigrations())-1].id
	if got, err := migrate(db2, productionMigrations()); err != nil || got != want {
		t.Fatalf("生产清单升级: v=%d err=%v, want v=%d", got, err, want)
	}
	// 旧行可读；v2 新列取默认值；v1 已有的键列值保留
	var model, sessionID, upstreamID, sessionSource string
	var inputTokens int64
	if err := db2.QueryRow(`SELECT model, session_id, upstream_request_id, session_source, input_tokens
		FROM requests WHERE req_id = 7`).Scan(&model, &sessionID, &upstreamID, &sessionSource, &inputTokens); err != nil {
		t.Fatalf("升级后旧数据不可读: %v", err)
	}
	if model != "glm-5.3" || sessionID != "sess_v1" || upstreamID != "" || sessionSource != "" || inputTokens != 0 {
		t.Fatalf("旧行/新列默认值不符: model=%q session_id=%q upstream=%q source=%q tokens=%d",
			model, sessionID, upstreamID, sessionSource, inputTokens)
	}
	if _, err := db2.Exec(`INSERT INTO tool_uses (request_id, block_index, tool_use_id, tool_name) VALUES (1, 0, 'toolu_1', 'Read')`); err != nil {
		t.Fatalf("升级后 tool_uses 不可用: %v", err)
	}
	// 幂等：再跑同一清单不报错、版本不前进
	if got, err := migrate(db2, productionMigrations()); err != nil || got != want {
		t.Fatalf("重复升级: v=%d err=%v, want v=%d", got, err, want)
	}
}

// TestInsertColumnsContract：列数契约——insertColumns / colsPerRow / eventArg 三处
// 一体，任何一处漏改都会让占位符与参数个数对不上（整批 INSERT 必败、静默计丢弃）。
// 这里直接钉住长度关系，并把全量事件逐列取值一遍（不 panic、不出 nil）。
func TestInsertColumnsContract(t *testing.T) {
	if len(insertColumns) != colsPerRow {
		t.Fatalf("len(insertColumns) = %d, colsPerRow = %d（两处必须同步）", len(insertColumns), colsPerRow)
	}
	e := keyedEv(1, "a")
	for c := 0; c < colsPerRow; c++ {
		if eventArg(&e, c) == nil {
			t.Errorf("列 %d（%s）取值为 nil——列映射漏了一项", c, insertColumns[c])
		}
	}
	// 写入语句的占位符个数与列数一致
	if got := strings.Count(insertStatement(), "?"); got != colsPerRow {
		t.Fatalf("写入语句占位符 %d 个, want %d", got, colsPerRow)
	}
}

// TestExplain_ToolUsesPlans：tool_uses 两条查询的走线断言（引用同源常量——
// 查询改写而索引没跟上时这里立刻红；TestExplain_Plans 同款手法）。
func TestExplain_ToolUsesPlans(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, usageFixture())
	db := mustOpenReadOnly(t, dir)
	for _, tc := range []struct{ name, query, want string }{
		{"产出侧走request索引", sqlToolUsesProduced, "idx_tool_uses_block"},
		{"消费侧走result索引", sqlToolUsesConsumed, "idx_tool_uses_result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := explainPlan(t, db, tc.query, 1)
			if !strings.Contains(plan, tc.want) {
				t.Fatalf("走线断言失败：plan 不含 %q\nplan:\n%s", tc.want, plan)
			}
		})
	}
}
