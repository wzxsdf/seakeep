package retry

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/retrypolicy"
	retrylib "github.com/sethvargo/go-retry"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// 验收 4：与 sethvargo/go-retry、failsafe-go 在相同错误序列下，尝试次数与等待时长一致（对照测试）。
// 口径（拍板口径 4）：对照在确定性序列（固定延迟、无抖动）上进行，要求完全一致；
// 全抖动的分布不进对照（验收 1 覆盖）。对照库只在 _test.go（ADR-0007）。

// sethvargo v0.7.0 的 Backoff 是 attempt → duration 的纯函数、无默认抖动，可精确对齐：
// NewExponential(base) → base·2^attempt；WithCappedDuration(cap) → min(cap, ·)——
// 与本实现 UpperBound 同一公式。attempt 语义同为「已重试次数，从 0 计」。
//
// 差异点（ADR-0007 注释义务）：sethvargo v0.7.0 没有总时长预算包装（注释明确指路
// context.WithTimeout），其 WithFullJitter 的随机源（math/rand/v2 顶层）也不可注入——
// 因此预算维度由 failsafe-go 对照 + 验收 3（假时钟精确语义）覆盖，sethvargo 只对照
// 延迟序列与 attempt 上限。
func TestCompareSethvargoExactSequence(t *testing.T) {
	const (
		base        = 500 * time.Millisecond
		capD        = 32 * time.Second
		maxAttempts = 4 // 口径 2：总尝试数（含首次），重试等待最多 3 次
	)

	b := retrylib.NewExponential(base)
	b = retrylib.WithCappedDuration(capD, b)
	b = retrylib.WithMaxRetries(uint64(maxAttempts-1), b)

	var theirs []time.Duration
	for attempt := uint64(0); ; attempt++ {
		d, stop := b(attempt)
		if stop {
			break
		}
		theirs = append(theirs, d)
	}

	ours := NewBackoff(base, capD, nil)
	if len(theirs) != maxAttempts-1 {
		t.Fatalf("对照库等待次数 = %d, want %d", len(theirs), maxAttempts-1)
	}
	for i, w := range theirs {
		if got := ours.UpperBound(i); got != w {
			t.Fatalf("等待序列[%d] = %v, 对照库 = %v（应完全一致）", i, got, w)
		}
	}

	// attempt 上限对齐：对照库在 attempt 3 处停（0/1/2 发出等待）；本实现第 4 次 Decide 停。
	cfg := Defaults()
	cfg.Clock = testutil.NewFakeClock(factsNow)
	cfg.Rand = testutil.NewSeqRand(0)
	p, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for i := 0; i < maxAttempts-1; i++ {
		if d := p.Decide(Facts{Class: anthropic.ClassTransient}); !d.Retry {
			t.Fatalf("第 %d 次决策应重试", i+1)
		}
	}
	if d := p.Decide(Facts{Class: anthropic.ClassTransient}); d.Retry || d.Stop != StopAttemptsExhausted {
		t.Fatalf("本实现应在第 %d 次决策停（对齐对照库 attempt %d）, got {Retry:%v Stop:%q}",
			maxAttempts, maxAttempts-1, d.Retry, d.Stop)
	}
}

// cap 截断形态也要一致：base 16ms、cap 64ms → [16, 32, 64, 64, 64]。
func TestCompareSethvargoCappedShape(t *testing.T) {
	const (
		base = 16 * time.Millisecond
		capD = 64 * time.Millisecond
	)
	b := retrylib.NewExponential(base)
	b = retrylib.WithCappedDuration(capD, b)
	b = retrylib.WithMaxRetries(5, b)

	var theirs []time.Duration
	for attempt := uint64(0); ; attempt++ {
		d, stop := b(attempt)
		if stop {
			break
		}
		theirs = append(theirs, d)
	}
	ours := NewBackoff(base, capD, nil)
	for i, w := range theirs {
		if got := ours.UpperBound(i); got != w {
			t.Fatalf("等待序列[%d] = %v, 对照库 = %v", i, got, w)
		}
	}
	want := []time.Duration{16, 32, 64, 64, 64}
	if len(theirs) != len(want) {
		t.Fatalf("等待次数 = %d, want %d", len(theirs), len(want))
	}
}

// failsafe-go 的 WithBackoff(delay, maxDelay)（delayFactor 2）、WithMaxAttempts、jitter 默认 0
// 与本实现同公式；但延迟在 executor 内部计算（getDelay 状态机，未导出），且等待用真实调度器——
// 因此对照形态是：尝试次数精确一致 + 实际间隔 ≥ 公式值（sleep 至少语义）且不超宽松上限。
// 间隔公式本身的「完全一致」由 sethvargo 精确对照承载（两库同公式）。
func TestCompareFailsafeAttemptsAndDelays(t *testing.T) {
	const (
		base        = 10 * time.Millisecond
		maxDelay    = 320 * time.Millisecond
		maxAttempts = 5
	)
	rp := retrypolicy.NewBuilder[any]().
		WithBackoff(base, maxDelay).
		WithMaxAttempts(maxAttempts).
		Build()

	errBoom := errors.New("boom")
	var mu sync.Mutex
	var stamps []time.Time
	_, _ = failsafe.NewExecutor[any](rp).Get(func() (any, error) {
		mu.Lock()
		stamps = append(stamps, time.Now())
		mu.Unlock()
		return nil, errBoom
	})

	mu.Lock()
	defer mu.Unlock()
	if got := len(stamps); got != maxAttempts {
		t.Fatalf("对照库尝试次数 = %d, want %d（WithMaxAttempts）", got, maxAttempts)
	}
	// 本实现同上限：MaxAttempts=5 → 前 4 次 Retry、第 5 次 Decide 停
	cfg := Defaults()
	cfg.MaxAttempts = maxAttempts
	cfg.Clock = testutil.NewFakeClock(factsNow)
	cfg.Rand = testutil.NewSeqRand(0)
	p, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	retries := 0
	for {
		d := p.Decide(Facts{Class: anthropic.ClassTransient})
		if !d.Retry {
			break
		}
		retries++
	}
	if p.Attempts() != maxAttempts || retries != maxAttempts-1 {
		t.Fatalf("本实现 attempts=%d retries=%d, want %d/%d", p.Attempts(), retries, maxAttempts, maxAttempts-1)
	}
	// 间隔对照：实际 sleep ≥ 公式值（两库同公式，公式一致性由 sethvargo 精确对照钉住）
	ours := NewBackoff(base, maxDelay, nil)
	for i := 1; i < len(stamps); i++ {
		diff := stamps[i].Sub(stamps[i-1])
		expected := ours.UpperBound(i - 1)
		if diff < expected {
			t.Fatalf("第 %d 次间隔 %v < 公式值 %v（sleep 至少语义被破坏）", i, diff, expected)
		}
		if diff > expected+expected/2+50*time.Millisecond {
			t.Fatalf("第 %d 次间隔 %v 超出公式值 %v 的合理上限（疑似非确定性抖动）", i, diff, expected)
		}
	}
}

// 差异点（ADR-0007 注释义务）：预算耗尽语义不同——failsafe 把超预算的等待收缩为
// min(delay, maxDuration−elapsed) 继续压榨 attempts；本实现（拍板口径 3）是「等待将超剩余
// 预算 → 立即停」。因此预算对照只对齐「窗口内必停 + 尝试次数有界」两个粗粒度性质；
// 本实现的精确语义由验收 3（假时钟）钉住，不在此重复。
func TestCompareFailsafeBudgetWindow(t *testing.T) {
	rp := retrypolicy.NewBuilder[any]().
		WithBackoff(10*time.Millisecond, 320*time.Millisecond).
		WithMaxAttempts(100).
		WithMaxDuration(45 * time.Millisecond).
		Build()

	errBoom := errors.New("boom")
	var mu sync.Mutex
	attempts := 0
	_, _ = failsafe.NewExecutor[any](rp).OnFailure(func(e failsafe.ExecutionDoneEvent[any]) {
		mu.Lock()
		attempts = e.Attempts()
		mu.Unlock()
	}).Get(func() (any, error) {
		return nil, errBoom
	})

	mu.Lock()
	defer mu.Unlock()
	// 有界：预算 45ms 内不可能烧满 100 次（理想累计 10+20+40=70ms 已超）；也必然停（err 非空由 Get 返回值承载）
	if attempts <= 1 || attempts > 8 {
		t.Fatalf("对照库在 45ms 预算内尝试次数 = %d, 期望落在 (1, 8] 的有界窗口", attempts)
	}
}
