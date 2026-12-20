package store

// T2.4b 读侧测试：usage 的真实 token 汇总与按模型拆分、拆分查询的走线、聚合与拆分同属
// 一个读快照（T2.3 nit-1 / T2.4a nit-2 的兑现）。固定时钟 + 固定时间窗（queries_test
// 同款手法）；并发用例的同步走 flushHook 锁步与 channel，不 sleep。

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// usageEv 构造带真实 usage 的成功请求事件（五项由入参给出）。
func usageEv(reqID uint64, model string, ts time.Time, in, out, cr, cw5, cw1 int64) telemetry.Event {
	return telemetry.Event{
		Kind: telemetry.KindRequestDone, Time: ts, ReqID: reqID,
		Method: "POST", Path: "/v1/messages", Model: model, Status: 200,
		InputTokens: in, OutputTokens: out, CacheReadTokens: cr, CacheWrite5mTokens: cw5, CacheWrite1hTokens: cw1,
	}
}

// TestQueryUsage_TokensByModel：窗口内真实 token 的合计与按模型拆分。合计 = 按模型行之和；
// 没有 usage 的行（失败请求）计入请求数、token 记 0；拆分按模型名排序；空窗是空切片。
func TestQueryUsage_TokensByModel(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, []telemetry.Event{
		usageEv(1, "glm-5.3", qDay(0, 9, 0), 100, 10, 1, 2, 3),
		usageEv(2, "glm-5.3", qDay(0, 10, 0), 200, 20, 0, 0, 0),
		usageEv(3, "glm-4.7", qDay(0, 11, 0), 50, 5, 5, 0, 0),
		qe(4, qDay(0, 11, 30), 0, 50),                             // 未达上游：没有 usage（qe 的模型是 model-1）
		usageEv(5, "glm-5.3", qDay(-1, 10, 0), 999, 999, 0, 0, 0), // 昨天：窗外
	})
	db := mustOpenReadOnly(t, dir)

	u, err := QueryUsage(db, qDay(0, 0, 0), qDay(1, 0, 0))
	if err != nil {
		t.Fatalf("QueryUsage: %v", err)
	}
	// 合计 = glm-5.3 两行 + glm-4.7 一行：输入 100+200+50、输出 10+20+5、缓存读 1+0+5、写5m 2、写1h 3
	if u.InputTokens != 350 || u.OutputTokens != 35 || u.CacheReadTokens != 6 ||
		u.CacheWrite5mTokens != 2 || u.CacheWrite1hTokens != 3 {
		t.Fatalf("真实 token 合计不符: %+v", u)
	}
	want := []UsageByModel{
		{Model: "glm-4.7", Requests: 1, InputTokens: 50, OutputTokens: 5, CacheReadTokens: 5},
		{Model: "glm-5.3", Requests: 2, InputTokens: 300, OutputTokens: 30, CacheReadTokens: 1, CacheWrite5mTokens: 2, CacheWrite1hTokens: 3},
		{Model: "model-1", Requests: 1},
	}
	if !reflect.DeepEqual(u.ByModel, want) {
		t.Fatalf("按模型拆分不符:\n got %+v\nwant %+v", u.ByModel, want)
	}
	if u.Requests != 4 {
		t.Fatalf("窗口内应 4 个请求，实际 %d", u.Requests)
	}

	// 空窗：拆分是空切片（JSON 输出 [] 而非 null），合计全 0
	empty, err := QueryUsage(db, qDay(1, 0, 0), qDay(2, 0, 0))
	if err != nil {
		t.Fatalf("QueryUsage 空窗: %v", err)
	}
	if empty.ByModel == nil || len(empty.ByModel) != 0 || empty.InputTokens != 0 || empty.OutputTokens != 0 ||
		empty.CacheReadTokens != 0 || empty.CacheWrite5mTokens != 0 || empty.CacheWrite1hTokens != 0 {
		t.Fatalf("空窗应拆分为空、合计为 0: %+v", empty)
	}
}

// TestExplain_UsageByModelPlan：按模型汇总走 ts 索引做范围扫描（分组用临时 B 树——
// ts 索引不提供模型序，这是预期代价）。同源常量，TestExplain_Plans 同款手法。
func TestExplain_UsageByModelPlan(t *testing.T) {
	dir := t.TempDir()
	seedQueryDB(t, dir, usageFixture())
	db := mustOpenReadOnly(t, dir)

	plan := explainPlan(t, db, sqlUsageByModel, 1, 2)
	if !strings.Contains(plan, "idx_requests_ts") {
		t.Fatalf("走线断言失败：plan 不含 %q\nplan:\n%s\nquery:\n%s", "idx_requests_ts", plan, sqlUsageByModel)
	}
}

// TestQueryUsage_SingleSnapshotUnderConcurrentWrites：聚合与按模型两条查询同属一个读快照。
// 写者经正常写路径持续提交，读者反复查询——每一次结果里 Σ按模型请求数都必须等于聚合
// 请求数。没有事务时两条查询各取各的快照，落在两次查询之间的提交会让两者不等。
//
// 喂入器与写者锁步（flushHook 每批通知一次）：队列不溢出、每批一次提交、总行数可控。
func TestQueryUsage_SingleSnapshotUnderConcurrentWrites(t *testing.T) {
	const batchSize, writerRows = 64, 12800 // 200 批
	dir := t.TempDir()
	st, err := New(Config{Dir: dir, Now: func() time.Time { return qNow }, BatchSize: batchSize})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	flushed := make(chan struct{}, 1)
	st.flushHook = func() { // 在首次 Handle 之前装好：写者只在 flush 里读它
		select {
		case flushed <- struct{}{}:
		default:
		}
	}
	pushed := 0
	push := func(n int) {
		for i := 0; i < n; i++ {
			// 时刻固定在窗口内且等于「现在」——保留期清理（同一时钟）碰不到它
			st.Handle(usageEv(uint64(1000+pushed+i), "writer-model", qDay(0, 12, 0), 1, 0, 0, 0, 0))
		}
		pushed += n
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		push(batchSize)
		for pushed < writerRows {
			<-flushed
			push(batchSize)
		}
	}()

	// 读者：至少 minIters 次，且期间聚合请求数至少增长 minGrowth（并发前提确实发生，
	// 不是空转通过）；截止时间是保险丝，不是同步手段。
	const minIters, minGrowth = 300, 1000
	since, until := qDay(0, 0, 0), qDay(1, 0, 0)
	db := mustOpenReadOnly(t, dir)
	deadline := time.Now().Add(30 * time.Second)
	var first, last int64
	for i := 0; ; i++ {
		u, err := QueryUsage(db, since, until)
		if err != nil {
			t.Fatalf("第 %d 次 QueryUsage: %v", i, err)
		}
		var byModel int64
		for _, m := range u.ByModel {
			byModel += m.Requests
		}
		if byModel != u.Requests {
			t.Fatalf("第 %d 次：Σ按模型请求数 %d ≠ 聚合请求数 %d——两条查询不在同一个读快照", i, byModel, u.Requests)
		}
		if i == 0 {
			first = u.Requests
		}
		last = u.Requests
		if i+1 >= minIters && last-first >= minGrowth {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("写者在 30s 内没有提交足够行（读者期间聚合请求数只增长 %d）——并发前提未成立", last-first)
		}
	}
	<-done
	if st.Dropped() != 0 {
		t.Fatalf("锁步喂入下不应有丢弃，实际 %d", st.Dropped())
	}
}
