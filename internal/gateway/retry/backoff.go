package retry

import (
	"math"
	"math/rand/v2"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// Backoff 是全抖动退避采样器（01 §6.4：sleep = rand(0, min(cap, base·2^n))，attempt 从 0 计；
// base 500ms、cap 32s 与 Claude Code 对 529 的退避参数同源）。采样本身零状态可共享；
// 并发安全由注入的 Rand 实现负责（nil 即默认全局源，天然并发安全，-race 下有测试）。
type Backoff struct {
	base time.Duration
	cap  time.Duration
	rand testutil.Rand
}

// NewBackoff 构造采样器；base/cap 由调用方（Policy 的装配路径）校验后传入。
func NewBackoff(base, cap time.Duration, r testutil.Rand) *Backoff {
	if r == nil {
		r = globalRand{}
	}
	return &Backoff{base: base, cap: cap, rand: r}
}

// UpperBound 返回第 attempt 次重试的全抖动值域上界 min(cap, base·2^attempt)。
// 它同时是与对照库（无抖动形态）完全一致的对齐面（验收 4）。
func (b *Backoff) UpperBound(attempt int) time.Duration {
	if attempt < 0 {
		panic("retry: attempt < 0 是编程错误")
	}
	bound := b.base
	for i := 0; i < attempt && bound < b.cap; i++ {
		if bound > math.MaxInt64/2 {
			bound = math.MaxInt64
			break
		}
		bound *= 2
	}
	return min(bound, b.cap)
}

// Sample 全抖动采样：rand(0, UpperBound(attempt))——重试风暴在客户端间错开
// （AWS 全抖动公式，与对照库 sethvargo/go-retry 的 WithFullJitter 同源）。
func (b *Backoff) Sample(attempt int) time.Duration {
	bound := b.UpperBound(attempt)
	if bound <= 0 {
		return 0
	}
	return time.Duration(b.rand.Int64N(int64(bound)))
}

// globalRand 生产缺省随机源：math/rand/v2 顶层函数自带全局锁，多 goroutine 共享安全。
type globalRand struct{}

func (globalRand) Int64N(n int64) int64 { return rand.Int64N(n) }
