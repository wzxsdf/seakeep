package store

// T2.2 的核心测试：单写者批量（尺寸/时间两触发条件）、有界队列丢弃精确计数、
// Close 排空零丢失、强杀恢复（WAL）、双开清晰报错（验收 3）、保留期清理、
// 10 万条基准（验收 1，SEAKEEP_STOREBENCH=1 门控）。
// 同步一律「gate channel / 轮询 + 截止时间」（手册 §6.3），禁 sleep 后断言。

import (
	"database/sql"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

// waitUntil 轮询 cond 直至成立或截止。
func waitUntil(cond func() bool) bool {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(2 * time.Millisecond)
	}
	return cond()
}

// testStore 以默认参数起一个 Store（Dir 必填；覆盖项经 override 修改）。
func testStore(t *testing.T, dir string, override func(*Config)) *Store {
	t.Helper()
	cfg := Config{Dir: dir, Now: time.Now}
	if override != nil {
		override(&cfg)
	}
	st, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// openDB 只读打开库文件数行数（测试断言用，与 Store 的写连接分开）。
func openDB(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "seakeep.db")+"?_pragma=query_only(1)")
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func rowCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM requests`).Scan(&n); err != nil {
		t.Fatalf("COUNT: %v", err)
	}
	return n
}

func ev(n int) telemetry.Event {
	// Time 取当前时刻：保留期清理（重开即跑）会删 14 天前的行——固定历史时间戳
	// 的样本会被自己人清掉（KillReopen 实测 rows=0 的根因）；旧/新行对照只在
	// RetentionCleanup 里显式设置。
	return telemetry.Event{
		Kind: telemetry.KindRequestDone, Time: time.Now().Add(time.Duration(n) * time.Millisecond),
		ReqID: uint64(n), Method: "POST", Path: "/v1/messages", Model: "glm-5.3",
		Stream: n%2 == 0, Status: 200, ReqBytes: int64(100 + n), RespBytes: int64(200 + n),
		RespContentType: "application/json", EstInputTokens: n, Events: n,
		ParseErrs: 0, Truncated: n%7 == 0, DurationMS: int64(n), FirstByte: time.Duration(n) * time.Millisecond,
		Err: "",
	}
}

func TestStore_BatchFlushBySize(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) {
		c.BatchSize = 3
		c.FlushInterval = time.Hour // 尺寸触发之外不靠时间
	})
	db := openDB(t, dir)
	for i := 1; i <= 3; i++ {
		st.Handle(ev(i))
	}
	if !waitUntil(func() bool { return rowCount(t, db) == 3 }) {
		t.Fatalf("BatchSize=3 未触发尺寸落盘：rows=%d", rowCount(t, db))
	}
	// 落盘内容与 Event 字段一致
	var model, path string
	var status, tokens, firstByte int64
	if err := db.QueryRow(`SELECT model, path, status, est_input_tokens, first_byte_ns FROM requests WHERE req_id = 2`).
		Scan(&model, &path, &status, &tokens, &firstByte); err != nil {
		t.Fatalf("读回: %v", err)
	}
	if model != "glm-5.3" || path != "/v1/messages" || status != 200 ||
		tokens != 2 || firstByte != int64(2*time.Millisecond) {
		t.Fatalf("字段不符: model=%q path=%q status=%d tokens=%d first_byte=%d",
			model, path, status, tokens, firstByte)
	}
}

func TestStore_BatchFlushByTime(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) {
		// 尺寸不触发。T2.5a（手册 §8.3，PR 置顶披露）：v3 迁移把每行参数加到 38 个，
		// maxBatchRows = 32766/38 = 862，原值 1000 在装配期被拒——降到 800，语义不变
		//（单事件仍远够不到尺寸触发）。
		c.BatchSize = 800
		c.FlushInterval = 20 * time.Millisecond
	})
	db := openDB(t, dir)
	st.Handle(ev(1))
	if !waitUntil(func() bool { return rowCount(t, db) == 1 }) {
		t.Fatalf("FlushInterval 未触发时间落盘：rows=%d", rowCount(t, db))
	}
}

func TestStore_QueueFullDropsExactly(t *testing.T) {
	dir := t.TempDir()
	gate := make(chan struct{})
	// gate 必须恰关一次；断言失败路径（Fatalf → cleanup Close）下写者还卡在
	// flushHook——gate 若不关，Close 挂死到包超时（审查 nit-1 实测挂死形态）。
	// defer 兜底保证任何退出路径都先放行写者，cleanup 快红。
	var gateOnce sync.Once
	defer gateOnce.Do(func() { close(gate) })
	hookGot := make(chan struct{}, 1)
	st := testStore(t, dir, func(c *Config) {
		c.BatchSize = 1
		c.FlushInterval = time.Hour
		c.QueueSize = 2 // 小队列是精确丢弃的前提（默认 1024 不会满——首版漏了这行，Fatalf 后 cleanup 卡 hook 3 分钟超时）
	})
	st.flushHook = func() { // 首次 flush 卡住：写者被钉在 flush 里，队列不再被消费
		select {
		case hookGot <- struct{}{}:
		default:
		}
		<-gate
	}

	st.Handle(ev(1)) // 被写者取走 → 卡在 flushHook
	<-hookGot        // 与写者同步：此刻 queue 空、flush 挂起
	st.Handle(ev(2)) // queue cap=2：入队
	st.Handle(ev(3)) // 入队
	st.Handle(ev(4)) // 满 → 精确 1 丢弃（丢弃计数确定，与调度无关——审查 critical-1 手法同源）
	if dropped, want := st.Dropped(), int64(1); dropped != want {
		t.Fatalf("Dropped = %d，期望精确 1", dropped)
	}

	gateOnce.Do(func() { close(gate) }) // 放行：3 行全部落盘
	db := openDB(t, dir)
	if !waitUntil(func() bool { return rowCount(t, db) == 3 }) {
		t.Fatalf("放行后应落盘 3 行，实际 %d", rowCount(t, db))
	}
	if got := st.Dropped(); got != 1 {
		t.Fatalf("放行后丢弃计数不得变化，仍应 1，实际 %d", got)
	}
}

func TestStore_CloseDrainsAndPersists(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) {
		c.BatchSize = 800           // T2.5a §8.3（PR 置顶披露）：同上，v3 后 862 上限之下；20 行仍远不够尺寸触发
		c.FlushInterval = time.Hour // 只靠 Close 排空
	})
	const n = 20
	for i := 1; i <= n; i++ {
		st.Handle(ev(i))
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	db := openDB(t, dir)
	if got := rowCount(t, db); got != n {
		t.Fatalf("Close 排空后 rows = %d, want %d（验收：零丢失）", got, n)
	}
	if got := st.Dropped(); got != 0 {
		t.Fatalf("Close 排空不应产生丢弃，Dropped=%d", got)
	}
	// Close 后 Handle 按丢弃计、不 panic
	st.Handle(ev(999))
	if got := st.Dropped(); got != 1 {
		t.Fatalf("Close 后 Handle 应计丢弃，Dropped=%d", got)
	}
	// 二次 Close 幂等
	if err := st.Close(); err != nil {
		t.Fatalf("二次 Close: %v", err)
	}
}

func TestStore_WriteFailureCountsDropped(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) { c.BatchSize = 1; c.FlushInterval = time.Hour })
	// 破坏 schema：让 flush 的 INSERT 失败（模拟写失败自愈路径）
	if _, err := st.db.Exec(`DROP TABLE requests`); err != nil {
		t.Fatalf("DROP: %v", err)
	}
	st.Handle(ev(1))
	if !waitUntil(func() bool { return st.Dropped() == 1 }) {
		t.Fatalf("写失败应计丢弃，Dropped=%d", st.Dropped())
	}
	_ = st.Close()
}

func TestStore_KillReopenSurvivesWAL(t *testing.T) {
	// 验收 2：进程被杀的进程内等价物 = 绕过 Close 的排空路径直接关底层句柄
	//（OS 文件锁随句柄释放——与 kill -9 后锁释放同效）；已提交事务经 WAL 持久，
	// 重开完整可读。未 flush 的队列内容随之丢弃（有界 ≤ BatchSize，ADR-0008 口径）。
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) { c.BatchSize = 2; c.FlushInterval = time.Hour })
	st.Handle(ev(1))
	st.Handle(ev(2))
	db := openDB(t, dir)
	if !waitUntil(func() bool { return rowCount(t, db) == 2 }) {
		t.Fatalf("flush 未完成：rows=%d", rowCount(t, db))
	}
	st.Handle(ev(3)) // 只进队列、未落盘（随「杀进程」丢弃）
	st.abandonForTest()
	_ = db.Close()

	// 重开：已提交的 2 行在；版本不重跑迁移
	st2, err := New(Config{Dir: dir, Now: time.Now})
	if err != nil {
		t.Fatalf("杀后重开: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	db2 := openDB(t, dir)
	if got := rowCount(t, db2); got != 2 {
		t.Fatalf("WAL 恢复后 rows = %d, want 2（已提交事务必须存活）", got)
	}
}

func TestStore_DoubleOpenClearError(t *testing.T) {
	// 验收 3：同目录第二个 Store 必须拿到清晰错误（含占用提示）；首库不受影响。
	dir := t.TempDir()
	st := testStore(t, dir, nil)
	st.Handle(ev(1))
	db := openDB(t, dir)
	if !waitUntil(func() bool { return rowCount(t, db) == 1 }) {
		t.Fatalf("首库写入未落盘")
	}

	_, err := New(Config{Dir: dir, Now: time.Now})
	if err == nil {
		t.Fatal("同目录双开必须报错（验收 3）")
	}
	if !strings.Contains(err.Error(), "占用") {
		t.Fatalf("错误信息应含「占用」提示: %v", err)
	}
	// 首库数据完好、可继续写
	if got := rowCount(t, db); got != 1 {
		t.Fatalf("双开后首库数据 = %d, want 1", got)
	}
	st.Handle(ev(2))
	if !waitUntil(func() bool { return rowCount(t, db) == 2 }) {
		t.Fatalf("双开后首库应可继续写")
	}
	// 不同目录互不影响（对照组 Store 必须关闭：句柄不关会让 TempDir 清理撞
	// Windows 文件占用——实测踩过）
	other := t.TempDir()
	stOther, err := New(Config{Dir: other, Now: time.Now})
	if err != nil {
		t.Fatalf("不同目录不应报错: %v", err)
	}
	if err := stOther.Close(); err != nil {
		t.Fatalf("对照 Store Close: %v", err)
	}
}

func TestStore_RetentionCleanup(t *testing.T) {
	// 保留期清理：注入 Now。旧于 Retention 的行在重开时被清理（New 时跑一次），
	// 新行保留。unit 直调 cleanup 验证同一路径。
	old := time.Unix(1700000000, 0) // 2023-11-14
	now := old.Add(15 * 24 * time.Hour)
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) {
		c.Now = func() time.Time { return now }
		c.Retention = 14 * 24 * time.Hour
		c.BatchSize = 1
		c.FlushInterval = time.Hour
	})
	eOld, eNew := ev(1), ev(2)
	eOld.Time = old
	eNew.Time = now
	st.Handle(eOld)
	st.Handle(eNew)
	db := openDB(t, dir)
	if !waitUntil(func() bool { return rowCount(t, db) == 2 }) {
		t.Fatalf("两行未落盘")
	}
	// 直调清理路径（与 writer 周期清理同一函数）
	st.mu.Lock()
	cut := st.cfg.Now().Add(-st.cfg.Retention).UnixNano()
	st.mu.Unlock()
	if _, err := st.cleanup(cut); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if got := rowCount(t, db); got != 1 {
		t.Fatalf("保留期后应剩 1 行，实际 %d", got)
	}
	var rid int64
	if err := db.QueryRow(`SELECT req_id FROM requests`).Scan(&rid); err != nil || rid != 2 {
		t.Fatalf("留下的是新行: rid=%d err=%v", rid, err)
	}
	// New 时的清理路径：再造旧行 → 重开 → 旧行被清
	st.Handle(eOld)
	if !waitUntil(func() bool { return rowCount(t, db) == 2 }) {
		t.Fatalf("旧行未落盘")
	}
	_ = st.Close()
	st2 := testStore(t, dir, func(c *Config) {
		c.Now = func() time.Time { return now.Add(time.Hour) }
		c.Retention = 14 * 24 * time.Hour
	})
	if !waitUntil(func() bool { return rowCount(t, db) == 1 }) {
		t.Fatalf("重开清理后应剩 1 行，实际 %d", rowCount(t, db))
	}
	_ = st2.Close()
}

func TestStore_HandleAfterCloseDrops(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) { c.BatchSize = 1; c.FlushInterval = time.Hour })
	st.Handle(ev(1))
	db := openDB(t, dir)
	if !waitUntil(func() bool { return rowCount(t, db) == 1 }) {
		t.Fatal("前置 flush 未完成")
	}
	_ = db.Close()
	_ = st.Close()
	for i := 0; i < 3; i++ {
		st.Handle(ev(100 + i))
	}
	if got := st.Dropped(); got != 3 {
		t.Fatalf("Close 后 Handle 应计丢弃 3 次，实际 %d", got)
	}
}

// TestStoreBench_Write100K 是验收 1：10 万条事件写入基准与写延迟分位数。
// SEAKEEP_STOREBENCH=1 门控（探针先例，默认跳过不进 CI）；数字入任务包证据节。
func TestStoreBench_Write100K(t *testing.T) {
	if os.Getenv("SEAKEEP_STOREBENCH") == "" {
		t.Skip("验收 1 基准：SEAKEEP_STOREBENCH=1 时运行（docs/tasks/T2.2.md 方法节）")
	}
	dir := t.TempDir()
	// 队列给足余量（n + 余量）：Handle 非阻塞是总线契约（发布者快于写者→按设计
	// 丢弃），基准要量「写路径持续吞吐」就必须零丢弃——首版默认队列 1024 实测
	// 丢 98476/100000（计数账目自洽，但量不出写吞吐）。
	const n = 100000
	st := testStore(t, dir, func(c *Config) { c.QueueSize = n + 1024 })

	start := time.Now()
	for i := 1; i <= n; i++ {
		st.Handle(ev(i % 100000))
	}
	// 等全部落盘。写者固有速度 = 单批 INSERT 时延（本机 modernc 纯 Go 实测
	// ~370ms/500 行批 → 200 批 ≈ 74s）——通用 waitUntil 的 3s 截止对基准级时长
	// 太短（首版误判「写者未消化完」的根因：Fatalf 后 cleanup 的 Close 排空
	// 才是剩余耗时的主体）。基准用长截止轮询，读侧只在低频窗口探测。
	flushDone := func() int {
		st.latMu.Lock()
		defer st.latMu.Unlock()
		return len(st.flushLatencies)
	}
	dl := time.Now().Add(180 * time.Second)
	for time.Now().Before(dl) && flushDone() < n/500 {
		time.Sleep(100 * time.Millisecond)
	}
	if got := flushDone(); got < n/500 {
		t.Fatalf("写者未消化完队列：flush 批次=%d dropped=%d", got, st.Dropped())
	}
	db := openDB(t, dir)
	dl2 := time.Now().Add(60 * time.Second)
	for time.Now().Before(dl2) && rowCount(t, db) != n {
		time.Sleep(100 * time.Millisecond)
	}
	if got := rowCount(t, db); got != n {
		t.Fatalf("10 万条未全部落盘：rows=%d dropped=%d", got, st.Dropped())
	}
	elapsed := time.Since(start)
	if d := st.Dropped(); d != 0 {
		t.Fatalf("基准路径不应丢弃，Dropped=%d", d)
	}
	// 写延迟分位数：flush() 内建记录每次批量事务的落盘时延（store_dropped 同级的
	// 观测面），此处取 p50/p95/p99 入证据节。
	var jm string
	if err := st.db.QueryRow(`PRAGMA journal_mode`).Scan(&jm); err != nil {
		t.Fatalf("journal_mode: %v", err)
	}
	st.latMu.Lock()
	ls := append([]time.Duration(nil), st.flushLatencies...)
	st.latMu.Unlock()
	if len(ls) == 0 {
		t.Fatal("无 flush 时延记录")
	}
	pct := func(p float64) time.Duration {
		sorted := append([]time.Duration(nil), ls...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		return sorted[int(float64(len(sorted)-1)*p)]
	}
	throughput := float64(n) / elapsed.Seconds()
	t.Logf("10 万条写入 总耗时=%v 吞吐=%.0f 行/秒 flush 批次=%d 批规模=%.0f 行 队列=%d",
		elapsed, throughput, len(ls), float64(n)/float64(len(ls)), n+1024)
	t.Logf("单批落盘时延 p50=%v p95=%v p99=%v max=%v",
		pct(0.5), pct(0.95), pct(0.99), pct(1.0))
	t.Logf("journal_mode=%s（WAL + synchronous=NORMAL；modernc 纯 Go 驱动 + Windows）", jm)
}

// TestStore_BatchSizeOverLimitRejected（审查 nit-2）：BatchSize 超过 SQLite 变量
// 上限换算的安全行数时，装配期显式拒绝——而不是让每批 INSERT 必败后静默计丢弃。
func TestStore_BatchSizeOverLimitRejected(t *testing.T) {
	_, err := New(Config{Dir: t.TempDir(), Now: time.Now, BatchSize: maxBatchRows + 1})
	if err == nil {
		t.Fatal("超限 BatchSize 应装配期报错")
	}
	if !strings.Contains(err.Error(), "安全上限") {
		t.Fatalf("错误信息应说明上限依据: %v", err)
	}
	// 边界内可用
	st, err := New(Config{Dir: t.TempDir(), Now: time.Now, BatchSize: maxBatchRows})
	if err != nil {
		t.Fatalf("上限值应可装配: %v", err)
	}
	_ = st.Close()
}

// TestStore_FlushLatencyBounded（审查 minor-1）：flush 时延样本有界（AGENTS 禁
// 无上限缓冲）。走「写失败快速返回」路径灌样本——DROP 表后每批 INSERT 立即失败
// （仍记录时延），批量灌 9000 个事件远超上界，断言样本数封顶。
func TestStore_FlushLatencyBounded(t *testing.T) {
	dir := t.TempDir()
	st := testStore(t, dir, func(c *Config) { c.BatchSize = 1; c.FlushInterval = time.Hour })
	if _, err := st.db.Exec(`DROP TABLE requests`); err != nil {
		t.Fatalf("DROP: %v", err)
	}
	const n = 9000
	for i := 0; i < n; i++ {
		st.Handle(ev(i))
	}
	// 全部被消费：消费数 = 落批数（每批 1）且写失败全计丢弃
	if !waitUntil(func() bool { return st.Dropped() == n }) {
		t.Fatalf("灌样未全部消费：Dropped=%d", st.Dropped())
	}
	st.latMu.Lock()
	got := len(st.flushLatencies)
	st.latMu.Unlock()
	if got == 0 || got > maxFlushSamples {
		t.Fatalf("flush 时延样本数 = %d，应 >0 且 ≤ %d（有界）", got, maxFlushSamples)
	}
}
