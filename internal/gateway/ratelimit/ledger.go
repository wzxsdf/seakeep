package ratelimit

import (
	"math"
	"sync"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// Reservation 一次成功预扣的凭据（01 §6.6「信用卡预授权」模型）：Settle 按
// 预扣-实际 差额冲正。b 段在请求收尾（OnRequestDone 恰一次先例）结算。
type Reservation struct {
	up      string
	est     int
	settled bool
}

// TPMLedger TPM「预估入账、实际结算」：桶容量 TPM、回流 TPM/60 每秒、债务下限
// -TPM（最多欠一分钟配额——一笔巨额预扣不至把桶永久锁死，时间推移必然回正）。
// Reserve 在下限处拒绝新请求（02 验收 3：「桶为负时拒绝新请求直到补充」）。
// tpm <= 0 = 不启用：Reserve 恒真、Settle 无事（b 段可无脑接线）。
type TPMLedger struct {
	tpm        int
	ratePerSec float64
	clk        testutil.Clock

	mu      sync.Mutex
	buckets map[string]*tpmBucket
}

type tpmBucket struct {
	tokens float64
	last   time.Time
}

// NewTPMLedger 构造；tpm <= 0 即不启用。clk 为 nil 时用生产时钟。
func NewTPMLedger(tpm int, clk testutil.Clock) *TPMLedger {
	if clk == nil {
		clk = wallClock{}
	}
	return &TPMLedger{
		tpm:        tpm,
		ratePerSec: float64(tpm) / 60.0,
		clk:        clk,
		buckets:    make(map[string]*tpmBucket),
	}
}

// Reserve 预扣 estimate 个 token（估算器由 b 段喂；负值按 0 处理）。拒绝时返回
// 整秒向上取整的等待提示（到「够扣」为止的回流时间）。成功返回凭据，
// Settle 必须**恰一次**（重复/nil 调用无副作用——接线防双记的兜底）。
// 预扣凭据若被丢弃而未结算，估算额留存至回流——宁可高估不低估（保守方向）。
func (l *TPMLedger) Reserve(upstream string, estimate int) (*Reservation, bool, time.Duration) {
	if l.tpm <= 0 {
		return &Reservation{up: upstream, est: estimate}, true, 0
	}
	if estimate < 0 {
		estimate = 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.clk.Now()
	b := l.buckets[upstream]
	if b == nil {
		b = &tpmBucket{tokens: float64(l.tpm), last: now}
		l.buckets[upstream] = b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = min(float64(l.tpm), b.tokens+elapsed*l.ratePerSec)
	}
	b.last = now

	if b.tokens-float64(estimate) < -float64(l.tpm) {
		need := float64(estimate) - b.tokens - float64(l.tpm)
		secs := math.Ceil(need / l.ratePerSec)
		return nil, false, time.Duration(secs) * time.Second
	}
	b.tokens -= float64(estimate)
	return &Reservation{up: upstream, est: estimate}, true, 0
}

// Settle 按实际 usage 冲正差额：预估偏高补回、偏低多扣（可能压入负桶，
// 由后续 Reserve 的下限检查拒绝新请求）。actual 负值按 0 处理。
func (l *TPMLedger) Settle(r *Reservation, actual int) {
	if r == nil || r.settled {
		return
	}
	r.settled = true
	if l.tpm <= 0 {
		return
	}
	if actual < 0 {
		actual = 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.buckets[r.up]
	if b == nil {
		return // 防御：凭据不来自本账本（或账本重建）——无从冲正，如实跳过
	}
	if elapsed := l.clk.Now().Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = min(float64(l.tpm), b.tokens+elapsed*l.ratePerSec)
	}
	b.last = l.clk.Now()
	b.tokens += float64(r.est - actual)
	if b.tokens > float64(l.tpm) {
		b.tokens = float64(l.tpm)
	}
}
