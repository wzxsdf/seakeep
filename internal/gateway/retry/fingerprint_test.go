package retry

import (
	"sync"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.7a：客户端重试识别（01 §6.4 跨层重试治理第 2 条；口径 2/3/4 的算法面）----
// client_fingerprint = 原始请求体 SHA-256 截短 16 hex；同会话 ∧ 同指纹 ∧ 窗口内重复到达 =
// 客户端重试；在飞中的重复到达不计（并发而非重试）；空会话键不识别（如实计数）；
// 注册表有界（TTL + 封顶淘汰最旧）。时钟全程注入。

func TestFingerprintIsSHA256Prefix(t *testing.T) {
	t.Parallel()
	// 已知向量：sha256("abc") = ba7816bf…15ad；截短 16 hex。
	if got := Fingerprint([]byte("abc")); got != "ba7816bf8f01cfea" {
		t.Fatalf("Fingerprint(abc) = %q, want ba7816bf8f01cfea", got)
	}
	if got := Fingerprint(nil); got != "e3b0c44298fc1c14" {
		t.Fatalf("Fingerprint(nil) = %q, want e3b0c44298fc1c14（sha256 空串前缀）", got)
	}
	if len(Fingerprint([]byte("x"))) != 16 {
		t.Fatal("指纹长度应为 16 hex")
	}
	if Fingerprint([]byte("a")) == Fingerprint([]byte("b")) {
		t.Fatal("不同请求体指纹不得相同")
	}
	// 逐字节不同即不同——不复用「仅追加归并」的结构哈希口径（口径 2）。
	if Fingerprint([]byte("p")) == Fingerprint([]byte("p更")) {
		t.Fatal("追加内容后的请求体不得与原体同指纹")
	}
}

func TestAttemptBudget(t *testing.T) {
	t.Parallel()
	cases := []struct{ base, retries, want int }{
		{4, 0, 4}, {4, 1, 3}, {4, 2, 2}, {4, 3, 1}, {4, 9, 1}, // 下限 1
		{1, 5, 1}, {0, 0, 1}, // 基准非法时至少 1
		{4, -1, 4}, // 负重试数不放大基准
	}
	for _, tc := range cases {
		if got := AttemptBudget(tc.base, tc.retries); got != tc.want {
			t.Errorf("AttemptBudget(%d, %d) = %d, want %d", tc.base, tc.retries, got, tc.want)
		}
	}
}

func TestTrackerSequentialRetriesCountUp(t *testing.T) {
	// 顺序重复到达（上一次已结束）= 客户端重试，计数逐次 +1；上次失败上游随行带回。
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	tr := NewTracker(TrackerConfig{}, clk)
	for i := 0; i < 5; i++ {
		a := tr.Arrive("sess", "fp")
		if a.RetryCount != i {
			t.Fatalf("第 %d 次到达 RetryCount = %d, want %d", i+1, a.RetryCount, i)
		}
		if i > 0 && a.LastFailedUpstream != "up-a" {
			t.Fatalf("第 %d 次到达 LastFailedUpstream = %q, want up-a", i+1, a.LastFailedUpstream)
		}
		tr.Depart("sess", "fp", "up-a")
	}
}

func TestTrackerE3Simulation(t *testing.T) {
	// 02 验收 1 的纯算法面：客户端对同一请求连发 10 次 → 预算序列 4,3,2,1,1,1,1,1,1,1，
	// 合计 16 ≪ 上界 10×(N+1) = 40。
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	tr := NewTracker(TrackerConfig{}, clk)
	const base = DefaultMaxAttempts
	wantSeq := []int{4, 3, 2, 1, 1, 1, 1, 1, 1, 1}
	sum := 0
	for i, want := range wantSeq {
		a := tr.Arrive("sess", "fp")
		got := AttemptBudget(base, a.RetryCount)
		if got != want {
			t.Fatalf("连发第 %d 次预算 = %d, want %d（序列 %v）", i+1, got, want, wantSeq)
		}
		sum += got
		tr.Depart("sess", "fp", "up-a")
	}
	if sum != 16 {
		t.Fatalf("10 连发预算合计 = %d, want 16", sum)
	}
	if upper := 10 * base; sum >= upper {
		t.Fatalf("合计 %d 应显著小于上界 %d", sum, upper)
	}
}

func TestTrackerInFlightRepeatNotCounted(t *testing.T) {
	// 在飞中的重复到达不计为重试（并发而非重试——子 agent 并发同 prompt 的误判防线）。
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	tr := NewTracker(TrackerConfig{}, clk)
	_ = tr.Arrive("s", "fp")
	if a := tr.Arrive("s", "fp"); a.RetryCount != 0 {
		t.Fatalf("在飞重复到达 RetryCount = %d, want 0（不计为重试）", a.RetryCount)
	}
	tr.Depart("s", "fp", "")
	tr.Depart("s", "fp", "")
	// 全部结束后再次到达 → 这才是顺序重复 = 重试。
	if a := tr.Arrive("s", "fp"); a.RetryCount != 1 {
		t.Fatalf("在飞清零后的重复到达 RetryCount = %d, want 1", a.RetryCount)
	}
}

func TestTrackerWindowBoundaryAndReset(t *testing.T) {
	// 窗口边界：距上次到达恰为 Window 仍算窗口内；超过即视为新请求（计数归零、失败上游清空）。
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	tr := NewTracker(TrackerConfig{}, clk)
	_ = tr.Arrive("s", "fp")
	tr.Depart("s", "fp", "up-a")

	clk.Advance(DefaultRetryWindow) // 恰等于窗口
	a := tr.Arrive("s", "fp")
	if a.RetryCount != 1 || a.LastFailedUpstream != "up-a" {
		t.Fatalf("窗口边界 RetryCount/LastFailedUpstream = %d/%q, want 1/up-a", a.RetryCount, a.LastFailedUpstream)
	}
	tr.Depart("s", "fp", "") // 成功收尾 → 无失败上游可回避

	clk.Advance(DefaultRetryWindow + time.Second)
	a = tr.Arrive("s", "fp")
	if a.RetryCount != 0 || a.LastFailedUpstream != "" {
		t.Fatalf("窗口外 RetryCount/LastFailedUpstream = %d/%q, want 0/\"\"（视为新请求）", a.RetryCount, a.LastFailedUpstream)
	}
	if tr.Len() != 1 {
		t.Fatalf("过期条目应被复用而非堆积：Len = %d, want 1", tr.Len())
	}
}

func TestTrackerSuccessClearsFailedUpstream(t *testing.T) {
	// 最近一次结果成功 → 没有失败上游可回避（不得把陈旧失败带给下一次重复到达）。
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	tr := NewTracker(TrackerConfig{}, clk)
	_ = tr.Arrive("s", "fp")
	tr.Depart("s", "fp", "up-a") // 失败于 up-a
	_ = tr.Arrive("s", "fp")
	tr.Depart("s", "fp", "") // 成功
	if a := tr.Arrive("s", "fp"); a.LastFailedUpstream != "" {
		t.Fatalf("成功后 LastFailedUpstream = %q, want \"\"", a.LastFailedUpstream)
	}
}

func TestTrackerEmptySessionNotIdentified(t *testing.T) {
	// 空会话键不识别（口径 3）：不计数、不入表，如实记 unkeyed。
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	tr := NewTracker(TrackerConfig{}, clk)
	for i := 0; i < 3; i++ {
		if a := tr.Arrive("", "fp"); a.RetryCount != 0 || a.LastFailedUpstream != "" {
			t.Fatalf("空会话键第 %d 次到达 = %+v, want 零值", i+1, a)
		}
		tr.Depart("", "fp", "up-a") // no-op，不 panic
	}
	if tr.Len() != 0 {
		t.Fatalf("空会话键不得入表：Len = %d", tr.Len())
	}
	if tr.Unkeyed() != 3 {
		t.Fatalf("Unkeyed = %d, want 3（如实计数）", tr.Unkeyed())
	}
}

func TestTrackerBoundedEvictsOldest(t *testing.T) {
	// 注册表封顶：满时淘汰最旧（lastSeen 最早）；被淘汰者再来按新请求计，未淘汰者保留计数。
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	tr := NewTracker(TrackerConfig{MaxEntries: 3}, clk)
	for _, k := range []string{"k1", "k2", "k3"} {
		_ = tr.Arrive("s", k)
		tr.Depart("s", k, "")
		clk.Advance(time.Second)
	}
	if tr.Len() != 3 {
		t.Fatalf("Len = %d, want 3", tr.Len())
	}
	_ = tr.Arrive("s", "k4") // 插入第 4 个 → 淘汰 k1
	if tr.Len() != 3 {
		t.Fatalf("封顶后 Len = %d, want 3", tr.Len())
	}
	tr.Depart("s", "k4", "")
	// 先验未被淘汰的 k2（计数保留）——若先重插 k1，会再淘汰当前最旧的 k2。
	if a := tr.Arrive("s", "k2"); a.RetryCount != 1 {
		t.Fatalf("未被淘汰的 k2 再到达 RetryCount = %d, want 1（计数保留）", a.RetryCount)
	}
	tr.Depart("s", "k2", "")
	if a := tr.Arrive("s", "k1"); a.RetryCount != 0 {
		t.Fatalf("被淘汰的 k1 再到达 RetryCount = %d, want 0（按新请求）", a.RetryCount)
	}
	tr.Depart("s", "k1", "")
}

func TestTrackerDepartUnknownIsNoop(t *testing.T) {
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	tr := NewTracker(TrackerConfig{}, clk)
	tr.Depart("s", "never-arrived", "up-a") // 不 panic、不建条目
	if tr.Len() != 0 {
		t.Fatalf("未知键的 Depart 不得建条目：Len = %d", tr.Len())
	}
}

func TestTrackerConcurrentInFlightAllZero(t *testing.T) {
	// 100 goroutine 屏障后同时到达同一 (会话, 指纹)：第一个设 inFlight=1，其余全在飞中
	// 重复 → 全部 RetryCount=0（AGENTS：限流/退避类必须带并发测试）。
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	tr := NewTracker(TrackerConfig{}, clk)
	const g = 100
	var (
		arrived, finished sync.WaitGroup
		mu                sync.Mutex
		results           = make([]int, 0, g)
	)
	arrived.Add(g)
	finished.Add(g)
	for i := 0; i < g; i++ {
		go func() {
			defer finished.Done()
			a := tr.Arrive("s", "fp")
			mu.Lock()
			results = append(results, a.RetryCount)
			mu.Unlock()
			arrived.Done()
			arrived.Wait() // 屏障：全部 Arrive 完成之后才允许 Depart
			tr.Depart("s", "fp", "")
		}()
	}
	finished.Wait()
	if len(results) != g {
		t.Fatalf("results = %d, want %d", len(results), g)
	}
	for i, r := range results {
		if r != 0 {
			t.Fatalf("并发到达 %d 的 RetryCount = %d, want 0（在飞重复不计）", i, r)
		}
	}
}

func TestTrackerConcurrentHammer(t *testing.T) {
	// 混合并发锤（-race 门 + 有界性）：8 个键、封顶 4 → 终态表长 ≤ 4、无竞态、无 panic。
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	tr := NewTracker(TrackerConfig{MaxEntries: 4}, clk)
	var wg sync.WaitGroup
	for g := 0; g < 50; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				k := []string{"a", "b", "c", "d", "e", "f", "g", "h"}[(g+i)%8]
				a := tr.Arrive("s", k)
				if a.RetryCount < 0 {
					t.Errorf("负 RetryCount: %d", a.RetryCount)
					return
				}
				tr.Depart("s", k, "")
			}
		}(g)
	}
	wg.Wait()
	if tr.Len() > 4 {
		t.Fatalf("终态 Len = %d > 封顶 4", tr.Len())
	}
}

func TestTrackerBudgetPropertyScript(t *testing.T) {
	// 随机序列性质测试（确定性剧本）：随机推进时钟 → 窗口内重试数恰 +1、窗口外归零；
	// 预算恒在 [1, base]。剧本保证两种情形都出现（否则断言无牙）。
	clk := testutil.NewFakeClock(time.Unix(1_000_000, 0))
	tr := NewTracker(TrackerConfig{}, clk)
	rnd := testutil.NewSeqRand(0, 30, 119, 120, 121, 500, 0, 60, 130, 5) // 秒；含恰等于窗口的 120
	const base, steps = 4, 400
	wantRetries := 0
	inWindow, resets := 0, 0
	prevArrival := clk.Now()
	for i := 0; i < steps; i++ {
		clk.Advance(time.Duration(rnd.Int64N(200)) * time.Second)
		within := i > 0 && clk.Now().Sub(prevArrival) <= DefaultRetryWindow // 首次到达无「上次」，不是重试
		if within {
			wantRetries++
			inWindow++
		} else {
			wantRetries = 0
			resets++
		}
		a := tr.Arrive("s", "fp")
		if a.RetryCount != wantRetries {
			t.Fatalf("step %d（距上次 %v）: RetryCount = %d, want %d", i, clk.Now().Sub(prevArrival), a.RetryCount, wantRetries)
		}
		b := AttemptBudget(base, a.RetryCount)
		if b < 1 || b > base {
			t.Fatalf("step %d: 预算 %d 越界 [1, %d]", i, b, base)
		}
		prevArrival = clk.Now()
		tr.Depart("s", "fp", "")
	}
	if inWindow == 0 || resets == 0 {
		t.Fatalf("剧本未覆盖两种情形（inWindow=%d resets=%d），性质断言无牙", inWindow, resets)
	}
}
