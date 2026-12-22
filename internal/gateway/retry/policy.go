package retry

import (
	"fmt"
	"time"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// 默认参数（01 §6.4 已定 + 拍板口径 2，全部可配）。
const (
	// DefaultMaxAttempts 是总尝试数上限（含首次）。网关自身默认 4 次；Claude Code 客户端
	// 默认重试 10 次是另一层，叠乘治理（每识别一次客户端重试削一次）归 T3.7。
	DefaultMaxAttempts = 4
	// DefaultTotalBudget 是单请求的重试总时长预算（与 T3.3 的 ttft 上限同量级）。
	DefaultTotalBudget = 120 * time.Second
	// DefaultBase 与 DefaultCap 是全抖动的 base 与 cap（01 §6.4）。
	DefaultBase = 500 * time.Millisecond
	DefaultCap  = 32 * time.Second
)

// StopReason 说明 Decision.Retry=false 的原因；Retry=true 时为空串。
// 字符串值是未来 UpstreamError 事件上报的线格式（M3 后续任务接线），保持稳定。
type StopReason string

const (
	// StopAttemptsExhausted：总尝试数用尽。
	StopAttemptsExhausted StopReason = "attempts_exhausted"
	// StopBudgetExhausted：总时长预算耗尽，含「本次等待将超剩余预算」（拍板口径 3）。
	StopBudgetExhausted StopReason = "budget_exhausted"
	// StopClassFinal：类别不可重试（Quota/Capability/Auth/Fatal 等，原样透传）。
	StopClassFinal StopReason = "class_final"
	// StopShouldRetryVeto：x-should-retry: false 一票否决。
	StopShouldRetryVeto StopReason = "should_retry_veto"
)

// Config 全量可配（拍板口径 2）。数值参数必须显式给出（Defaults() 起步；非法值装配期拒绝，
// 不静默回退——T2.2 nit-2 先例）；Clock/Rand 缺省即真实时钟与全局随机源。
type Config struct {
	MaxAttempts int
	TotalBudget time.Duration
	Base        time.Duration
	Cap         time.Duration
	Clock       testutil.Clock
	Rand        testutil.Rand
}

// Defaults 返回拍板口径 2 的默认参数。
func Defaults() Config {
	return Config{
		MaxAttempts: DefaultMaxAttempts,
		TotalBudget: DefaultTotalBudget,
		Base:        DefaultBase,
		Cap:         DefaultCap,
	}
}

// Decision 是一次失败后的处置决定。Retry 与 SwitchUpstream 都是「决策」而非「动作」：
// 本包不睡眠、不路由，等待与换上游由调用方（T3.2 接线）执行。
type Decision struct {
	// Retry 表示是否重试；false 时 Stop 必非空。
	Retry bool
	// Wait 是本次重试前的等待时长：max(全抖动采样, retry-after)。Retry=false 时为 0。
	Wait time.Duration
	// Class 是决策依据的类别，原样保留（未来 UpstreamError.class 的生产者）。
	Class anthropic.Class
	// SwitchUpstream 是换上游提示位（拍板口径 5）：只对 Transient/Quota 置位。
	// 调用方自行动作；多上游路由归 T3.5，Auth 的换密钥同属路由层，不在提示位内。
	SwitchUpstream bool
	// Stop 说明不重试的原因。
	Stop StopReason
	// Attempt 是即将调度的重试序号（0 = 第一次重试）。
	Attempt int
}

// Policy 是单请求的重试决策状态机：一个请求一条（New → 逐次 Decide），不并发共享；
// 并发共享的是无状态的 Backoff 与 Clock/Rand。判断顺序 attempt 上限 → 头否决 →
// 类别动作 → 头救活 → 等待合成 → 预算：次数是天生的硬边界，预算是时间护栏。
type Policy struct {
	cfg      Config
	backoff  *Backoff
	start    time.Time
	attempts int
}

// New 校验配置并构造 Policy。start 取注入时钟的当前时刻——重试预算从装配起算，
// 而不是从第一次失败起算：排队等前置环节消耗的时间同样是这个请求的时间。
func New(cfg Config) (*Policy, error) {
	if cfg.MaxAttempts < 1 {
		return nil, fmt.Errorf("retry: MaxAttempts=%d, 至少为 1", cfg.MaxAttempts)
	}
	if cfg.TotalBudget <= 0 {
		return nil, fmt.Errorf("retry: TotalBudget=%v, 必须为正", cfg.TotalBudget)
	}
	if cfg.Base <= 0 {
		return nil, fmt.Errorf("retry: Base=%v, 必须为正", cfg.Base)
	}
	if cfg.Cap < cfg.Base {
		return nil, fmt.Errorf("retry: Cap=%v < Base=%v", cfg.Cap, cfg.Base)
	}
	if cfg.Clock == nil {
		cfg.Clock = wallClock{}
	}
	return &Policy{cfg: cfg, backoff: NewBackoff(cfg.Base, cfg.Cap, cfg.Rand), start: cfg.Clock.Now()}, nil
}

// Decide 消费一次失败的事实，给出处置。每次调用对应一个失败的 attempt
// （首个失败 attempt 之后的第一次调用，Attempt=0）。
func (p *Policy) Decide(f Facts) Decision {
	p.attempts++
	d := Decision{Class: f.Class, Attempt: p.attempts - 1}

	// 1) attempt 上限：MaxAttempts 计总尝试（含首次），第 MaxAttempts 次失败后不再重试。
	if p.attempts+1 > p.cfg.MaxAttempts {
		d.Stop = StopAttemptsExhausted
		return d
	}
	// 2) x-should-retry: false 一票否决——连可重试类别也不重试（01 §6.4：头覆盖类别）。
	if f.ShouldRetry != nil && !*f.ShouldRetry {
		d.Stop = StopShouldRetryVeto
		return d
	}
	// 3) 类别默认动作（§6.4「网关动作」列）。SwitchUpstream 只对 Transient/Quota 置位。
	switch f.Class {
	case anthropic.ClassTransient:
		d.Retry = true
		d.SwitchUpstream = true
	case anthropic.ClassThrottle, anthropic.ClassCapacity:
		d.Retry = true
	case anthropic.ClassQuota:
		// 不空等：换上游或快速失败。Retry 保持 false；是否被头救活见第 4 步。
		d.SwitchUpstream = true
	default:
		// Capability / Auth / Fatal / None：原样透传（客户端自行降级、换密钥或修正请求）。
	}
	// 4) x-should-retry: true 一票可重试——连不可重试类别也救活；换上游提示位按类别保留
	//（例如 Quota 被救活后仍是「建议换上游」的重试）。
	if !d.Retry && f.ShouldRetry != nil && *f.ShouldRetry {
		d.Retry = true
	}
	if !d.Retry {
		d.Stop = StopClassFinal
		return d
	}
	// 5) 等待合成：全抖动采样，上游 retry-after 作下界（01 §6.4）。
	wait := p.backoff.Sample(d.Attempt)
	if f.RetryAfter > wait {
		wait = f.RetryAfter
	}
	// 6) 预算（拍板口径 3）：等待——无论来自采样还是 retry-after——将超剩余预算时
	//    直接判预算耗尽停，如实透传上游响应，不假装会等。
	if p.cfg.Clock.Now().Sub(p.start)+wait > p.cfg.TotalBudget {
		d.Retry = false
		d.Wait = 0
		d.Stop = StopBudgetExhausted
		return d
	}
	d.Wait = wait
	return d
}

// Attempts 返回已消费的失败次数（每个失败 attempt 一次 Decide）。
func (p *Policy) Attempts() int { return p.attempts }

// Elapsed 返回自装配起按注入时钟计的已耗时间（观测与测试用；决策内部同源）。
func (p *Policy) Elapsed() time.Duration { return p.cfg.Clock.Now().Sub(p.start) }

// wallClock 生产缺省时钟；假实现在 internal/testutil（边界：不进生产路径）。
type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
