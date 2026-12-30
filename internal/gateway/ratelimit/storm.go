package ratelimit

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// 风暴抑制默认参数（01 §6.4 跨层重试治理第 3 条；T3.7 口径 5）。
const (
	DefaultStormWindow     = 60 * time.Second       // 观察窗（01：「近 1 分钟」）
	DefaultStormMinSamples = 20                     // 进入判定的最小样本（与熔断默认门槛同量级）
	DefaultStormEnterRatio = 0.5                    // 429 占比达到即进入
	DefaultStormExitRatio  = 0.3                    // 占比跌破即退出（滞回）
	DefaultStormZeroStreak = 30 * time.Second       // 连续这么久零 429 即退出
	DefaultStormGap        = 500 * time.Millisecond // 未观察到 retry-after 时的放行间隔（= 退避 base）
	DefaultStormMaxGap     = 32 * time.Second       // 放行间隔上限（= 退避 cap）
)

// StormConfig 风暴抑制参数；零值取默认。
type StormConfig struct {
	Window       time.Duration // 观察窗；按整秒分桶，不足 1s 按 1s
	MinSamples   int           // 进入/占比退出判定的最小样本
	EnterRatio   float64       // 进入阈值：429 占比 ≥ 此值
	ExitRatio    float64       // 退出阈值：429 占比 < 此值（须 ≤ EnterRatio）
	ZeroStreak   time.Duration // 连续零 429 这么久即退出
	DefaultGap   time.Duration // 未观察到 retry-after 时的放行间隔
	MaxGap       time.Duration // 放行间隔上限
	QueueTimeout time.Duration // 放行闸排队超时；<= 0 取 Defaults().QueueTimeout
}

// DefaultStormConfig 生产默认。
func DefaultStormConfig() StormConfig {
	return StormConfig{
		Window:       DefaultStormWindow,
		MinSamples:   DefaultStormMinSamples,
		EnterRatio:   DefaultStormEnterRatio,
		ExitRatio:    DefaultStormExitRatio,
		ZeroStreak:   DefaultStormZeroStreak,
		DefaultGap:   DefaultStormGap,
		MaxGap:       DefaultStormMaxGap,
		QueueTimeout: Defaults().QueueTimeout,
	}
}

// Validate 先拒绝显式负数，再默认化，最后校验默认化之后的关系（滞回方向、间隔上限）——
// 零值是「取默认」而不是错误（T3.5a 的教训：只拒绝默认化之后仍越界的值）。
func (c StormConfig) Validate() error {
	if c.Window < 0 || c.MinSamples < 0 || c.EnterRatio < 0 || c.ExitRatio < 0 ||
		c.ZeroStreak < 0 || c.DefaultGap < 0 || c.MaxGap < 0 || c.QueueTimeout < 0 {
		return fmt.Errorf("ratelimit: storm 参数不能为负: %+v", c)
	}
	f := c.fill()
	if f.EnterRatio > 1 || f.ExitRatio > 1 {
		return fmt.Errorf("ratelimit: storm 占比阈值须在 [0,1]: enter=%v exit=%v", f.EnterRatio, f.ExitRatio)
	}
	if f.ExitRatio > f.EnterRatio {
		return fmt.Errorf("ratelimit: storm 退出阈值(%v)不得高于进入阈值(%v)", f.ExitRatio, f.EnterRatio)
	}
	if f.DefaultGap > f.MaxGap {
		return fmt.Errorf("ratelimit: storm 默认放行间隔(%v)不得超过上限(%v)", f.DefaultGap, f.MaxGap)
	}
	return nil
}

func (c StormConfig) fill() StormConfig {
	d := DefaultStormConfig()
	if c.Window <= 0 {
		c.Window = d.Window
	}
	if c.MinSamples <= 0 {
		c.MinSamples = d.MinSamples
	}
	if c.EnterRatio <= 0 {
		c.EnterRatio = d.EnterRatio
	}
	if c.ExitRatio <= 0 {
		c.ExitRatio = d.ExitRatio
	}
	if c.ZeroStreak <= 0 {
		c.ZeroStreak = d.ZeroStreak
	}
	if c.DefaultGap <= 0 {
		c.DefaultGap = d.DefaultGap
	}
	if c.MaxGap <= 0 {
		c.MaxGap = d.MaxGap
	}
	if c.QueueTimeout <= 0 {
		c.QueueTimeout = d.QueueTimeout
	}
	return c
}

// StormOutcome 一次上游响应的风暴判定输入。Throttle 只在「429 且不带套餐额度头」时为真
// ——Quota（额度用尽）不是风暴，由调用方按 retry 侧分类后传入。
type StormOutcome struct {
	Throttle   bool
	RetryAfter time.Duration // 429 响应的 retry-after；0 = 未带
}

// Storm 是风暴抑制器：判定（近 Window 内某上游 429 占比）+ 执行（放行间隔闸，方案 A）。
// 与熔断相互独立——熔断管「坏上游」（Transient/Capacity），风暴闸管「忙上游」（429）。
type Storm struct {
	cfg StormConfig // fill 之后
	clk testutil.Clock

	// OnTransition 在进入/退出风暴模式时回调（锁外调用）；b 段接 KindStorm 事件与 gauge。
	OnTransition func(upstream string, active bool)

	mu  sync.Mutex
	ups map[string]*stormUp
}

// stormUp 每上游的风暴状态；全字段由 Storm.mu 保护（与 circuit 不同：这里没有无锁读）。
type stormUp struct {
	n     int // 秒桶数
	stamp []int64
	total []int64
	thr   []int64
	gap   []time.Duration // 桶内 429 retry-after 的最小正值；0 = 该桶无

	lastThr     time.Time // 最近一次 429；零值 = 从未
	active      bool
	nextAllowed time.Time // 放行闸：下一次可放行时刻（零值 = 无约束）
}

func newStormUp(window time.Duration) *stormUp {
	n := int(window / time.Second)
	if n < 1 {
		n = 1
	}
	return &stormUp{
		n:     n,
		stamp: make([]int64, n),
		total: make([]int64, n),
		thr:   make([]int64, n),
		gap:   make([]time.Duration, n),
	}
}

// NewStorm 构造；cfg 经 Validate（装配期校验），clk 为 nil 时用生产时钟。
func NewStorm(cfg StormConfig, clk testutil.Clock) (*Storm, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if clk == nil {
		clk = wallClock{}
	}
	return &Storm{cfg: cfg.fill(), clk: clk, ups: make(map[string]*stormUp)}, nil
}

// Record 记一次该上游的响应并评估进入/退出（进入：样本 ≥ MinSamples 且 429 占比 ≥
// EnterRatio；退出：占比 < ExitRatio（样本仍须 ≥ MinSamples）或连续 ZeroStreak 零 429）。
func (s *Storm) Record(upstream string, o StormOutcome) {
	now := s.clk.Now()
	fired, nowActive := false, false

	s.mu.Lock()
	u := s.ups[upstream]
	if u == nil {
		u = newStormUp(s.cfg.Window)
		s.ups[upstream] = u
	}
	u.add(now, o)
	if o.Throttle {
		u.lastThr = now
	}
	samples, thr := u.counts(now)
	if !u.active {
		if samples >= int64(s.cfg.MinSamples) && float64(thr) >= s.cfg.EnterRatio*float64(samples) {
			u.active, fired, nowActive = true, true, true
		}
	} else if s.exitLocked(u, now, samples, thr) {
		u.active, fired = false, true
	}
	s.mu.Unlock()

	if fired {
		s.notify(upstream, nowActive)
	}
}

// Active 返回该上游是否处于风暴模式。惰性评估零 429 连续期：流量停了也要能退出。
func (s *Storm) Active(upstream string) bool {
	now := s.clk.Now()
	fired := false

	s.mu.Lock()
	u := s.ups[upstream]
	if u != nil && u.active {
		samples, thr := u.counts(now)
		if s.exitLocked(u, now, samples, thr) {
			u.active, fired = false, true
		}
	}
	active := u != nil && u.active
	s.mu.Unlock()

	if fired {
		s.notify(upstream, false)
	}
	return active
}

// Acquire 过放行闸（方案 A「排队放行」）：风暴期间该上游的新请求依次放行，间隔 =
// 窗口内 429 的 retry-after 最小值（未观察到取 DefaultGap，封顶 MaxGap）。不处于风暴
// 时即时通过、不设间隔。排队超过 QueueTimeout 返回 ErrQueueTimeout 与所需等待（hint，
// 调用方取整秒进 Retry-After）；ctx 取消返回其错误。
func (s *Storm) Acquire(ctx context.Context, upstream string) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	u := s.ups[upstream]
	s.mu.Unlock()
	if u == nil {
		return 0, nil
	}

	deadline := s.clk.Now().Add(s.cfg.QueueTimeout)
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		now := s.clk.Now()
		s.mu.Lock()
		if !u.active { // 闸随模式关闭——退出后即便 nextAllowed 在未来也即时放行
			s.mu.Unlock()
			return 0, nil
		}
		wait := u.nextAllowed.Sub(now)
		if wait <= 0 {
			gap := u.minGapLocked(now)
			if gap <= 0 {
				gap = s.cfg.DefaultGap
			}
			if gap > s.cfg.MaxGap {
				gap = s.cfg.MaxGap
			}
			u.nextAllowed = now.Add(gap)
			s.mu.Unlock()
			return 0, nil
		}
		s.mu.Unlock()

		if wait > deadline.Sub(now) {
			return wait, ErrQueueTimeout
		}
		timer := s.clk.After(wait)
		select {
		case <-timer:
			// 醒来后重算：其它等待者可能已抢先把 nextAllowed 推后
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
}

// notify 锁外回调转移（新状态在锁内定稿，随参数带出）。
func (s *Storm) notify(upstream string, active bool) {
	if s.OnTransition != nil {
		s.OnTransition(upstream, active)
	}
}

// exitLocked 退出判定（调用方持 mu）：连续 ZeroStreak 零 429，或占比跌破 ExitRatio。
func (s *Storm) exitLocked(u *stormUp, now time.Time, samples, thr int64) bool {
	if now.Sub(u.lastThr) >= s.cfg.ZeroStreak {
		return true
	}
	return samples >= int64(s.cfg.MinSamples) && float64(thr) < s.cfg.ExitRatio*float64(samples)
}

// add 秒桶记账：sec%n 定位桶；跨周期复用整桶清零（mu 内，无部分清零竞态）。
func (u *stormUp) add(now time.Time, o StormOutcome) {
	sec := now.Unix()
	idx := int(sec % int64(u.n))
	if u.stamp[idx] != sec {
		u.stamp[idx] = sec
		u.total[idx], u.thr[idx], u.gap[idx] = 0, 0, 0
	}
	u.total[idx]++
	if o.Throttle {
		u.thr[idx]++
		if ra := o.RetryAfter; ra > 0 && (u.gap[idx] == 0 || ra < u.gap[idx]) {
			u.gap[idx] = ra
		}
	}
}

// counts 汇总窗口内计数：只累计 stamp ∈ (sec-n, sec] 的桶（未来的戳来自时钟回拨，不计）。
func (u *stormUp) counts(now time.Time) (samples, thr int64) {
	sec := now.Unix()
	for i := 0; i < u.n; i++ {
		if s := u.stamp[i]; s > sec-int64(u.n) && s <= sec {
			samples += u.total[i]
			thr += u.thr[i]
		}
	}
	return samples, thr
}

// minGapLocked 窗口内 429 retry-after 的最小正值；没有则 0（调用方取 DefaultGap）。
func (u *stormUp) minGapLocked(now time.Time) time.Duration {
	sec := now.Unix()
	var min time.Duration
	for i := 0; i < u.n; i++ {
		if s := u.stamp[i]; s > sec-int64(u.n) && s <= sec && u.gap[i] > 0 && (min == 0 || u.gap[i] < min) {
			min = u.gap[i]
		}
	}
	return min
}
