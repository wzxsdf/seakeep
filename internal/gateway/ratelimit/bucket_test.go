package ratelimit

import (
	"sync"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.6a：RPM 令牌桶（口径 2：上游×密钥哈希粒度、手写、burst=RPM、速率 RPM/60 每秒）----

// drain 在桶里取空（Allow 直到拒绝），返回成功次数；上限防死循环。
func drain(l *RPMLimiter, upstream, key string, max int) int {
	n := 0
	for n < max {
		ok, _ := l.Allow(upstream, key)
		if !ok {
			return n
		}
		n++
	}
	return n
}

func TestRPMLimiterDisabled(t *testing.T) {
	// rpm=0 = 不启用：恒真（b 段可无脑接线）。
	l := NewRPMLimiter(0, testutil.NewFakeClock(time.Unix(0, 0)))
	for i := 0; i < 1000; i++ {
		if ok, hint := l.Allow("up", "k"); !ok || hint != 0 {
			t.Fatalf("不启用时 Allow = %v/%v, want true/0", ok, hint)
		}
	}
}

func TestRPMLimiterBurstAndRefill(t *testing.T) {
	// burst=RPM（一分钟配额可瞬时用完），速率 RPM/60 每秒，FakeClock 全程驱动。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewRPMLimiter(60, clk) // rate = 1 token/s

	if got := drain(l, "up", "k", 100); got != 60 {
		t.Fatalf("突发取数 = %d, want 60（burst=RPM）", got)
	}
	if ok, hint := l.Allow("up", "k"); ok {
		t.Fatal("取空后应拒绝")
	} else if hint != time.Second {
		t.Fatalf("拒绝 hint = %v, want 1s（tokens=0、rate=1/s 的向上取整）", hint)
	}

	clk.Advance(30 * time.Second) // 回流 30
	if got := drain(l, "up", "k", 100); got != 30 {
		t.Fatalf("半分钟回流后取数 = %d, want 30", got)
	}

	clk.Advance(60 * time.Second) // 回满（cap 封顶）
	if got := drain(l, "up", "k", 100); got != 60 {
		t.Fatalf("回满后取数 = %d, want 60（tokens 封顶 burst）", got)
	}
}

func TestRPMLimiterSteadyRateWithin5Pct(t *testing.T) {
	// 验收 1 后半（统计测试）：排空突发后，稳态 60s 窗口的实际放行数 ∈ 0.95×RPM..1.05×RPM。
	// refill 速率 ×2 → 超 1.05× 红；×0.5 → 低于 0.95× 红（双向钉死）。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewRPMLimiter(60, clk)
	if got := drain(l, "up", "k", 100); got != 60 {
		t.Fatalf("预排突发 = %d, want 60", got)
	}
	const window = 60
	allowed := 0
	for i := 0; i < window; i++ {
		allowed += drain(l, "up", "k", 200)
		clk.Advance(time.Second)
	}
	if allowed > 63 {
		t.Fatalf("稳态放行 %d > 1.05×RPM=63（refill 速率超标）", allowed)
	}
	if allowed < 57 {
		t.Fatalf("稳态放行 %d < 0.95×RPM=57（refill 速率不足）", allowed)
	}
}

func TestRPMLimiterPerKeyIsolation(t *testing.T) {
	// 上游×密钥哈希粒度：不同 key 桶独立（01 §6.6）。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewRPMLimiter(1, clk)
	if ok, _ := l.Allow("up", "key-a"); !ok {
		t.Fatal("key-a 首次应放行")
	}
	if ok, _ := l.Allow("up", "key-b"); !ok {
		t.Fatal("key-b 桶独立，首次应放行")
	}
	if ok, _ := l.Allow("up", "key-a"); ok {
		t.Fatal("key-a 桶已空，应拒绝")
	}
}

func TestRPMLimiterRetryAfterHint(t *testing.T) {
	// 拒绝时的 retry-after 提示 = ceil((1-tokens)/rate) 整秒（b 段直接进 Retry-After 头）。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewRPMLimiter(120, clk) // rate = 2 token/s
	if got := drain(l, "up", "k", 200); got != 120 {
		t.Fatalf("取数 = %d, want 120", got)
	}
	if _, hint := l.Allow("up", "k"); hint != time.Second {
		t.Fatalf("tokens=0 的 hint = %v, want 1s（ceil(0.5)=1）", hint)
	}
	clk.Advance(250 * time.Millisecond) // tokens = 0.5
	if ok, hint := l.Allow("up", "k"); ok || hint != time.Second {
		t.Fatalf("tokens=0.5: Allow = %v/%v, want false/1s（ceil(0.25)=1）", ok, hint)
	}
}

func TestRPMLimiterConcurrentRace(t *testing.T) {
	// 并发安全（-race 门）：N goroutine 同 key Allow + 主线程推进时钟。
	// 放行总数 ≤ burst + 已推进秒数（速率上界的不变式）。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewRPMLimiter(60, clk)
	var (
		mu  sync.Mutex
		okN int
		wg  sync.WaitGroup
	)
	for g := 0; g < 50; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if ok, _ := l.Allow("up", "k"); ok {
					mu.Lock()
					okN++
					mu.Unlock()
				}
			}
		}()
	}
	for adv := 0; adv < 5; adv++ {
		clk.Advance(time.Second)
	}
	wg.Wait()
	if okN > 60+5 {
		t.Fatalf("放行 %d > burst60+回流5（不变式破）", okN)
	}
}

func TestRPMLimiterRandomScriptProperty(t *testing.T) {
	// 随机序列性质测试：推进时长随机 → 累计放行 ≤ burst + rate×总时长（+1 整秒松量）；
	// 且长闲之后一分钟的放行数恰为 burst（tokens 封顶不越界）。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewRPMLimiter(60, clk) // rate 1/s
	// 剧本：交替「推进 d」与「探测一取」；d 序列注入（SeqRand 循环）。
	rnd := testutil.NewSeqRand(0, 250, 500, 1000, 0, 2000, 1000, 250, 0, 500) // 毫秒
	const steps = 200
	var elapsedMs, allowed int64
	for i := 0; i < steps; i++ {
		d := rnd.Int64N(2000)
		clk.Advance(time.Duration(d) * time.Millisecond)
		elapsedMs += d
		if ok, _ := l.Allow("up", "k"); ok {
			allowed++
		}
	}
	bound := int64(60) + elapsedMs/1000 + 1
	if allowed > bound {
		t.Fatalf("累计放行 %d > burst+rate×elapsed(%d)+1（不变式破）", allowed, bound)
	}
	// 长闲后 tokens 封顶 burst：再推进 60s，连取不得超过 60。
	clk.Advance(60 * time.Second)
	if got := drain(l, "up", "k", 100); got > 60 {
		t.Fatalf("长闲后取数 %d > burst 60（封顶破）", got)
	}
}
