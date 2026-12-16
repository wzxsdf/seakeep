package store

// Store：遥测事件的嵌入式存储（设计 §8.4 / ADR-0008 / ADR-0009）。
//
// 形态：Bus 的订阅者（Handle 入队，满则丢弃计数——不可协商项 3 与总线同款契约）；
// 单写者 goroutine 批量落盘（BatchSize 行或 FlushInterval 先到先触发）；
// WAL + synchronous=NORMAL（进程被杀不丢已提交事务，断电丢最近事务——如实记录）；
// claim.db 独占哨兵（「一个 serve 拥有一个库」：第二个进程在启动期拿到清晰错误，
// 验收 3；哨兵用独立小文件，与数据连接互不持锁）。
//
// 丢弃的两个来源共用一个计数：队列满（Handle 侧）与批量写失败（flush 侧，
// 自愈语义同录制器 T1.7——失败即弃批计数，下次继续）。

import (
	"context"
	"database/sql"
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
		return nil, fmt.Errorf("store: BatchSize %d 超过安全上限 %d（SQLite 变量上限 32766 / 每行 %d 个占位符）——超限批次 INSERT 必败并静默计丢弃，装配期显式拒绝", cfg.BatchSize, maxBatchRows, colsPerRow)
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

	dbPath := filepath.Join(cfg.Dir, "seakeep.db")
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

// insertColumns 与 v1.sql 的列一一对应（顺序敏感）；关联键列由 T2.4 填值，
// v1 阶段恒为空串。
var insertColumns = []string{
	"req_id", "ts", "method", "path", "query", "model", "stream", "status",
	"req_bytes", "resp_bytes", "resp_content_type", "est_input_tokens", "events",
	"parse_errs", "truncated", "duration_ms", "first_byte_ns", "err",
	"session_id", "agent_id", "parent_agent_id", "prompt_id", "request_class",
	"client_request_id", "traceparent",
}

// colsPerRow 是每行 INSERT 的占位符数（= len(insertColumns)，注释即契约）。
const colsPerRow = 25

// maxBatchRows 是批量行数的安全上限：SQLite 变量上限 32766 / colsPerRow。
// 超限时每批 INSERT 必败（too many terms），New 装配期显式拒绝（审查 nit-2）。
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

// insertBatch 在单事务内一次多行 INSERT（占位符按行数构造）。
func (s *Store) insertBatch(batch []telemetry.Event) error {
	var sb strings.Builder
	sb.WriteString(`INSERT INTO requests (` + strings.Join(insertColumns, ", ") + `) VALUES `)
	args := make([]any, 0, len(batch)*colsPerRow)
	ph := 1
	for i := range batch {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteByte('(')
		for c := 0; c < colsPerRow; c++ {
			if c > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, "?%d", ph) // modernc/sqlite 支持 ?N 序号占位
			ph++
			args = append(args, eventArg(&batch[i], c))
		}
		sb.WriteByte(')')
	}
	if _, err := s.db.Exec(sb.String(), args...); err != nil {
		return fmt.Errorf("store: 批量写入 %d 行: %w", len(batch), err)
	}
	return nil
}

// eventArg 按列序号取值（与 insertColumns 一一对应；新增列时同步 v1.sql、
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
	default:
		return "" // 18–24：§8.2 关联键，T2.4 起填值
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// cleanup 删除早于 cutoff（unix nano）的行，返回删除数。New 与写者周期共用。
func (s *Store) cleanup(cutoffNano int64) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM requests WHERE ts < ?`, cutoffNano)
	if err != nil {
		return 0, fmt.Errorf("store: 保留期清理: %w", err)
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
