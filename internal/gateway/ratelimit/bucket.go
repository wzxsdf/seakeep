package ratelimit

import (
	"math"
	"sync"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// RPMLimiter 手写令牌桶（01 §6.6：按 上游 × 密钥；x/time/rate 仅作对照，ADR-0007）。
// 速率 RPM/60 每秒；桶容量 burst = RPM（一分钟配额可瞬时突发，长程速率不变——
// 统计测试按「排空突发后的稳态」度量，见 bucket_test.go）。rpm <= 0 = 不启用：
// Allow 恒真（b 段可无脑接线）。
type RPMLimiter struct {
	ratePerSec float64
	burst      float64
	clk        testutil.Clock

	mu      sync.Mutex
	buckets map[string]*rpmBucket
}

type rpmBucket struct {
	tokens float64
	last   time.Time
}

// NewRPMLimiter 构造；rpm <= 0 即不启用。clk 为 nil 时用生产时钟。
func NewRPMLimiter(rpm int, clk testutil.Clock) *RPMLimiter {
	if clk == nil {
		clk = wallClock{}
	}
	return &RPMLimiter{
		ratePerSec: float64(rpm) / 60.0,
		burst:      float64(rpm),
		clk:        clk,
		buckets:    make(map[string]*rpmBucket),
	}
}

// Allow 取一个请求名额；拒绝时返回到下一枚令牌的整秒向上取整等待提示
// （b 段直接进 Retry-After 头——C6 整数秒语义）。
func (r *RPMLimiter) Allow(upstream, keyHash string) (ok bool, retryAfter time.Duration) {
	if r.ratePerSec <= 0 {
		return true, 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	key := upstream + "\x00" + keyHash
	now := r.clk.Now()
	b := r.buckets[key]
	if b == nil {
		b = &rpmBucket{tokens: r.burst, last: now}
		r.buckets[key] = b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = min(r.burst, b.tokens+elapsed*r.ratePerSec)
	}
	b.last = now

	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	secs := math.Ceil((1 - b.tokens) / r.ratePerSec)
	return false, time.Duration(secs) * time.Second
}
