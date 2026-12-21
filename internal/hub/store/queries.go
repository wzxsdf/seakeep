package store

// 读侧查询（T2.3）：查询命令独立打开库文件的只读连接——WAL 允许 serve 写入时
// 并发读（store/doc.go 交接口径；PR #18 冒烟已实证「写者存活 + 读连接并存」），
// serve 不必停。查询 SQL 全部是具名常量，EXPLAIN 走线断言引用同一常量
//（queries_test.go TestExplain_Plans）——查询改写而索引没跟上时测试立刻红。
//
// 失败判定口径集中一处（failureCond）：status >= 400，或 status = 0（未达上游——
// 连接失败、超时等网关侧错误）。usage 聚合与 failures 列表共用。

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// dbName 是数据库文件名（写侧 store.go 与读侧 OpenReadOnly 共用——文件名只写一处）。
const dbName = "seakeep.db"

// failureCond 是失败判定口径（唯一出处）。
const failureCond = "(status >= 400 OR status = 0)"

// sqlUsageAgg 聚合一个时间窗的请求数/失败数/tokens/截断数（COALESCE 兜空窗 SUM=NULL）。
const sqlUsageAgg = `SELECT COUNT(*),
	COALESCE(SUM(CASE WHEN ` + failureCond + ` THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(est_input_tokens), 0),
	COALESCE(SUM(truncated), 0)
	FROM requests WHERE ts >= ? AND ts < ?`

// sqlUsageDurations 拉回窗口内时延列（分位数无 SQL 原生支持，内存排序——见 percentile）。
const sqlUsageDurations = `SELECT duration_ms FROM requests WHERE ts >= ? AND ts < ?`

// sqlUsageByModel 按模型汇总窗口内的请求数与真实 usage（T2.4b）。范围扫描走 ts 索引；
// ts 索引不提供模型序，分组用临时 B 树——个人流量规模可接受（sqlFailures 同款的取舍）。
// 走线由 TestExplain_UsageByModelPlan 钉死。输出按模型名升序，表格形态因此确定。
const sqlUsageByModel = `SELECT model, COUNT(*),
	COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0), COALESCE(SUM(cache_read_tokens), 0),
	COALESCE(SUM(cache_write_5m_tokens), 0), COALESCE(SUM(cache_write_1h_tokens), 0)
	FROM requests WHERE ts >= ? AND ts < ? GROUP BY model ORDER BY model`

// rowColumns 是行查询的列投影（顺序 = scanRequestRow 的扫描顺序；无内容列——
// ADR-0009，表里结构上不存在）。v1 的 18 个事实列 + 7 个 §8.2 关联键列 +
// v2 的 upstream_request_id / session_source / 真实 usage 五项。
const rowColumns = `id, req_id, ts, method, path, query, model, stream, status,
	req_bytes, resp_bytes, resp_content_type, est_input_tokens, events, parse_errs,
	truncated, duration_ms, first_byte_ns, err,
	session_id, agent_id, parent_agent_id, prompt_id, request_class, client_request_id, traceparent,
	upstream_request_id, session_source, input_tokens, output_tokens, cache_read_tokens,
	cache_write_5m_tokens, cache_write_1h_tokens`

// sqlRecent 按时间倒序的最近记录（ts DESC 走 idx_requests_ts 回向扫描，探针实证）。
const sqlRecent = `SELECT ` + rowColumns + ` FROM requests ORDER BY ts DESC LIMIT ?`

// sqlFailures 显式 INDEXED BY 钉走 idx_requests_status：优化器自由选择时倾向
// ts 索引（ORDER BY+LIMIT 的代价模型，探针实证），但失败行在全部行里占比小，
// status 索引才是语义上的访问路径（v1.sql 建该索引的用途注释即此查询）；代价是
// ORDER BY 需临时 B 树排序——个人流量规模可接受。走线由 TestExplain_Plans 钉死。
const sqlFailures = `SELECT ` + rowColumns + ` FROM requests INDEXED BY idx_requests_status
	WHERE ` + failureCond + ` AND ts >= ? ORDER BY ts DESC LIMIT ?`

// sqlByID 按库内主键（rowid）取单行。
const sqlByID = `SELECT ` + rowColumns + ` FROM requests WHERE id = ?`

// OpenReadOnly 打开 dir 下库文件的只读连接（_pragma=query_only，写入会报错）。
// 库文件不存在时报清晰错误——只读打开缺失文件会被驱动静默建空库（modernc 行为，
// 任务包已知坑），所以必须先 os.Stat；错误里给出「serve 未以 --data-dir 启动过」的
// 处置提示。busy_timeout 给足读锁等待窗（serve 写入中的短暂锁让查询等而不是失败）。
func OpenReadOnly(dir string) (*sql.DB, error) {
	if dir == "" {
		return nil, errors.New("store: 数据目录为空（用 --data-dir 指定 serve 的数据目录）")
	}
	dbPath := filepath.Join(dir, dbName)
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("store: 库 %s 不存在——serve 未以 --data-dir %s 启动过？: %w", dbPath, dir, err)
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=query_only(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("store: 只读打开 %s: %w", dbPath, err)
	}
	return db, nil
}

// Usage 是一个时间窗的用量聚合（M2 出口问题第一半：「今天花了多少、有没有失败」）。
type Usage struct {
	Since          time.Time `json:"since"` // 窗口起点（含）；RFC3339 带宿主时区偏移
	Until          time.Time `json:"until"` // 窗口终点（不含）
	Requests       int64     `json:"requests"`
	Failures       int64     `json:"failures"`
	EstInputTokens int64     `json:"est_input_tokens"` // 请求侧估算；真实 usage 见下
	Truncated      int64     `json:"truncated"`
	DurationP50MS  int64     `json:"duration_p50_ms"`
	DurationP95MS  int64     `json:"duration_p95_ms"`
	DurationMaxMS  int64     `json:"duration_max_ms"`

	// 真实 usage（上游给的；T2.4b）：五类 token 的窗口合计与按模型拆分。合计由按模型行
	// 求和（两者必然一致）；没有 usage 的行（失败请求）只计入请求数。金额不在这里——
	// 库里只存 token，计价在查询时由调用方按价格表算（internal/pricing）。
	InputTokens        int64          `json:"input_tokens"`
	OutputTokens       int64          `json:"output_tokens"`
	CacheReadTokens    int64          `json:"cache_read_tokens"`
	CacheWrite5mTokens int64          `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64          `json:"cache_write_1h_tokens"`
	ByModel            []UsageByModel `json:"by_model"` // 模型名升序；空窗为 []
}

// UsageByModel 是一个模型在窗口内的请求数与真实 token 用量（Usage.ByModel 的一行）。
type UsageByModel struct {
	Model              string `json:"model"` // 取不到模型名的行归入空串
	Requests           int64  `json:"requests"`
	InputTokens        int64  `json:"input_tokens"`
	OutputTokens       int64  `json:"output_tokens"`
	CacheReadTokens    int64  `json:"cache_read_tokens"`
	CacheWrite5mTokens int64  `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64  `json:"cache_write_1h_tokens"`
}

// RequestRow 是 requests 表一行的读侧投影。ID 是库内主键（rowid，跨进程稳定的
// 唯一标识）；ReqID 是 serve 进程内序号、重启重来——引用历史记录用 ID。
type RequestRow struct {
	ID              int64         `json:"id"`
	ReqID           int64         `json:"req_id"`
	Time            time.Time     `json:"time"`
	Method          string        `json:"method"`
	Path            string        `json:"path"`
	Query           string        `json:"query"`
	Model           string        `json:"model"`
	Stream          bool          `json:"stream"`
	Status          int64         `json:"status"` // 0 = 未达上游
	ReqBytes        int64         `json:"req_bytes"`
	RespBytes       int64         `json:"resp_bytes"`
	RespContentType string        `json:"resp_content_type"`
	EstInputTokens  int64         `json:"est_input_tokens"`
	Events          int64         `json:"events"`
	ParseErrs       int64         `json:"parse_errs"`
	Truncated       bool          `json:"truncated"`
	DurationMS      int64         `json:"duration_ms"`
	FirstByte       time.Duration `json:"first_byte_ns"` // 纳秒（json 名与列名一致）；0 = 无响应体
	Err             string        `json:"err"`

	// 关联键（§8.2；T2.4a 起填值，取不到为空串）与上游给的真实 usage（取不到为 0——
	// 请求侧估算另在 EstInputTokens）。
	UpstreamRequestID  string `json:"upstream_request_id"`
	ClientRequestID    string `json:"client_request_id"`
	SessionID          string `json:"session_id"`
	SessionSource      string `json:"session_source"` // header / metadata_session_id / metadata_user_id / 空
	AgentID            string `json:"agent_id"`
	ParentAgentID      string `json:"parent_agent_id"`
	PromptID           string `json:"prompt_id"`
	RequestClass       string `json:"request_class"`
	Traceparent        string `json:"traceparent"`
	InputTokens        int64  `json:"input_tokens"`
	OutputTokens       int64  `json:"output_tokens"`
	CacheReadTokens    int64  `json:"cache_read_tokens"`
	CacheWrite5mTokens int64  `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64  `json:"cache_write_1h_tokens"`
}

// querier 是 *sql.DB 与 *sql.Tx 的公共查询面——多查询函数在事务内外用同一份代码。
type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// readTx 把多条查询包进一个事务：同一个读快照。serve 持续写入时，各条查询否则各取
// 各的快照，聚合与拆分会对不上（T2.3 nit-1 / T2.4a nit-2）。连接是 query_only 的，事务
// 只读；延迟 BEGIN 在第一条读语句上取快照，WAL 下不阻塞写者。
func readTx(db *sql.DB, fn func(q querier) error) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("store: 开读事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // Commit 之后是 no-op
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// QueryUsage 聚合 [since, until) 窗口并把窗口原样回填（JSON 里带时区偏移——
// 本地自然日口径的诚实标注）。聚合、按模型拆分、时延三条查询在同一个读快照里；
// 分位数从窗口全部时延行内存排序（无 SQL 原生支持）。
func QueryUsage(db *sql.DB, since, until time.Time) (Usage, error) {
	u := Usage{Since: since, Until: until}
	err := readTx(db, func(q querier) error {
		if err := q.QueryRow(sqlUsageAgg, since.UnixNano(), until.UnixNano()).
			Scan(&u.Requests, &u.Failures, &u.EstInputTokens, &u.Truncated); err != nil {
			return fmt.Errorf("store: usage 聚合: %w", err)
		}
		byModel, err := queryUsageByModel(q, since, until)
		if err != nil {
			return err
		}
		u.ByModel = byModel
		for _, m := range byModel {
			u.InputTokens += m.InputTokens
			u.OutputTokens += m.OutputTokens
			u.CacheReadTokens += m.CacheReadTokens
			u.CacheWrite5mTokens += m.CacheWrite5mTokens
			u.CacheWrite1hTokens += m.CacheWrite1hTokens
		}
		durs, err := queryDurations(q, since, until)
		if err != nil {
			return err
		}
		u.DurationP50MS = percentile(durs, 0.50)
		u.DurationP95MS = percentile(durs, 0.95)
		u.DurationMaxMS = percentile(durs, 1)
		return nil
	})
	if err != nil {
		return u, err
	}
	return u, nil
}

// queryUsageByModel 返回窗口内按模型的请求数与 token 汇总（模型名升序；非 nil——
// 空窗 JSON 输出 [] 而非 null）。
func queryUsageByModel(q querier, since, until time.Time) ([]UsageByModel, error) {
	rows, err := q.Query(sqlUsageByModel, since.UnixNano(), until.UnixNano())
	if err != nil {
		return nil, fmt.Errorf("store: usage 按模型: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]UsageByModel, 0, 4)
	for rows.Next() {
		var m UsageByModel
		if err := rows.Scan(&m.Model, &m.Requests, &m.InputTokens, &m.OutputTokens, &m.CacheReadTokens,
			&m.CacheWrite5mTokens, &m.CacheWrite1hTokens); err != nil {
			return nil, fmt.Errorf("store: usage 按模型扫描: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// queryDurations 返回窗口内全部时延（毫秒，升序）。
func queryDurations(q querier, since, until time.Time) ([]int64, error) {
	rows, err := q.Query(sqlUsageDurations, since.UnixNano(), until.UnixNano())
	if err != nil {
		return nil, fmt.Errorf("store: usage 时延: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var durs []int64
	for rows.Next() {
		var d int64
		if err := rows.Scan(&d); err != nil {
			return nil, fmt.Errorf("store: usage 时延扫描: %w", err)
		}
		durs = append(durs, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: usage 时延遍历: %w", err)
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	return durs, nil
}

// percentile 取排序后切片的分位数：sorted[int(p*(n-1))]（最近秩口径的确定性实现），
// 空集 0。个人流量行数有限，内存排序可行——百万行级再考虑 SQL 窗口函数（任务包
// 已知风险节的诚实局限）。
func percentile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(p*float64(len(sorted)-1))]
}

// rowScanner 统一 sql.Row 与 sql.Rows 的 Scan 面。
type rowScanner interface {
	Scan(dest ...any) error
}

// scanRequestRow 按列序扫一行（顺序 = rowColumns；stream/truncated 是 0/1 整数列，
// 显式转 bool，不依赖驱动的隐式转换）。
func scanRequestRow(rs rowScanner) (RequestRow, error) {
	var r RequestRow
	var ts, stream, truncated, firstByte int64
	if err := rs.Scan(&r.ID, &r.ReqID, &ts, &r.Method, &r.Path, &r.Query, &r.Model,
		&stream, &r.Status, &r.ReqBytes, &r.RespBytes, &r.RespContentType,
		&r.EstInputTokens, &r.Events, &r.ParseErrs, &truncated, &r.DurationMS,
		&firstByte, &r.Err,
		&r.SessionID, &r.AgentID, &r.ParentAgentID, &r.PromptID, &r.RequestClass,
		&r.ClientRequestID, &r.Traceparent,
		&r.UpstreamRequestID, &r.SessionSource, &r.InputTokens, &r.OutputTokens,
		&r.CacheReadTokens, &r.CacheWrite5mTokens, &r.CacheWrite1hTokens); err != nil {
		return r, err
	}
	r.Time = time.Unix(0, ts)
	r.Stream = stream != 0
	r.Truncated = truncated != 0
	r.FirstByte = time.Duration(firstByte)
	return r, nil
}

// QueryRecent 返回最近 limit 行（ts 倒序）。limit 必须为正。
func QueryRecent(db *sql.DB, limit int) ([]RequestRow, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: limit 必须为正数，实际 %d", limit)
	}
	rows, err := db.Query(sqlRecent, limit)
	if err != nil {
		return nil, fmt.Errorf("store: 最近记录: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]RequestRow, 0, limit) // 非空切片：空库 JSON 输出 [] 而非 null
	for rows.Next() {
		r, err := scanRequestRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: 最近记录扫描: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// QueryFailures 返回 since 起的失败行（口径见 failureCond；ts 倒序）。limit 必须为正。
func QueryFailures(db *sql.DB, since time.Time, limit int) ([]RequestRow, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: limit 必须为正数，实际 %d", limit)
	}
	rows, err := db.Query(sqlFailures, since.UnixNano(), limit)
	if err != nil {
		return nil, fmt.Errorf("store: 失败查询: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]RequestRow, 0, limit)
	for rows.Next() {
		r, err := scanRequestRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: 失败查询扫描: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// QueryByID 按库内主键取单行；未找到包 sql.ErrNoRows（调用方 errors.Is 判断）。
func QueryByID(db *sql.DB, id int64) (RequestRow, error) {
	r, err := scanRequestRow(db.QueryRow(sqlByID, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return r, fmt.Errorf("store: id %d: %w", id, err)
		}
		return r, fmt.Errorf("store: 按 id 查询 %d: %w", id, err)
	}
	return r, nil
}

// toolUseColumns 是 tool_uses 的列投影（顺序 = scanToolUseRow 的扫描顺序）。
const toolUseColumns = `request_id, block_index, tool_use_id, tool_name, result_request_id`

// sqlToolUsesProduced / sqlToolUsesConsumed 是 tool_use_id 的两侧查询：产出侧按
// request_id（idx_tool_uses_block 的前缀）、消费侧按 result_request_id
// （idx_tool_uses_result）。分成两条而不是一个 OR：各自都是确定性的单索引点查。
// 走线由 TestExplain_ToolUsesPlans 钉死（同源常量，防漂移）。
const (
	sqlToolUsesProduced = `SELECT ` + toolUseColumns + ` FROM tool_uses WHERE request_id = ? ORDER BY id`
	sqlToolUsesConsumed = `SELECT ` + toolUseColumns + ` FROM tool_uses WHERE result_request_id = ? ORDER BY id`
)

// sqlSessionTurns 取一个会话在窗口内的逐轮（ts 升序；缓存健康的分层 diff 输入，
// T2.5a）。INDEXED BY 显式钉走 idx_requests_session——v1 建表注释写明的用途就是
// 「会话时间线（T2.3/T2.5）」；窗口过滤与排序在会话行上进行（个人规模可接受）。
// 走线由 TestExplain_SessionTurnsPlan 钉死（同源常量）。
const sqlSessionTurns = `SELECT id, ts, status, model,
	input_tokens, output_tokens, cache_read_tokens, cache_write_5m_tokens, cache_write_1h_tokens,
	system_hashes, system_total, tools_hashes, tools_total, message_hashes, message_total
	FROM requests INDEXED BY idx_requests_session
	WHERE session_id = ? AND ts >= ? AND ts < ? ORDER BY ts`

// usageCond 是「拿到上游 usage」的判定（T2.5a 命中率口径 1 的进集：失败/无 usage
// 的行计入请求数、不入命中率的分子分母）。
const usageCond = "(input_tokens + output_tokens + cache_read_tokens + cache_write_5m_tokens + cache_write_1h_tokens) > 0"

// sqlCacheAgg 聚合窗口的缓存概览（T2.5a）：总请求数、有 usage 的请求数、以及**有
// usage 行**的四项输入侧 token 合计（命中率口径的分母分子，拍板口径 1——分母 =
// 未缓存输入 + 缓存读 + 两类缓存写，输出不进分母）。范围扫描走 ts 索引，走线由
// TestExplain_CacheSummaryPlans 钉死。
const sqlCacheAgg = `SELECT COUNT(*),
	COALESCE(SUM(CASE WHEN ` + usageCond + ` THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN ` + usageCond + ` THEN input_tokens ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN ` + usageCond + ` THEN cache_read_tokens ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN ` + usageCond + ` THEN cache_write_5m_tokens ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN ` + usageCond + ` THEN cache_write_1h_tokens ELSE 0 END), 0)
	FROM requests WHERE ts >= ? AND ts < ?`

// sqlCacheBySession 同口径按会话拆分（空会话键的行不进）。聚合与 sqlUsageByModel
// 同款：ts 范围扫描 + 临时 B 树分组——个人流量规模可接受。
const sqlCacheBySession = `SELECT session_id, COUNT(*),
	COALESCE(SUM(CASE WHEN ` + usageCond + ` THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN ` + usageCond + ` THEN input_tokens ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN ` + usageCond + ` THEN cache_read_tokens ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN ` + usageCond + ` THEN cache_write_5m_tokens ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN ` + usageCond + ` THEN cache_write_1h_tokens ELSE 0 END), 0)
	FROM requests WHERE ts >= ? AND ts < ? AND session_id != '' GROUP BY session_id ORDER BY session_id`

// ToolUseRow 是 tool_uses 表一行的读侧投影（只含身份，无内容）。
type ToolUseRow struct {
	RequestID       int64  `json:"request_id"` // 产出该 tool_use 的 requests.id
	BlockIndex      int64  `json:"block_index"`
	ToolUseID       string `json:"tool_use_id"`
	ToolName        string `json:"tool_name"`
	ResultRequestID int64  `json:"result_request_id"` // 首个携带对应 tool_result 的 requests.id；0 = 尚未见
}

// QueryToolUsesByRequest 返回与请求 id 相关的 tool_uses 行：它**产出**的
// （RequestID == id）在前，它携带 tool_result 而**消费**的（ResultRequestID == id）
// 在后。两侧查询在同一个读快照里。无关联时返回空切片（非 nil——JSON 输出 [] 而非 null）。
func QueryToolUsesByRequest(db *sql.DB, id int64) ([]ToolUseRow, error) {
	var produced, consumed []ToolUseRow
	err := readTx(db, func(q querier) error {
		var err error
		if produced, err = queryToolUses(q, sqlToolUsesProduced, id); err != nil {
			return fmt.Errorf("store: 请求 %d 产出的 tool_use: %w", id, err)
		}
		if consumed, err = queryToolUses(q, sqlToolUsesConsumed, id); err != nil {
			return fmt.Errorf("store: 请求 %d 携带的 tool_result: %w", id, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return append(produced, consumed...), nil
}

func queryToolUses(q querier, query string, id int64) ([]ToolUseRow, error) {
	rows, err := q.Query(query, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]ToolUseRow, 0, 4)
	for rows.Next() {
		var r ToolUseRow
		if err := rows.Scan(&r.RequestID, &r.BlockIndex, &r.ToolUseID, &r.ToolName, &r.ResultRequestID); err != nil {
			return nil, fmt.Errorf("store: tool_uses 扫描: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SessionTurn 是会话逐轮视图的一行（T2.5a）：一行 = 一次请求；分层哈希从 v3 列
// 解析回来（'[]' → 空切片 =「无信息」，消费方不得解读为「无变化」）。
type SessionTurn struct {
	ID     int64     `json:"id"` // 库内主键（rowid），见 RequestRow.ID
	Time   time.Time `json:"time"`
	Status int64     `json:"status"` // 0 = 未达上游
	Model  string    `json:"model"`

	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	CacheReadTokens    int64 `json:"cache_read_tokens"`
	CacheWrite5mTokens int64 `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64 `json:"cache_write_1h_tokens"`

	SystemHashes  []string `json:"system_hashes"`
	SystemTotal   int      `json:"system_total"`
	ToolsHashes   []string `json:"tools_hashes"`
	ToolsTotal    int      `json:"tools_total"`
	MessageHashes []string `json:"message_hashes"`
	MessageTotal  int      `json:"message_total"`
}

// QuerySessionTurns 返回一个会话在 [since, until) 内的逐轮（ts 升序）。不存在或
// 窗口无数据返回空切片（非 nil——JSON 输出 [] 而非 null）。单条查询自带单快照，
// 无需 readTx（快照一致性只在多条查询间才需要）。
func QuerySessionTurns(db *sql.DB, session string, since, until time.Time) ([]SessionTurn, error) {
	rows, err := db.Query(sqlSessionTurns, session, since.UnixNano(), until.UnixNano())
	if err != nil {
		return nil, fmt.Errorf("store: 会话逐轮查询: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]SessionTurn, 0, 8)
	for rows.Next() {
		var t SessionTurn
		var tsNano int64
		var sysJSON, toolJSON, msgJSON string
		if err := rows.Scan(&t.ID, &tsNano, &t.Status, &t.Model,
			&t.InputTokens, &t.OutputTokens, &t.CacheReadTokens, &t.CacheWrite5mTokens, &t.CacheWrite1hTokens,
			&sysJSON, &t.SystemTotal, &toolJSON, &t.ToolsTotal, &msgJSON, &t.MessageTotal); err != nil {
			return nil, fmt.Errorf("store: 会话逐轮扫描: %w", err)
		}
		t.Time = time.Unix(0, tsNano)
		if t.SystemHashes, err = parseHashes(sysJSON); err != nil {
			return nil, fmt.Errorf("store: 会话逐轮 system_hashes (id=%d): %w", t.ID, err)
		}
		if t.ToolsHashes, err = parseHashes(toolJSON); err != nil {
			return nil, fmt.Errorf("store: 会话逐轮 tools_hashes (id=%d): %w", t.ID, err)
		}
		if t.MessageHashes, err = parseHashes(msgJSON); err != nil {
			return nil, fmt.Errorf("store: 会话逐轮 message_hashes (id=%d): %w", t.ID, err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// parseHashes 解码 v3 列的 JSON 数组文本（'[]' → 空非 nil 切片）。
func parseHashes(s string) ([]string, error) {
	out := []string{}
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, fmt.Errorf("store: 解析哈希序列 %q: %w", s, err)
	}
	return out, nil
}

// CacheSummary 是一个窗口的缓存概览（T2.5a）。四项 token 合计与 BySession 都只统计
// **有 usage** 的行（usageCond；命中率口径 1）——失败/无 usage 的行只计入 Requests。
type CacheSummary struct {
	Since              time.Time        `json:"since"`
	Until              time.Time        `json:"until"`
	Requests           int64            `json:"requests"`
	UsageRequests      int64            `json:"usage_requests"`
	InputTokens        int64            `json:"input_tokens"`
	CacheReadTokens    int64            `json:"cache_read_tokens"`
	CacheWrite5mTokens int64            `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64            `json:"cache_write_1h_tokens"`
	BySession          []CacheBySession `json:"by_session"` // session_id 升序；空窗为 []
}

// CacheBySession 是一个会话的缓存概览（CacheSummary.BySession 的一行）。
type CacheBySession struct {
	SessionID          string `json:"session_id"`
	Requests           int64  `json:"requests"`
	UsageRequests      int64  `json:"usage_requests"`
	InputTokens        int64  `json:"input_tokens"`
	CacheReadTokens    int64  `json:"cache_read_tokens"`
	CacheWrite5mTokens int64  `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64  `json:"cache_write_1h_tokens"`
}

// QueryCacheSummary 聚合 [since, until) 的缓存概览。聚合与按会话两条查询在一个
// 只读事务里取同一快照（T2.3 nit-1 的教训从写第一版就兑现），两者构造上一致。
func QueryCacheSummary(db *sql.DB, since, until time.Time) (CacheSummary, error) {
	cs := CacheSummary{Since: since, Until: until}
	err := readTx(db, func(q querier) error {
		if err := q.QueryRow(sqlCacheAgg, since.UnixNano(), until.UnixNano()).
			Scan(&cs.Requests, &cs.UsageRequests, &cs.InputTokens, &cs.CacheReadTokens,
				&cs.CacheWrite5mTokens, &cs.CacheWrite1hTokens); err != nil {
			return fmt.Errorf("store: 缓存概览聚合: %w", err)
		}
		rows, err := q.Query(sqlCacheBySession, since.UnixNano(), until.UnixNano())
		if err != nil {
			return fmt.Errorf("store: 缓存概览按会话: %w", err)
		}
		defer func() { _ = rows.Close() }()
		cs.BySession = make([]CacheBySession, 0, 8)
		for rows.Next() {
			var b CacheBySession
			if err := rows.Scan(&b.SessionID, &b.Requests, &b.UsageRequests, &b.InputTokens,
				&b.CacheReadTokens, &b.CacheWrite5mTokens, &b.CacheWrite1hTokens); err != nil {
				return fmt.Errorf("store: 缓存概览按会话扫描: %w", err)
			}
			cs.BySession = append(cs.BySession, b)
		}
		return rows.Err()
	})
	if err != nil {
		return cs, err
	}
	return cs, nil
}
