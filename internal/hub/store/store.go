package store

// Store：遥测事件的嵌入式存储（设计 §8.4 / ADR-0008 / ADR-0009）。
//
// 形态：Bus 的订阅者（Handle 入队，满则丢弃计数——不可协商项 3 与总线同款契约）；
// 单写者 goroutine 攒批落盘（BatchSize 行或 FlushInterval 先到先触发），每批一个
// 事务、逐行预编译 INSERT（T2.4a；见 insertBatch）；
// WAL + synchronous=NORMAL（进程被杀不丢已提交事务，断电丢最近事务——如实记录）；
// claim.db 独占哨兵（「一个 serve 拥有一个库」：第二个进程在启动期拿到清晰错误，
// 验收 3；哨兵用独立小文件，与数据连接互不持锁）。
//
// 丢弃的两个来源共用一个计数：队列满（Handle 侧）与批量写失败（flush 侧，
// 自愈语义同录制器 T1.7——失败即弃批计数，下次继续）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // 注册 sqlite 驱动：sql.Open("sqlite",…) 依赖 init 副作用——
	// 只在测试文件 blank import 时生产二进制启动即死（T2.2 审查 critical-1，真实冒烟实测）

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// 默认值（ADR-0008 口径）：批量 500 行 / 200ms 先到先触发；保留 14 天；
// 队列 1024 与总线同量级。
const (
	defaultRetention     = 14 * 24 * time.Hour
	defaultBatchSize     = 500
	defaultFlushInterval = 200 * time.Millisecond
	defaultQueueSize     = 1024
	cleanupInterval      = time.Hour
)

// Config 是存储装配参数；零值非法（Dir 必填），其余字段有默认。
type Config struct {
	Dir           string // 数据库目录（必须可用；目录创建归装配层——record 先例）
	Now           func() time.Time
	Retention     time.Duration // 保留期；<=0 取默认 14 天
	BatchSize     int           // 单批行数触发；<=0 取默认 500
	FlushInterval time.Duration // 时间触发；<=0 取默认 200ms
	QueueSize     int           // 入队队列容量；<=0 取默认 1024
	Migrations    []migration   // nil 用生产清单；测试注入占位版本（验收 4）
}

// Store 实现遥测事件到 SQLite 的批量落盘。
type Store struct {
	cfg Config
	db  *sql.DB // 数据库连接（WAL；单连接串行使用——写者是唯一使用者，读侧归 T2.3）

	claimDB   *sql.DB   // claim.db：独占哨兵（独立小文件，与数据连接互不持锁）
	claimConn *sql.Conn // 持有 BEGIN EXCLUSIVE 的连接（进程存活即持有，Close 释放）

	mu      sync.Mutex // 保护 closed/queue（Close 与 Handle 竞态——Bus 同款）
	queue   chan telemetry.Event
	closed  bool
	closing chan struct{}
	done    chan struct{} // 写者退出信号（Close 同步点）

	dropped atomic.Int64

	latMu sync.Mutex
	// flushLatencies 记录最近批量事务的落盘时延（观测面：验收 1 分位数从这里取）。
	// 有界（maxFlushSamples，超限保尾半）——AGENTS 禁无上限缓冲；分位数取最近
	// 样本与全量语义等价。
	flushLatencies []time.Duration

	// flushHook 在每次 flush 开始处回调（测试用：钉住写者制造确定性丢弃；
	// 生产恒 nil）。
	flushHook func()
}

// New 装配并启动存储：开库 → 独占哨兵 → 迁移 → 保留期清理 → 写者。
// 任何一步失败都显式报错并回收已申请资源（调用方在启动期发现问题）。
func New(cfg Config) (*Store, error) {
	if cfg.Dir == "" {
		return nil, errors.New("store: Dir 为空（数据目录必填）")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Retention <= 0 {
		cfg.Retention = defaultRetention
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = defaultBatchSize
	}
	if cfg.BatchSize > maxBatchRows {
		return nil, fmt.Errorf("store: BatchSize %d 超过安全上限 %d（按 SQLite 变量上限 32766 / 每行 %d 个参数换算；批次内存随 BatchSize 线性增长，上限保留为有界性护栏），装配期显式拒绝", cfg.BatchSize, maxBatchRows, colsPerRow)
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = defaultFlushInterval
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultQueueSize
	}
	s := &Store{
		cfg:     cfg,
		queue:   make(chan telemetry.Event, cfg.QueueSize),
		closing: make(chan struct{}),
		done:    make(chan struct{}),
	}

	dbPath := filepath.Join(cfg.Dir, dbName)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("store: 打开 %s: %w", dbPath, err)
	}
	s.db = db
	db.SetMaxOpenConns(1) // v0.2 唯一使用者是写者；读侧连接归 T2.3（WAL 允许并发读）
	for _, p := range []string{
		`PRAGMA journal_mode = WAL`,   // 崩溃恢复（验收 2）
		`PRAGMA synchronous = NORMAL`, // WAL 推荐档：进程被杀不丢已提交事务
		`PRAGMA busy_timeout = 5000`,  // 写锁竞争的容忍窗（单写者模型下应罕见）
		`PRAGMA foreign_keys = ON`,
	} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("store: %s: %w", p, err)
		}
	}

	// 独占哨兵（验收 3）：claim.db 上 BEGIN EXCLUSIVE 并持有到 Close——第二个
	// 进程的探测在 busy_timeout(300ms) 后拿到 SQLITE_BUSY。OS 文件锁随进程死亡
	// 自动释放，无 stale 文件问题。独立文件是为了不与数据连接互相持锁。
	if err := s.acquireClaim(); err != nil {
		_ = db.Close()
		return nil, err
	}

	ms := cfg.Migrations
	if ms == nil {
		ms = productionMigrations()
	}
	if _, err := migrate(db, ms); err != nil {
		s.releaseClaim()
		_ = db.Close()
		return nil, err
	}

	// 开库即清理一次过期数据（writer 起来后按 cleanupInterval 周期清理）。
	cut := cfg.Now().Add(-cfg.Retention).UnixNano()
	if _, err := s.cleanup(cut); err != nil {
		s.releaseClaim()
		_ = db.Close()
		return nil, fmt.Errorf("store: 保留期清理: %w", err)
	}

	go s.writer(s.queue)
	return s, nil
}

// acquireClaim 拿独占哨兵。占用冲突的报错面向用户：给出明确原因与处置提示。
func (s *Store) acquireClaim() error {
	claimPath := filepath.Join(s.cfg.Dir, "claim.db")
	cdb, err := sql.Open("sqlite", claimPath)
	if err != nil {
		return fmt.Errorf("store: 打开哨兵 %s: %w", claimPath, err)
	}
	s.claimDB = cdb
	cdb.SetMaxOpenConns(1)
	ctx := context.Background() // 组件生命周期路径（非请求路径），New 同步调用
	conn, err := cdb.Conn(ctx)
	if err != nil {
		s.releaseClaim()
		return fmt.Errorf("store: 哨兵连接: %w", err)
	}
	s.claimConn = conn
	if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout = 300`); err != nil {
		s.releaseClaim()
		return fmt.Errorf("store: 哨兵 busy_timeout: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		s.releaseClaim()
		if strings.Contains(strings.ToLower(err.Error()), "lock") || strings.Contains(strings.ToLower(err.Error()), "busy") {
			return fmt.Errorf("store: 库 %s 已被另一个 seakeep 进程占用（同一数据目录不支持双 serve）: %w", s.cfg.Dir, err)
		}
		return fmt.Errorf("store: 独占哨兵: %w", err)
	}
	return nil
}

// releaseClaim 释放哨兵（Close 与装配失败路径共用；幂等）。
func (s *Store) releaseClaim() {
	if s.claimConn != nil {
		_, _ = s.claimConn.ExecContext(context.Background(), `ROLLBACK`)
		_ = s.claimConn.Close()
		s.claimConn = nil
	}
	if s.claimDB != nil {
		_ = s.claimDB.Close()
		s.claimDB = nil
	}
}

// Handle 是 Bus 订阅入口：入队永不阻塞，满则丢弃计数（验收语义与 Bus.Publish 同款）。
// Close 后同样计丢弃、不 panic。
func (s *Store) Handle(e telemetry.Event) {
	s.mu.Lock()
	q := s.queue
	if q == nil {
		s.mu.Unlock()
		s.dropped.Add(1)
		return
	}
	select {
	case q <- e:
	default:
		s.dropped.Add(1)
	}
	s.mu.Unlock()
}

// Dropped 返回丢弃事件数（队列满 + 批量写失败两个来源合计）。
func (s *Store) Dropped() int64 { return s.dropped.Load() }

// writer 是唯一写者：攒批 → 批量 INSERT；尺寸或时间先到先触发；Close 时排空。
func (s *Store) writer(q chan telemetry.Event) {
	defer close(s.done)
	ticker := time.NewTicker(s.cfg.FlushInterval)
	defer ticker.Stop()
	batch := make([]telemetry.Event, 0, s.cfg.BatchSize)
	lastCleanup := time.Now()
	flushNow := func() {
		if len(batch) == 0 {
			return
		}
		s.flush(batch)
		batch = batch[:0]
	}
	for {
		select {
		case e := <-q:
			batch = append(batch, e)
			if len(batch) >= s.cfg.BatchSize {
				flushNow()
			}
		case <-ticker.C:
			flushNow()
			if time.Since(lastCleanup) >= cleanupInterval {
				cut := s.cfg.Now().Add(-s.cfg.Retention).UnixNano()
				if _, err := s.cleanup(cut); err != nil {
					// 清理失败不影响写路径：下个周期再试（遥测不影响请求，契约 3）
					_ = err
				}
				lastCleanup = time.Now()
			}
		case <-s.closing:
			for { // 排空队列后收尾（验收：Close 零丢失）
				select {
				case e := <-q:
					batch = append(batch, e)
					if len(batch) >= s.cfg.BatchSize {
						flushNow()
					}
				default:
					flushNow()
					return
				}
			}
		}
	}
}

// insertColumns 与 requests 表的列一一对应（顺序敏感；id 是自增 rowid，不在这里）：
// 18 个 v1 事实列 + 7 个 v1 建好、T2.4a 起填值的 §8.2 关联键列 + 7 个 v2 列
// （upstream_request_id / session_source / 真实 usage 五项）+ 6 个 v3 列
// （分层身份哈希三列 + 三个实际项数，T2.5a）。
var insertColumns = []string{
	"req_id", "ts", "method", "path", "query", "model", "stream", "status",
	"req_bytes", "resp_bytes", "resp_content_type", "est_input_tokens", "events",
	"parse_errs", "truncated", "duration_ms", "first_byte_ns", "err",
	"session_id", "agent_id", "parent_agent_id", "prompt_id", "request_class",
	"client_request_id", "traceparent",
	"upstream_request_id", "session_source",
	"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_5m_tokens", "cache_write_1h_tokens",
	"system_hashes", "system_total", "tools_hashes", "tools_total", "message_hashes", "message_total",
}

// colsPerRow 是每行 INSERT 的占位符数（= len(insertColumns)，注释即契约；
// TestInsertColumnsContract 钉住）。
const colsPerRow = 38

// maxBatchRows 是批大小的安全上限。T2.4a 改逐行预编译后单条语句不再触及 SQLite
// 的变量上限，但批次内存随 BatchSize 线性增长——保留上限作为有界性护栏，数值
// 仍按「变量上限 32766 / 每行参数数」换算（口径不变，T2.2 审查 nit-2 的落点）。
const maxBatchRows = 32766 / colsPerRow

// maxFlushSamples 是 flush 时延样本的保留上界（超限截为尾半，均摊 O(1)）。
const maxFlushSamples = 4096

// flush 落一批。时延记录是观测面（验收 1）；写失败弃批并计数（自愈，record 先例）。
func (s *Store) flush(batch []telemetry.Event) {
	if s.flushHook != nil {
		s.flushHook()
	}
	start := time.Now()
	err := s.insertBatch(batch)
	d := time.Since(start)
	s.latMu.Lock()
	s.flushLatencies = append(s.flushLatencies, d)
	if len(s.flushLatencies) > maxFlushSamples {
		s.flushLatencies = append(s.flushLatencies[:0], s.flushLatencies[len(s.flushLatencies)-maxFlushSamples/2:]...)
	}
	s.latMu.Unlock()
	if err != nil {
		s.dropped.Add(int64(len(batch)))
	}
}

// tool_uses 的两条语句（常量：读侧 EXPLAIN 断言与写入共用同一份文本的出处）。
const (
	// sqlInsertToolUse 的 OR IGNORE：同一请求同一块只记一次（idx_tool_uses_block
	// 唯一）——乱序流的重复 start 不至于让整批回滚。
	sqlInsertToolUse    = `INSERT OR IGNORE INTO tool_uses (request_id, block_index, tool_use_id, tool_name) VALUES (?, ?, ?, ?)`
	sqlLinkToolResult   = `UPDATE tool_uses SET result_request_id = ? WHERE tool_use_id = ? AND result_request_id = 0`
	sqlDeleteToolUsesOf = `DELETE FROM tool_uses WHERE request_id IN (SELECT id FROM requests WHERE ts < ?)`
)

// insertStatement 由 insertColumns 拼出 requests 的写入语句（列名只写一处）。
func insertStatement() string {
	return `INSERT INTO requests (` + strings.Join(insertColumns, ", ") + `) VALUES (` +
		strings.TrimSuffix(strings.Repeat("?, ", colsPerRow), ", ") + `)`
}

// insertBatch 在单个事务里逐行写入（T2.4a 改写）：每行一条预编译 INSERT——
// tool_uses 要关联到 requests 行的 rowid（LastInsertId），多行 VALUES 拿不到逐行
// rowid；顺带比 T2.2 的多行编号占位形态快一个数量级（任务包探针）。tool_uses 行
// 与回链在同一事务：回链只补 result_request_id = 0 的行（首个携带者胜出），
// 匹配不到（库里没有产出方）即无事发生。整批要么可见要么回滚。
func (s *Store) insertBatch(batch []telemetry.Event) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: 开事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // Commit 之后是 no-op
	stmt, err := tx.Prepare(insertStatement())
	if err != nil {
		return fmt.Errorf("store: 预编译写入语句: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	// 惰性预编译：没有工具引用的批不付这两次预编译（绝大多数批都没有）。
	var insTool, link *sql.Stmt
	if batchHasToolRefs(batch) {
		if insTool, err = tx.Prepare(sqlInsertToolUse); err != nil {
			return fmt.Errorf("store: 预编译 tool_uses 写入: %w", err)
		}
		defer func() { _ = insTool.Close() }()
		if link, err = tx.Prepare(sqlLinkToolResult); err != nil {
			return fmt.Errorf("store: 预编译 tool_result 回链: %w", err)
		}
		defer func() { _ = link.Close() }()
	}
	if err := insertOTLP(tx, batch); err != nil {
		return err
	}
	args := make([]any, colsPerRow)
	for i := range batch {
		e := &batch[i]
		if e.OtlpLog != nil || e.OtlpMetric != nil || e.OtlpSpan != nil {
			continue // OTLP 事件走三表（同事务），不进 requests
		}
		for c := range args {
			args[c] = eventArg(e, c)
		}
		res, err := stmt.Exec(args...)
		if err != nil {
			return fmt.Errorf("store: 写入第 %d 行: %w", i, err)
		}
		if len(e.ToolUses) == 0 && len(e.ToolResultIDs) == 0 {
			continue
		}
		id, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: 取第 %d 行的 rowid: %w", i, err)
		}
		for _, tu := range e.ToolUses {
			if _, err := insTool.Exec(id, tu.Index, tu.ToolUseID, tu.ToolName); err != nil {
				return fmt.Errorf("store: 写入 tool_use（请求行 %d）: %w", id, err)
			}
		}
		for _, toolUseID := range e.ToolResultIDs {
			if _, err := link.Exec(id, toolUseID); err != nil {
				return fmt.Errorf("store: 回链 tool_result（请求行 %d）: %w", id, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: 提交 %d 行: %w", len(batch), err)
	}
	return nil
}

func batchHasToolRefs(batch []telemetry.Event) bool {
	for i := range batch {
		if len(batch[i].ToolUses) > 0 || len(batch[i].ToolResultIDs) > 0 {
			return true
		}
	}
	return false
}

// eventArg 按列序号取值（与 insertColumns 一一对应；新增列时同步 v<N>.sql、
// insertColumns 与本函数——三处一体）。
func eventArg(e *telemetry.Event, col int) any {
	switch col {
	case 0:
		return int64(e.ReqID)
	case 1:
		return e.Time.UnixNano()
	case 2:
		return e.Method
	case 3:
		return e.Path
	case 4:
		return e.RawQuery
	case 5:
		return e.Model
	case 6:
		return boolToInt(e.Stream)
	case 7:
		return e.Status
	case 8:
		return e.ReqBytes
	case 9:
		return e.RespBytes
	case 10:
		return e.RespContentType
	case 11:
		return e.EstInputTokens
	case 12:
		return e.Events
	case 13:
		return e.ParseErrs
	case 14:
		return boolToInt(e.Truncated)
	case 15:
		return e.DurationMS
	case 16:
		return int64(e.FirstByte)
	case 17:
		return e.Err
	case 18:
		return e.SessionID
	case 19:
		return e.AgentID
	case 20:
		return e.ParentAgentID
	case 21:
		return e.PromptID
	case 22:
		return e.RequestClass
	case 23:
		return e.ClientRequestID
	case 24:
		return e.Traceparent
	case 25:
		return e.UpstreamRequestID
	case 26:
		return e.SessionSource
	case 27:
		return e.InputTokens
	case 28:
		return e.OutputTokens
	case 29:
		return e.CacheReadTokens
	case 30:
		return e.CacheWrite5mTokens
	case 31:
		return e.CacheWrite1hTokens
	case 32:
		return hashesJSON(e.SystemHashes)
	case 33:
		return e.SystemTotal
	case 34:
		return hashesJSON(e.ToolsHashes)
	case 35:
		return e.ToolsTotal
	case 36:
		return hashesJSON(e.MessageHashes)
	case 37:
		return e.MessageTotal
	default:
		// 不可达：args 的长度就是 colsPerRow。不 panic——写者 goroutine 崩溃会连带
		// 整个 serve（遥测绝不使请求失败）；列数契约由 TestInsertColumnsContract 钉住。
		return ""
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// hashesJSON 把分层哈希序列编码为 JSON 数组文本（v3 的 TEXT 列）。nil 与空序列
// 都输出 '[]'——「无信息」的存储形态，绝不输出 null。
func hashesJSON(hashes []string) string {
	if len(hashes) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(hashes) // []string 的 Marshal 永不失败
	return string(b)
}

// cleanup 删除早于 cutoff（unix nano）的请求行及其 tool_uses 子行，返回删除的
// requests 行数。New 与写者周期共用。同一事务且先删子表——不留下无父的 tool_use。
// 消费侧回链不用处理：tool_result 请求总晚于产出请求，产出行不晚于它被删。
func (s *Store) cleanup(cutoffNano int64) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("store: 保留期清理开事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(sqlDeleteToolUsesOf, cutoffNano); err != nil {
		return 0, fmt.Errorf("store: 保留期清理 tool_uses: %w", err)
	}
	// T4.1b：OTLP 三表同受保留期（遗漏即库无限膨胀——测试钉住）。
	for _, tbl := range []string{"otlp_logs", "otlp_metric_points", "otlp_spans"} {
		if _, err := tx.Exec(`DELETE FROM `+tbl+` WHERE ts < ?`, cutoffNano); err != nil {
			return 0, fmt.Errorf("store: 保留期清理 %s: %w", tbl, err)
		}
	}
	res, err := tx.Exec(`DELETE FROM requests WHERE ts < ?`, cutoffNano)
	if err != nil {
		return 0, fmt.Errorf("store: 保留期清理: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: 保留期清理提交: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// Close 排空队列落盘后释放哨兵并关库。幂等；之后的 Handle 按丢弃计。
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.queue = nil
	close(s.closing)
	s.mu.Unlock()
	<-s.done // 写者排空退出（Close 零丢失的同步点）
	s.releaseClaim()
	return s.db.Close()
}

// abandonForTest 模拟进程被杀（验收 2）：先关数据句柄（= kill 时刻——OS 文件锁
// 随句柄释放，与 kill -9 后锁释放同效），再放行写者收尾。写者排空时在途未 flush
// 的队列内容落在已关句柄上而失败丢弃（计数），已提交事务经 WAL 持久。顺序不可换：
// 先 close(closing) 会让写者把队列内容成功落盘，「未提交即丢」的语义就没了
// （实测 rows=3 的教训）。
func (s *Store) abandonForTest() {
	s.mu.Lock()
	s.closed = true
	s.queue = nil
	s.mu.Unlock()
	_ = s.db.Close() // kill 时刻：句柄先死
	s.releaseClaim()
	close(s.closing) // 再放写者收尾：排空 flush 全部失败计数
	<-s.done
}
