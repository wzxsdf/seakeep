package ratelimit

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.7a：风暴抑制（01 §6.4 跨层重试治理第 3 条；口径 5 的算法面）----
// 判定：近 Window 内该上游 429（Throttle 类）占比 ≥ EnterRatio 且样本 ≥ MinSamples → 进入；
// 退出带滞回：占比 < ExitRatio（样本仍须 ≥ MinSamples）或连续 ZeroStreak 零 429。
// 执行（方案 A 放行间隔闸）：风暴期间该上游的新请求依次放行，间隔 = 窗口内 429 的
// retry-after 最小值（未观察到取 DefaultGap，封顶 MaxGap）；排队超时 → ErrQueueTimeout + hint。

var stormStart = time.Unix(1_000_000, 0)

type stormTrans struct {
	up     string
	active bool
}

// stormSpy 挂转移回调并返回快照读取器。
func stormSpy(s *Storm) func() []stormTrans {
	var (
		mu  sync.Mutex
		trs []stormTrans
	)
	s.OnTransition = func(up string, active bool) {
		mu.Lock()
		trs = append(trs, stormTrans{up, active})
		mu.Unlock()
	}
	return func() []stormTrans {
		mu.Lock()
		defer mu.Unlock()
		return append([]stormTrans(nil), trs...)
	}
}

// rec 向上游记 n 次响应。
func rec(s *Storm, up string, n int, throttle bool, retryAfter time.Duration) {
	for i := 0; i < n; i++ {
		s.Record(up, StormOutcome{Throttle: throttle, RetryAfter: retryAfter})
	}
}

type gateResult struct {
	hint time.Duration
	err  error
}

// acq 异步过闸，结果经单通道回收（审查 T3.6a major-1 的单载体纪律）。
func acq(s *Storm, up string) <-chan gateResult {
	ch := make(chan gateResult, 1)
	go func() {
		h, err := s.Acquire(context.Background(), up)
		ch <- gateResult{hint: h, err: err}
	}()
	return ch
}

func newStormT(t *testing.T, cfg StormConfig, clk *testutil.FakeClock) (*Storm, func() []stormTrans) {
	t.Helper()
	s, err := NewStorm(cfg, clk)
	if err != nil {
		t.Fatalf("NewStorm: %v", err)
	}
	return s, stormSpy(s)
}

func TestStormConfigValidate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  StormConfig
		ok   bool
	}{
		{"零值=全默认", StormConfig{}, true},
		{"窗口负数", StormConfig{Window: -time.Second}, false},
		{"样本数负数", StormConfig{MinSamples: -1}, false},
		{"进入阈值越界", StormConfig{EnterRatio: 1.5}, false},
		{"退出阈值高于进入阈值", StormConfig{EnterRatio: 0.6, ExitRatio: 0.7}, false},
		{"退出阈值等于进入阈值（无滞回，允许）", StormConfig{EnterRatio: 0.5, ExitRatio: 0.5}, true},
		{"默认间隔超过上限", StormConfig{DefaultGap: 40 * time.Second, MaxGap: 32 * time.Second}, false},
		{"排队超时负数", StormConfig{QueueTimeout: -time.Second}, false},
		{"零 429 连续期负数", StormConfig{ZeroStreak: -time.Second}, false},
	}
	for _, tc := range cases {
		err := tc.cfg.Validate()
		if tc.ok && err != nil {
			t.Errorf("%s: Validate = %v, want nil", tc.name, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s: Validate = nil, want error", tc.name)
		}
	}
	// 构造期校验：非法配置不产生实例。
	if _, err := NewStorm(StormConfig{Window: -time.Second}, testutil.NewFakeClock(stormStart)); err == nil {
		t.Fatal("非法配置的 NewStorm 应报错")
	}
}

func TestStormDefaultConfig(t *testing.T) {
	t.Parallel()
	d := DefaultStormConfig()
	if d.Window != 60*time.Second || d.MinSamples != 20 || d.EnterRatio != 0.5 || d.ExitRatio != 0.3 ||
		d.ZeroStreak != 30*time.Second || d.DefaultGap != 500*time.Millisecond || d.MaxGap != 32*time.Second {
		t.Fatalf("默认值与口径 5 不符: %+v", d)
	}
	if d.QueueTimeout != Defaults().QueueTimeout {
		t.Fatalf("排队超时应复用 Defaults().QueueTimeout: %v vs %v", d.QueueTimeout, Defaults().QueueTimeout)
	}
	if err := d.Validate(); err != nil {
		t.Fatalf("默认配置必须自洽: %v", err)
	}
}

func TestStormEnterAtThreshold(t *testing.T) {
	// 恰在阈值上进入：20 样本、10 次 429 = 占比 0.5（≥）；转移回调恰一次。
	s, trans := newStormT(t, StormConfig{}, testutil.NewFakeClock(stormStart))
	rec(s, "up", 10, true, 2*time.Second)
	if s.Active("up") {
		t.Fatal("样本不足 20 时不得进入")
	}
	rec(s, "up", 10, false, 0)
	if !s.Active("up") {
		t.Fatal("20 样本、占比 0.5 应进入风暴模式")
	}
	if got := trans(); len(got) != 1 || got[0].up != "up" || !got[0].active {
		t.Fatalf("转移记录 = %+v, want 恰一次 (up, true)", got)
	}
}

func TestStormQuotaAndNon429NotThrottle(t *testing.T) {
	// 只有 Throttle 类计入分子：Quota/成功/5xx（调用方分类后 Throttle=false）不算 429 风暴。
	s, _ := newStormT(t, StormConfig{}, testutil.NewFakeClock(stormStart))
	rec(s, "up", 40, false, 0)
	if s.Active("up") {
		t.Fatal("零 Throttle 记录不得进入风暴模式")
	}
}

func TestStormHysteresisBandKeepsActive(t *testing.T) {
	// 滞回带：占比落在 [ExitRatio, EnterRatio) 时保持现状——已进入的不退出、未进入的不进入。
	s, trans := newStormT(t, StormConfig{}, testutil.NewFakeClock(stormStart))
	rec(s, "up", 11, true, 0)
	rec(s, "up", 9, false, 0) // 11/20 = 0.55 → 进入
	rec(s, "up", 8, false, 0) // 11/28 ≈ 0.393：在滞回带内 → 保持
	if !s.Active("up") {
		t.Fatal("占比 0.39 落在滞回带内，应保持风暴模式")
	}
	if got := trans(); len(got) != 1 {
		t.Fatalf("滞回带内不应有额外转移: %+v", got)
	}

	s2, _ := newStormT(t, StormConfig{}, testutil.NewFakeClock(stormStart))
	rec(s2, "up", 8, true, 0)
	rec(s2, "up", 14, false, 0) // 8/22 ≈ 0.36：在滞回带内 → 未进入则不进入
	if s2.Active("up") {
		t.Fatal("占比 0.36 低于进入阈值，不得进入")
	}
}

func TestStormExitByRatio(t *testing.T) {
	s, trans := newStormT(t, StormConfig{}, testutil.NewFakeClock(stormStart))
	rec(s, "up", 11, true, 0)
	rec(s, "up", 9, false, 0)  // 进入
	rec(s, "up", 20, false, 0) // 11/40 = 0.275 < 0.3 → 退出
	if s.Active("up") {
		t.Fatal("占比跌破退出阈值应退出风暴模式")
	}
	got := trans()
	if len(got) != 2 || got[1].active {
		t.Fatalf("转移记录 = %+v, want [(up,true),(up,false)]", got)
	}
	rec(s, "up", 10, false, 0) // 11/50 = 0.22 < 0.5 → 不再进入
	if got := trans(); len(got) != 2 {
		t.Fatalf("退出后占比仍低于进入阈值，不应再进入: %+v", got)
	}
}

func TestStormExitByZeroStreakOnRecord(t *testing.T) {
	clk := testutil.NewFakeClock(stormStart)
	s, trans := newStormT(t, StormConfig{}, clk)
	rec(s, "up", 20, true, 0) // 进入
	clk.Advance(31 * time.Second)
	rec(s, "up", 1, false, 0) // 连续 31s 零 429 → 记账路径退出
	if s.Active("up") {
		t.Fatal("连续 30s 以上零 429 应退出（记账路径）")
	}
	if got := trans(); len(got) != 2 || got[1].active {
		t.Fatalf("转移记录 = %+v, want 恰一次进入 + 一次退出", got)
	}
}

func TestStormExitByZeroStreakLazy(t *testing.T) {
	// 惰性评估：流量停了也要能退出——Active() 以注入时钟的当下判定零 429 连续期。
	clk := testutil.NewFakeClock(stormStart)
	s, trans := newStormT(t, StormConfig{}, clk)
	rec(s, "up", 20, true, 0)
	clk.Advance(29 * time.Second)
	if !s.Active("up") {
		t.Fatal("29s < 30s，应仍在风暴模式")
	}
	clk.Advance(time.Second)
	if s.Active("up") {
		t.Fatal("30s 零 429 应惰性退出")
	}
	if got := trans(); len(got) != 2 || got[1].active {
		t.Fatalf("转移记录 = %+v, want 进入 + 惰性退出", got)
	}
	// 幂等：重复查询不重复触发转移。
	_ = s.Active("up")
	if got := trans(); len(got) != 2 {
		t.Fatalf("重复 Active() 不得重复触发转移: %+v", got)
	}
}

func TestStormWindowSlidesOut(t *testing.T) {
	// 秒桶窗口滑出：60s 前的 429 不再计入——旧账不得让上游永远背着风暴标记。
	clk := testutil.NewFakeClock(stormStart)
	s, trans := newStormT(t, StormConfig{}, clk)
	rec(s, "up", 20, true, 0) // 进入
	clk.Advance(40 * time.Second)
	rec(s, "up", 1, true, 0)      // 连续期重置；窗口 21/21
	clk.Advance(22 * time.Second) // t+62：最早 20 次 429 滑出窗口
	rec(s, "up", 1, false, 0)     // 窗口：2 样本、1 次 429
	if !s.Active("up") {
		t.Fatal("窗口内 1/2 = 0.5，应仍在风暴模式")
	}
	rec(s, "up", 20, false, 0) // 窗口：22 样本、1 次 429 ≈ 0.045 → 若旧账仍在则为 21/42 = 0.5
	if s.Active("up") {
		t.Fatal("滑出窗口的旧 429 仍被计入（21/42=0.5 未退出）——窗口未滑动")
	}
	if got := trans(); len(got) != 2 || got[1].active {
		t.Fatalf("转移记录 = %+v, want 进入 + 退出", got)
	}
}

func TestStormPerUpstreamIsolation(t *testing.T) {
	clk := testutil.NewFakeClock(stormStart)
	s, _ := newStormT(t, StormConfig{}, clk)
	rec(s, "up1", 20, true, 0)
	if !s.Active("up1") || s.Active("up2") || s.Active("never-seen") {
		t.Fatalf("上游隔离破：up1=%v up2=%v", s.Active("up1"), s.Active("up2"))
	}
	// up2 未进入风暴：过闸即时、无间隔。
	for i := 0; i < 3; i++ {
		if h, err := s.Acquire(context.Background(), "up2"); err != nil || h != 0 {
			t.Fatalf("up2 过闸 = %v/%v, want 0/nil", h, err)
		}
	}
}

func enterStormWithGap(t *testing.T, clk *testutil.FakeClock, retryAfter time.Duration, cfg StormConfig) *Storm {
	t.Helper()
	s, _ := newStormT(t, cfg, clk)
	rec(s, "up", 20, true, retryAfter)
	if !s.Active("up") {
		t.Fatal("前置：应已进入风暴模式")
	}
	return s
}

func TestStormGateSpacing(t *testing.T) {
	// 放行间隔 = 窗口内 429 的 retry-after 最小值（2s 与 5s 取 2s）。
	clk := testutil.NewFakeClock(stormStart)
	s, _ := newStormT(t, StormConfig{}, clk)
	rec(s, "up", 10, true, 5*time.Second)
	rec(s, "up", 10, true, 2*time.Second)
	if !s.Active("up") {
		t.Fatal("前置：应已进入风暴模式")
	}
	if h, err := s.Acquire(context.Background(), "up"); err != nil || h != 0 {
		t.Fatalf("首个过闸 = %v/%v, want 0/nil", h, err)
	}

	// 第二个须等 2s：定时器注册 → 推进 2s → 放行。
	r2 := acq(s, "up")
	waitTimerRegistered(t, clk)
	select {
	case got := <-r2:
		t.Fatalf("未到放行间隔即过闸: %+v", got)
	default:
	}
	clk.Advance(2 * time.Second)
	if got := <-r2; got.err != nil {
		t.Fatalf("推进 2s 后应放行: %v", got.err)
	}

	// 第三个：再过 1s 时仍差 1s（nextAllowed = t0+4s）→ 推进 1s 放行。
	clk.Advance(time.Second)
	r3 := acq(s, "up")
	waitTimerRegistered(t, clk)
	clk.Advance(time.Second)
	if got := <-r3; got.err != nil {
		t.Fatalf("累计 4s 后应放行: %v", got.err)
	}
}

func TestStormGateTimeout(t *testing.T) {
	// 排队超时：所需等待超过 QueueTimeout → 立即 ErrQueueTimeout，hint = 所需等待。
	clk := testutil.NewFakeClock(stormStart)
	s := enterStormWithGap(t, clk, 2*time.Second, StormConfig{QueueTimeout: time.Second})
	if _, err := s.Acquire(context.Background(), "up"); err != nil {
		t.Fatalf("首个过闸: %v", err)
	}
	h, err := s.Acquire(context.Background(), "up")
	if !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("第二个过闸 err = %v, want ErrQueueTimeout", err)
	}
	if h != 2*time.Second {
		t.Fatalf("超时 hint = %v, want 2s（所需等待）", h)
	}
	if n := clk.PendingTimers(); n != 0 {
		t.Fatalf("超时即拒的路径不得挂定时器: %d", n)
	}
}

func TestStormGateDefaultGapAndCap(t *testing.T) {
	// 未观察到 retry-after → DefaultGap 500ms；超过 MaxGap → 封顶 32s。
	clk := testutil.NewFakeClock(stormStart)
	s := enterStormWithGap(t, clk, 0, StormConfig{})
	if _, err := s.Acquire(context.Background(), "up"); err != nil {
		t.Fatalf("首个过闸: %v", err)
	}
	r := acq(s, "up")
	waitTimerRegistered(t, clk)
	clk.Advance(500 * time.Millisecond)
	if got := <-r; got.err != nil {
		t.Fatalf("默认间隔 500ms 后应放行: %v", got.err)
	}

	clk2 := testutil.NewFakeClock(stormStart)
	s2 := enterStormWithGap(t, clk2, 60*time.Second, StormConfig{})
	if _, err := s2.Acquire(context.Background(), "up"); err != nil {
		t.Fatalf("首个过闸: %v", err)
	}
	h, err := s2.Acquire(context.Background(), "up")
	if !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("第二个过闸 err = %v, want ErrQueueTimeout（等待 32s > 排队 10s）", err)
	}
	if h != 32*time.Second {
		t.Fatalf("hint = %v, want 32s（60s 封顶到 MaxGap）", h)
	}
}

func TestStormGateCtxCancelled(t *testing.T) {
	clk := testutil.NewFakeClock(stormStart)
	s := enterStormWithGap(t, clk, 2*time.Second, StormConfig{})
	if _, err := s.Acquire(context.Background(), "up"); err != nil {
		t.Fatalf("首个过闸: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if h, err := s.Acquire(ctx, "up"); !errors.Is(err, context.Canceled) || h != 0 {
		t.Fatalf("已取消 ctx 的过闸 = %v/%v, want 0/context.Canceled", h, err)
	}
}

func TestStormGateOffAfterExit(t *testing.T) {
	// 退出风暴后过闸即时——即便 nextAllowed 还在未来（闸随模式关闭）。
	clk := testutil.NewFakeClock(stormStart)
	s, _ := newStormT(t, StormConfig{}, clk)
	rec(s, "up", 11, true, 2*time.Second)
	rec(s, "up", 9, false, 0) // 进入
	if _, err := s.Acquire(context.Background(), "up"); err != nil {
		t.Fatalf("首个过闸: %v", err)
	}
	rec(s, "up", 20, false, 0) // 11/40 → 退出
	if h, err := s.Acquire(context.Background(), "up"); err != nil || h != 0 {
		t.Fatalf("退出后过闸 = %v/%v, want 0/nil", h, err)
	}
	if n := clk.PendingTimers(); n != 0 {
		t.Fatalf("退出后不应挂定时器: %d", n)
	}
}

func TestStormConcurrentRace(t *testing.T) {
	// 并发安全（-race 门）：50 goroutine 交叉记账 + 查询 + 过闸（真实等待——主线程持续推进
	// 假时钟让放行闸的等待者醒来；轮询 + 截止，闸若死锁则 10s 出红而非挂死）。
	clk := testutil.NewFakeClock(stormStart)
	s, _ := newStormT(t, StormConfig{}, clk)
	ups := []string{"a", "b", "c"}
	var wg sync.WaitGroup
	for g := 0; g < 50; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				up := ups[(g+i)%3]
				s.Record(up, StormOutcome{Throttle: (g+i)%2 == 0, RetryAfter: 0})
				_ = s.Active(up)
				if _, err := s.Acquire(context.Background(), up); err != nil && !errors.Is(err, ErrQueueTimeout) {
					// 排队超时是设计内结果：50 个并发抢同一把 500ms 间隔的闸，队尾深度 > 20 即超 10s。
					t.Errorf("过闸出现预期外错误: %v", err)
					return
				}
			}
		}(g)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case <-done:
			return
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("并发锤 10s 未收敛（放行闸疑似死锁）")
		}
		clk.Advance(time.Second)
		time.Sleep(time.Millisecond)
	}
}
