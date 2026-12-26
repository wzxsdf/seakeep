package circuit

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.4：熔断器（01 §6.5，口径全按建议值拍定 2026-12-27）----
// 时间全部注入 FakeClock：逐请求推进 1s 使事件落不同秒桶（窗口 60s）；
// 断言一律从注入剧本推导，无真实等待。

var base = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

// newBreaker 构造被测熔断器；mut 为 nil 用默认配置。transitions 收集转移事件
// （OnTransition 在调用方 goroutine 同步回调——测试里无并发写，直接 append）。
func newBreaker(t *testing.T, clk *testutil.FakeClock, mut func(*Config)) (*Breaker, *[]Transition) {
	t.Helper()
	cfg := Defaults()
	if mut != nil {
		mut(&cfg)
	}
	var trans []Transition
	b := New(cfg, clk)
	b.OnTransition = func(tr Transition) { trans = append(trans, tr) }
	return b, &trans
}

// attempt 模拟一次 attempt：Allow → 「上游调用」→ Record。
func attempt(b *Breaker, class anthropic.Class) error {
	if err := b.Allow(); err != nil {
		return err
	}
	b.Record(class)
	return nil
}

// 验收 2：窗口内请求数未达 min_requests 时不会误开——即便失败率 100%。
func TestClosedStaysBelowMinRequests(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	b, trans := newBreaker(t, clk, nil) // 默认：min_requests=20, ratio=0.5, window=60s
	for i := 0; i < 19; i++ {
		if err := attempt(b, anthropic.ClassTransient); err != nil {
			t.Fatalf("第 %d 次（total=%d<20）不应被拒: %v", i+1, i+1, err)
		}
		clk.Advance(time.Second)
	}
	if got := b.State(); got != StateClosed {
		t.Fatalf("19 次 100%% 失败仍应 closed, got %v", got)
	}
	if len(*trans) != 0 {
		t.Fatalf("不应有转移事件: %v", *trans)
	}
}

// 口径 2 的另一半：Fatal/Capability/Auth 计请求**不计失败**（01 §6.5）——
// total 达到 min_requests 而真失败率低于门槛时不得打开。
func TestNonTransientFailuresNotCounted(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	b, _ := newBreaker(t, clk, nil)
	for i := 0; i < 5; i++ { // 真失败 5 个（Transient）
		_ = attempt(b, anthropic.ClassTransient)
		clk.Advance(time.Second)
	}
	for i := 0; i < 20; i++ { // Fatal 计请求不计失败——total 破 20 也不得开
		_ = attempt(b, anthropic.ClassFatal)
		clk.Advance(time.Second)
	}
	for i := 0; i < 4; i++ {
		_ = attempt(b, anthropic.ClassNone)
		clk.Advance(time.Second)
	}
	if got := b.State(); got != StateClosed {
		t.Fatalf("真失败率 5/29 < 0.5 应保持 closed, got %v", got)
	}
	_ = attempt(b, anthropic.ClassTransient) // 真失败率 6/30 = 0.2，仍低于门槛
	if got := b.State(); got != StateClosed {
		t.Fatalf("6/30 < 0.5 应保持 closed, got %v", got)
	}
}

// fill 的零值语义：全零配置与 Defaults 等价（装配期未显式配置即全默认）。
func TestFillZeroConfigEqualsDefaults(t *testing.T) {
	if got := (Config{}).fill(); got != Defaults() {
		t.Fatalf("零值 fill = %+v, want %+v", got, Defaults())
	}
}

// 打开条件两条同时满足（min_requests ∧ failure_ratio）：第 20 个失败触发打开；
// ErrOpen.RetryAfter = 首次打开时长 15s；转移事件恰一条 Closed→Open。
func TestOpensWhenBothThresholdsMet(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	b, trans := newBreaker(t, clk, nil)
	for i := 0; i < 9; i++ { // 9 失败 + 10 成功 = 19 total（ratio 0.9 失败？不——9/19<0.5）
		if err := attempt(b, anthropic.ClassTransient); err != nil {
			t.Fatalf("预热期被拒: %v", err)
		}
		clk.Advance(time.Second)
	}
	for i := 0; i < 10; i++ {
		if err := attempt(b, anthropic.ClassNone); err != nil {
			t.Fatalf("成功请求被拒: %v", err)
		}
		clk.Advance(time.Second)
	}
	if got := b.State(); got != StateClosed {
		t.Fatalf("total=19 未达门槛应仍 closed: %v", got)
	}
	// 第 20 个失败：total=20、failures=10 → ratio 0.5 达标 → 打开。「打开」发生在
	// Record 内——本次 attempt 的 Allow 已放行，拒流从下一次 Allow 起体现。
	if err := attempt(b, anthropic.ClassTransient); err != nil {
		t.Fatalf("触发打开的这次 attempt 自身不应被拒: %v", err)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("第 20 个失败后应 open, got %v", got)
	}
	tr := *trans
	if len(tr) != 1 || tr[0].From != StateClosed || tr[0].To != StateOpen {
		t.Fatalf("转移事件 = %v, want 恰一条 Closed→Open", tr)
	}
	if tr[0].OpenFor != 15*time.Second {
		t.Fatalf("转移事件 OpenFor = %v, want 15s", tr[0].OpenFor)
	}
	err := attempt(b, anthropic.ClassTransient) // 打开后的下一次 Allow 被拒
	var eo *ErrOpen
	if !errors.As(err, &eo) {
		t.Fatalf("被拒应返回 *ErrOpen: %v", err)
	}
	if eo.RetryAfter != 15*time.Second {
		t.Fatalf("首次打开时长 RetryAfter = %v, want 15s", eo.RetryAfter)
	}
	if msg := eo.Error(); !strings.Contains(msg, "熔断打开") {
		t.Fatalf("ErrOpen 消息应可读（含「熔断打开」）: %q", msg)
	}
}

// 冷却到期 → 半开放行恰好 Probes=3 个探测名额，第 4 个拒；转移事件 Open→HalfOpen。
func TestOpenExpiresToHalfOpenWithProbeQuota(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	b, trans := newBreaker(t, clk, nil)
	for i := 0; i < 20; i++ {
		_ = attempt(b, anthropic.ClassTransient)
		clk.Advance(time.Second)
	}
	if b.State() != StateOpen {
		t.Fatalf("预热应已打开: %v", b.State())
	}
	clk.Advance(15 * time.Second) // 冷却到期
	if err := b.Allow(); err != nil {
		t.Fatalf("到期后第一个探测应放行: %v", err)
	}
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("应 half_open, got %v", got)
	}
	for i := 0; i < 2; i++ {
		if err := b.Allow(); err != nil {
			t.Fatalf("探测名额 %d/3 应放行: %v", i+2, err)
		}
	}
	if err := b.Allow(); err == nil {
		t.Fatal("3 个探测名额发完应拒（半开不放行正常流量）")
	}
	tr := *trans
	if len(tr) != 2 || tr[1].From != StateOpen || tr[1].To != StateHalfOpen {
		t.Fatalf("转移事件 = %v, want [Closed→Open, Open→HalfOpen]", tr)
	}
}

// 半开探测任一失败 → 立即重开，打开时长翻倍（15s→30s，封顶前）；
// 重开期内 advance 15s 仍在冷却，满 30s 才再次半开。
func TestProbeFailureReopensWithDoubledOpenFor(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	b, trans := newBreaker(t, clk, nil)
	for i := 0; i < 20; i++ {
		_ = attempt(b, anthropic.ClassTransient)
		clk.Advance(time.Second)
	}
	clk.Advance(15 * time.Second)
	if err := b.Allow(); err != nil {
		t.Fatalf("首次半开放行: %v", err)
	}
	b.Record(anthropic.ClassTransient) // 探测失败 → 立即重开
	if got := b.State(); got != StateOpen {
		t.Fatalf("探测失败应立即重开, got %v", got)
	}
	if err := b.Allow(); err == nil {
		t.Fatal("重开期内应拒")
	}
	err := b.Allow()
	var eo *ErrOpen
	if !errors.As(err, &eo) {
		t.Fatalf("应返回 *ErrOpen: %v", err)
	}
	_ = eo
	clk.Advance(15 * time.Second) // 只推进旧时长的一半——仍应拒（新时长 30s）
	if err := b.Allow(); err == nil {
		t.Fatal("15s < 翻倍后的 30s，应仍在冷却")
	}
	clk.Advance(15 * time.Second) // 累计 30s
	if err := b.Allow(); err != nil {
		t.Fatalf("满 30s 应再次半开放行: %v", err)
	}
	// 转移序列：C→O（trip）、O→H（首次半开）、H→O（重开 30s）、O→H（本次半开——
	// 本次 Allow 消耗了一个探测名额并发出的转移）。重开断言取第三条。
	tr := *trans
	if len(tr) != 4 {
		t.Fatalf("转移事件 = %v, want 4 条", tr)
	}
	reopen := tr[2]
	if reopen.From != StateHalfOpen || reopen.To != StateOpen || reopen.OpenFor != 30*time.Second {
		t.Fatalf("重开转移 = %+v, want HalfOpen→Open OpenFor=30s", reopen)
	}
}

// 3 个探测全部成功 → 关闭；窗口重置（关闭后立即重新累计，min_requests 重新数）；
// 打开时长也重置回 15s（下一轮打开不为历史翻倍买单）。
func TestProbesSuccessClosesAndResets(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	b, trans := newBreaker(t, clk, nil)
	for i := 0; i < 20; i++ {
		_ = attempt(b, anthropic.ClassTransient)
		clk.Advance(time.Second)
	}
	clk.Advance(15 * time.Second)
	for i := 0; i < 3; i++ {
		if err := b.Allow(); err != nil {
			t.Fatalf("探测 %d 放行: %v", i+1, err)
		}
		b.Record(anthropic.ClassNone) // 探测成功
	}
	if got := b.State(); got != StateClosed {
		t.Fatalf("3 探测全成应关闭, got %v", got)
	}
	tr := *trans
	last := tr[len(tr)-1]
	if last.From != StateHalfOpen || last.To != StateClosed {
		t.Fatalf("末条转移 = %+v, want HalfOpen→Closed", last)
	}
	// 窗口已重置：即便立刻 100% 失败，也要重新攒满 min_requests 才开。
	for i := 0; i < 19; i++ {
		if err := attempt(b, anthropic.ClassTransient); err != nil {
			t.Fatalf("重置后第 %d 次不应被拒: %v", i+1, err)
		}
		clk.Advance(time.Second)
	}
	if got := b.State(); got != StateClosed {
		t.Fatalf("窗口重置后 19 次失败不应打开, got %v", got)
	}
	// 打开时长已重置：再次打开时 RetryAfter 应回 15s（不是累积翻倍值）。
	// 打开发生在第 20 个 Record 内，拒流从下一次 Allow 起体现。
	if err := attempt(b, anthropic.ClassTransient); err != nil {
		t.Fatalf("触发打开的 attempt 自身不应被拒: %v", err)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("重置后第 20 次失败应再次打开, got %v", got)
	}
	err := attempt(b, anthropic.ClassTransient)
	var eo *ErrOpen
	if !errors.As(err, &eo) || eo.RetryAfter != 15*time.Second {
		t.Fatalf("重置后首次打开 RetryAfter = %v, want 15s", eo)
	}
}

// 连续重开指数增长封顶 5 min：15→30→60→120→240→300（cap）。
func TestReopenDoublingCapsAtMaxOpen(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	b, _ := newBreaker(t, clk, nil)
	for i := 0; i < 20; i++ {
		_ = attempt(b, anthropic.ClassTransient)
		clk.Advance(time.Second)
	}
	want := []int{30, 60, 120, 240, 300, 300} // 每次重开后的打开时长（秒）
	for cycle, w := range want {
		clk.Advance(currentOpenForOf(t, b)) // 推进当前打开时长 → 半开
		if err := b.Allow(); err != nil {
			t.Fatalf("第 %d 轮半开放行: %v", cycle+1, err)
		}
		b.Record(anthropic.ClassTransient) // 探测失败 → 重开
		err := b.Allow()
		var eo *ErrOpen
		if !errors.As(err, &eo) {
			t.Fatalf("第 %d 轮重开后应拒: %v", cycle+1, err)
		}
		if got := eo.RetryAfter; got != time.Duration(w)*time.Second {
			t.Fatalf("第 %d 轮打开时长 = %v, want %vs", cycle+1, got, w)
		}
	}
}

// currentOpenForOf 读当前打开时长（测试辅助：从 Allow 的拒绝信息取会绕过 open 态判定，
// 这里直接经一次「到期探测」观察——由调用方保证当前处于 open 且未到期前调用）。
func currentOpenForOf(t *testing.T, b *Breaker) time.Duration {
	t.Helper()
	return b.openForForTest()
}

// 验收 1：100 goroutine 并发下的状态转移无竞态（-race），转移用原子操作。
// 不变量：每次 Allow 恰有一个结果（放行/拒）且 total == 放行数 + 拒数；终态合法。
func TestConcurrent100GoroutinesNoRace(t *testing.T) {
	b := New(Defaults(), nil) // nil clock = 真实时钟（并发验收不依赖确定性剧本）
	var allowed, rejected atomic.Int64
	const workers = 100
	const iters = 50
	var wg sync.WaitGroup
	classes := []anthropic.Class{anthropic.ClassTransient, anthropic.ClassCapacity, anthropic.ClassNone}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				class := classes[(id+i)%len(classes)]
				if err := b.Allow(); err != nil {
					var eo *ErrOpen
					if !errors.As(err, &eo) {
						panic("非 ErrOpen 的拒绝：" + err.Error())
					}
					rejected.Add(1)
					continue
				}
				allowed.Add(1)
				b.Record(class)
			}
		}(w)
	}
	wg.Wait()
	if got := allowed.Load() + rejected.Load(); got != workers*iters {
		t.Fatalf("Allow 结果数 = %d, want %d（恰一结果不变量）", got, workers*iters)
	}
	switch b.State() {
	case StateClosed, StateOpen, StateHalfOpen:
	default:
		t.Fatalf("终态非法: %v", b.State())
	}
	if b.Rejected() != rejected.Load() {
		t.Fatalf("Rejected() = %d, want %d", b.Rejected(), rejected.Load())
	}
}

// 验收 5：随机故障序列下，「熔断打开期间」的上游错误率显著高于「关闭期间」——
// 熔断状态必须是对真实上游健康的有效预测。剧本注入（SeqRand）：400 连续失败 +
// 400 连续成功 ×3 轮（确定性剧本，非统计抽样）；判定线从剧本推导（见断言处注释）。
// MaxOpen 收紧为 20s：探测节奏被封顶在 ~每 20s 一次，否则翻倍 schedule 会把
// 探测推进到下一个健康段（40~60s 的失败段短于 30/60/120s 的打开时长）。
func TestPropertyFailureRateSeparation(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	cfg := Defaults()
	cfg.MaxOpen = 20 * time.Second
	b := New(cfg, clk)
	var script []int64
	for round := 0; round < 3; round++ {
		for i := 0; i < 400; i++ {
			script = append(script, 0) // 0 → 失败
		}
		for i := 0; i < 400; i++ {
			script = append(script, 1) // 1 → 成功
		}
	}
	r := testutil.NewSeqRand(script...)
	var (
		openContacts, openFails     int
		closedContacts, closedFails int
	)
	for range script {
		outcome := r.Int64N(2)
		clk.Advance(time.Second)
		if err := b.Allow(); err != nil {
			continue // 被拒：不触上游，不计入「上游错误率」分母
		}
		st := b.State()
		fail := outcome == 0
		b.Record(map[bool]anthropic.Class{true: anthropic.ClassTransient, false: anthropic.ClassNone}[fail])
		switch st {
		case StateOpen, StateHalfOpen:
			openContacts++
			if fail {
				openFails++
			}
		default:
			closedContacts++
			if fail {
				closedFails++
			}
		}
	}
	if openContacts == 0 || closedContacts == 0 {
		t.Fatalf("样本不足: open=%d closed=%d", openContacts, closedContacts)
	}
	// 判定线从剧本推导（非统计断言）：打开态接触 = 探测——失败段 400s 内探测节奏
	// ~每 20s（MaxOpen 封顶）→ 每 episode 约 18~19 个全败探测，段尾越界进健康段的
	// 成功探测每 episode 至多 3 个（名额 3）→ 下界 18/(18+3) ≈ 0.86，断言取 0.75
	// 留窗口稀释（trip 延迟 ~1 桶宽）的余量；关闭态接触 = trip 前的 ~20 个失败 +
	// 健康段全部 → 上界 20/(3×400) 量级，断言取 0.20。
	if got := float64(openFails) / float64(openContacts); got < 0.75 {
		t.Fatalf("打开期上游错误率 = %.2f (%d/%d), want ≥0.75", got, openFails, openContacts)
	}
	if got := float64(closedFails) / float64(closedContacts); got > 0.2 {
		t.Fatalf("关闭期上游错误率 = %.2f (%d/%d), want ≤0.20", got, closedFails, closedContacts)
	}
}
