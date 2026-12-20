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
// 读者每轮喂一批（16 行 = BatchSize，写者随即整批提交）再立刻查询——写者的提交与三条
// 查询并发。每一次结果里 Σ按模型请求数都必须等于聚合请求数；没有事务时两条查询各取
// 各的快照，落在两次查询之间的提交会让两者不等。
//
// 规模刻意很小（32 轮 × 16 行）：-race 下 modernc 扫一行要几十微秒，窗口里的行数一多
// 每次查询就是几百毫秒（探针实测 6k 行 ≈ 650ms）。喂下一批之前先等上一批开始落盘
// （flushHook）：队列里最多一批在途，Handle 不会丢。
func TestQueryUsage_SingleSnapshotUnderConcurrentWrites(t *testing.T) {
	const iters, batchSize = 32, 16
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
	since, until := qDay(0, 0, 0), qDay(1, 0, 0)
	db := mustOpenReadOnly(t, dir)
	var first, last int64
	for i := 0; i < iters; i++ {
		if i > 0 {
			select {
			case <-flushed:
			case <-time.After(5 * time.Second): // 保险丝：装置失效就明确报出来，不挂到包超时
				t.Fatal("写者 5s 内没有开始落盘上一批——测试装置失效")
			}
		}
		for n := 0; n < batchSize; n++ {
			// 时刻固定在窗口内且等于「现在」——保留期清理（同一时钟）碰不到它
			st.Handle(usageEv(uint64(1000+i*batchSize+n), "writer-model", qDay(0, 12, 0), 1, 0, 0, 0, 0))
		}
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
	}
	// 并发前提确实发生：末轮查询时除最后两批（一批在写、一批刚喂）外全部已提交，
	// 首轮至多只含第一批——聚合请求数至少增长 (iters-3) 批。
	if last-first < int64(batchSize*(iters-3)) {
		t.Fatalf("聚合请求数只增长 %d（期望 ≥ %d）——写者没有与查询并发", last-first, batchSize*(iters-3))
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if st.Dropped() != 0 {
		t.Fatalf("锁步喂入下不应有丢弃，实际 %d", st.Dropped())
	}
}
