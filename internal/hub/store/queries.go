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

// rowColumns 是行查询的列投影（顺序 = scanRequestRow 的扫描顺序；无内容列——
// ADR-0009，表里结构上不存在）。
const rowColumns = `id, req_id, ts, method, path, query, model, stream, status,
	req_bytes, resp_bytes, resp_content_type, est_input_tokens, events, parse_errs,
	truncated, duration_ms, first_byte_ns, err`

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
	EstInputTokens int64     `json:"est_input_tokens"` // 请求侧估算；真实 usage 归 T2.4
	Truncated      int64     `json:"truncated"`
	DurationP50MS  int64     `json:"duration_p50_ms"`
	DurationP95MS  int64     `json:"duration_p95_ms"`
	DurationMaxMS  int64     `json:"duration_max_ms"`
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
}

// QueryUsage 聚合 [since, until) 窗口并把窗口原样回填（JSON 里带时区偏移——
// 本地自然日口径的诚实标注）。分位数从窗口全部时延行内存排序（无 SQL 原生支持）。
func QueryUsage(db *sql.DB, since, until time.Time) (Usage, error) {
	u := Usage{Since: since, Until: until}
	if err := db.QueryRow(sqlUsageAgg, since.UnixNano(), until.UnixNano()).
		Scan(&u.Requests, &u.Failures, &u.EstInputTokens, &u.Truncated); err != nil {
		return u, fmt.Errorf("store: usage 聚合: %w", err)
	}
	rows, err := db.Query(sqlUsageDurations, since.UnixNano(), until.UnixNano())
	if err != nil {
		return u, fmt.Errorf("store: usage 时延: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var durs []int64
	for rows.Next() {
		var d int64
		if err := rows.Scan(&d); err != nil {
			return u, fmt.Errorf("store: usage 时延扫描: %w", err)
		}
		durs = append(durs, d)
	}
	if err := rows.Err(); err != nil {
		return u, fmt.Errorf("store: usage 时延遍历: %w", err)
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	u.DurationP50MS = percentile(durs, 0.50)
	u.DurationP95MS = percentile(durs, 0.95)
	u.DurationMaxMS = percentile(durs, 1)
	return u, nil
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
		&firstByte, &r.Err); err != nil {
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
