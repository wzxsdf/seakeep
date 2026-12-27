package ratelimit

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.6a：双层并发信号量（全局 max_inflight + 每会话 per_session_inflight）----
// 排队超时语义 ADR-0010：超时即失败（ErrQueueTimeout），不无限等。

// waitFor 轮询 + 截止时间（AGENTS：禁止 sleep 后断言）。
func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("等待超时：%s", desc)
}

// mustAcquire 断言式获取。
func mustAcquire(t *testing.T, l *Limiter, session string) func() {
	t.Helper()
	rel, err := l.Acquire(context.Background(), session)
	if err != nil {
		t.Fatalf("Acquire(%q) = %v, want nil", session, err)
	}
	if rel == nil {
		t.Fatalf("Acquire(%q) 返回 nil release", session)
	}
	return rel
}

// acquireResult 异步获取的回传载体——单通道（审查 major-1：双通道无条件各发一值
// 会让成功路径的 relCh 与 errCh 同时 ready，三路 select 随机选中 err 侧 → -race 下
// 非确定性红，违反 AGENTS 确定性硬规则）。
type acquireResult struct {
	rel func()
	err error
}

// asyncAcquire 在独立 goroutine 获取，结果经单通道回收（等待方不阻塞测试主线程）。
func asyncAcquire(l *Limiter, session string) <-chan acquireResult {
	ch := make(chan acquireResult, 1)
	go func() {
		rel, err := l.Acquire(context.Background(), session)
		ch <- acquireResult{rel: rel, err: err}
	}()
	return ch
}

// waitTimerRegistered 等待被测方已注册排队定时器（FakeClock 同步点——否则主测试的
// Advance 可能跑在注册之前，属测试自身的竞态）。
func waitTimerRegistered(t *testing.T, clk *testutil.FakeClock) {
	t.Helper()
	waitFor(t, "排队定时器注册（PendingTimers≥1）", func() bool { return clk.PendingTimers() >= 1 })
}

func TestLimiterDisabledPassthrough(t *testing.T) {
	// 全零 Config：两层都未启用，Acquire 即得、release 无事。
	l := NewLimiter(Config{}, testutil.NewFakeClock(time.Unix(0, 0)))
	rel := mustAcquire(t, l, "s1")
	rel()
	rel2 := mustAcquire(t, l, "s2")
	rel2()
}

func TestLimiterGlobalCap(t *testing.T) {
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewLimiter(Config{MaxInflight: 2, QueueTimeout: 10 * time.Second}, clk)
	r1 := mustAcquire(t, l, "s")
	r2 := mustAcquire(t, l, "s")

	// 第三个并发：全局满 → 排队；超时（FakeClock 推进 10s）→ ErrQueueTimeout。
	resCh := asyncAcquire(l, "s")
	waitTimerRegistered(t, clk)
	clk.Advance(10 * time.Second)
	res := <-resCh
	if !errors.Is(res.err, ErrQueueTimeout) {
		t.Fatalf("全局满排队超时 err = %v, want ErrQueueTimeout", res.err)
	}
	if res.rel != nil {
		t.Fatal("超时失败不得返回 release（release 非 nil）")
	}

	// 释放一个名额后新请求立即获得（槽如数归还）。
	r2()
	_ = mustAcquire(t, l, "s")
	r1()
}

func TestLimiterZeroQueueTimeoutFailsFast(t *testing.T) {
	// QueueTimeout=0：满时不排队，同步直败（waitSlot 对剩余 ≤0 不注册定时器）。
	l := NewLimiter(Config{MaxInflight: 1, QueueTimeout: 0}, testutil.NewFakeClock(time.Unix(0, 0)))
	r1 := mustAcquire(t, l, "s")
	_, err := l.Acquire(context.Background(), "s")
	if !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("零超时满槽 err = %v, want ErrQueueTimeout", err)
	}
	r1()
}

func TestLimiterPerSessionIsolation(t *testing.T) {
	// 口径 1：每会话上限防一个 Agent 饿死其它 Agent——a 占满不影响 b。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewLimiter(Config{PerSessionInflight: 1, QueueTimeout: 10 * time.Second}, clk)
	ra := mustAcquire(t, l, "session-a")
	rb := mustAcquire(t, l, "session-b")

	// 会话 a 的第二个并发：会话层满 → 排队超时。
	resCh := asyncAcquire(l, "session-a")
	waitTimerRegistered(t, clk)
	clk.Advance(10 * time.Second)
	if err := (<-resCh).err; !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("会话满排队超时 err = %v, want ErrQueueTimeout", err)
	}
	ra()
	rb()
}

func TestLimiterRollbackOnSessionFull(t *testing.T) {
	// 双层都启用：全局有空位、会话层满 → 超时失败必须回滚已拿到的全局名额，
	// 否则全局槽泄漏、其它会话被无谓拒绝（MaxInflight=2/PerSession=1 恰好造出该形态）。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewLimiter(Config{MaxInflight: 2, PerSessionInflight: 1, QueueTimeout: 10 * time.Second}, clk)
	ra := mustAcquire(t, l, "a") // 全局 1/2、会话 a 1/1

	// 会话 a 第二请求：全局有空位（会取走 2/2）但会话层满 → 排队超时。
	resCh := asyncAcquire(l, "a")
	waitTimerRegistered(t, clk)
	clk.Advance(10 * time.Second)
	if err := (<-resCh).err; !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("会话满排队超时 err = %v, want ErrQueueTimeout", err)
	}

	// 关键断言：失败后全局名额必须完好——会话 b 立即成功（若全局槽未回滚则 2/2
	// 满会被卡死）。有界等待：回滚若破，1s 内无结果即红，不挂死测试。
	resCh2 := asyncAcquire(l, "b")
	select {
	case res := <-resCh2:
		if res.err != nil {
			t.Fatalf("回滚后会话 b 应立即获得名额: err=%v（全局槽疑似未回滚）", res.err)
		}
		if res.rel == nil {
			t.Fatal("回滚后会话 b 应获得名额（release 非 nil）")
		}
		res.rel()
	case <-time.After(1 * time.Second):
		t.Fatal("1s 内未获得名额——全局槽疑似未回滚（回滚空转变异应在此红）")
	}
	ra()
}

func TestLimiterQueueWakesOnRelease(t *testing.T) {
	// 排队中的请求在名额释放后获得（不靠超时）。有界等待——唤醒机制若破，
	// 1s 内无结果即红，不挂死测试。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewLimiter(Config{MaxInflight: 1, QueueTimeout: 10 * time.Second}, clk)
	r1 := mustAcquire(t, l, "s")

	resCh := asyncAcquire(l, "s")
	waitTimerRegistered(t, clk)
	r1() // 释放 → 排队者获得
	select {
	case res := <-resCh:
		if res.err != nil {
			t.Fatalf("释放后排队者 err = %v, want nil", res.err)
		}
		if res.rel == nil {
			t.Fatal("释放后排队者应获得名额（release 非 nil）")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("1s 内未唤醒——释放唤醒机制破")
	}
}

func TestLimiterCtxCancelled(t *testing.T) {
	l := NewLimiter(Config{MaxInflight: 1, QueueTimeout: 10 * time.Second}, testutil.NewFakeClock(time.Unix(0, 0)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rel, err := l.Acquire(ctx, "s")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消 ctx 的 Acquire err = %v, want context.Canceled", err)
	}
	if rel != nil {
		t.Fatal("失败路径不得返回 release")
	}
}

func TestLimiterConcurrent100(t *testing.T) {
	// 验收 1 前半：100 goroutine 并发无竞态；并发占用峰值 ≤ MaxInflight。
	// FakeClock 不推进 → 排队者靠释放唤醒，全部最终成功。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewLimiter(Config{MaxInflight: 10, QueueTimeout: 10 * time.Second}, clk)
	var (
		wg      sync.WaitGroup
		current atomic.Int32
		peak    atomic.Int32
		fails   atomic.Int32
	)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, err := l.Acquire(context.Background(), "s")
			if err != nil {
				fails.Add(1)
				return
			}
			n := current.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			current.Add(-1)
			rel()
		}()
	}
	wg.Wait()
	if fails.Load() != 0 {
		t.Fatalf("并发获取失败 %d 次（FakeClock 不推进时应全部经排队成功）", fails.Load())
	}
	if p := peak.Load(); p > 10 {
		t.Fatalf("并发峰值 %d > MaxInflight 10", p)
	}
}

func TestLimiterRandomScriptProperty(t *testing.T) {
	// 随机序列性质测试（AGENTS：限流必须带）：acquire 只在有闲槽时发起 → 必须即时成功；
	// 剧本终了全部归还（槽守恒）。随机源注入（SeqRand）保证确定性。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewLimiter(Config{MaxInflight: 4, QueueTimeout: 10 * time.Second}, clk)
	rnd := testutil.NewSeqRand(0, 1, 0, 0, 1, 0, 1, 1, 0, 0, 1, 0, 1, 0, 0, 1, 1, 0, 0, 1)
	held := make([]func(), 0, 4)
	for i := 0; i < 300; i++ {
		if rnd.Int64N(2) == 0 {
			if len(held) < 4 {
				rel := mustAcquire(t, l, "s")
				held = append(held, rel)
			}
		} else if len(held) > 0 {
			// SeqRand 无视上界（testutil 契约：调用方保证区间）——取模折到合法索引。
			idx := int(rnd.Int64N(4)) % len(held)
			held[idx]()
			held = append(held[:idx], held[idx+1:]...)
		}
	}
	for _, rel := range held {
		rel()
	}
	// 终态：全部归还后再取满 4 个应即时成功（槽守恒，无泄漏）。
	for i := 0; i < 4; i++ {
		_ = mustAcquire(t, l, "s")
	}
}
