package circuit

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// Config 是熔断器配置（01 §6.5，口径全按建议值拍定 2026-12-27）。零值段取默认；
// 显式覆盖优先。装配期校验（failure_ratio ∈ (0,1]、window 上界等）随 T3.5 的
// 配置面一起拍（口径 6：本任务只定型结构，不加 serve flag）。
type Config struct {
	MinRequests  int           // 打开门槛的最少请求数；<=0 取默认 20（02 验收 2：不足不误开）
	FailureRatio float64       // 失败率门槛；<=0 取默认 0.5（与 MinRequests 同时满足才打开）
	Window       time.Duration // 时间滑动窗口时长；<=0 取默认 60s（秒桶数组按此推导——装配时需上界校验）
	OpenFor      time.Duration // 首次打开时长；<=0 取默认 15s（连续重开 ×2，封顶 MaxOpen）
	MaxOpen      time.Duration // 打开时长封顶；<=0 取默认 5m
	Probes       int           // 半开探测名额；<=0 取默认 3（任一失败立即重开）
}

const (
	defaultMinRequests  = 20
	defaultFailureRatio = 0.5
	defaultWindow       = 60 * time.Second
	defaultOpenFor      = 15 * time.Second
	defaultMaxOpen      = 5 * time.Minute
	defaultProbes       = 3
)

// maxWindow 是窗口的装配期上界：秒桶数组按窗口推导（3600×2×8B ≈ 57KB），更长的
// 窗口没有 LLM 故障场景上的意义（风暴是分钟级）且内存无界增长。
const maxWindow = time.Hour

// Validate 装配期校验（T3.5 接线时由装配层调用；T3.4 留的尾巴）：零值=默认语义
// （fill 先行），校验的是「默认化之后仍越界」的组合。
func (c Config) Validate() error {
	v := c.fill()
	if v.FailureRatio <= 0 || v.FailureRatio > 1 {
		return fmt.Errorf("circuit: failure_ratio %v 必须在 (0,1]", v.FailureRatio)
	}
	if v.Window > maxWindow {
		return fmt.Errorf("circuit: window %v 超过上界 %v", v.Window, maxWindow)
	}
	if v.MinRequests <= 0 {
		return fmt.Errorf("circuit: min_requests %d 必须为正", v.MinRequests)
	}
	if v.Probes <= 0 {
		return fmt.Errorf("circuit: probes %d 必须为正", v.Probes)
	}
	if v.MaxOpen < v.OpenFor {
		return fmt.Errorf("circuit: max_open %v 不得小于 open_for %v", v.MaxOpen, v.OpenFor)
	}
	return nil
}

// Defaults 返回 01 §6.5 的默认值。
func Defaults() Config {
	return Config{
		MinRequests: defaultMinRequests, FailureRatio: defaultFailureRatio,
		Window: defaultWindow, OpenFor: defaultOpenFor, MaxOpen: defaultMaxOpen,
		Probes: defaultProbes,
	}
}

func (c Config) fill() Config {
	if c.MinRequests <= 0 {
		c.MinRequests = defaultMinRequests
	}
	if c.FailureRatio <= 0 {
		c.FailureRatio = defaultFailureRatio
	}
	if c.Window <= 0 {
		c.Window = defaultWindow
	}
	if c.OpenFor <= 0 {
		c.OpenFor = defaultOpenFor
	}
	if c.MaxOpen <= 0 {
		c.MaxOpen = defaultMaxOpen
	}
	if c.Probes <= 0 {
		c.Probes = defaultProbes
	}
	return c
}

// State 是熔断器三态（01 §6.5）。
type State int32

const (
	StateClosed   State = iota // 放行
	StateOpen                  // 拒流（冷却计时）
	StateHalfOpen              // 放行有限探测
)

func (s State) String() string {
	switch s {
	case StateClosed:
		return "closed"
	case StateOpen:
		return "open"
	case StateHalfOpen:
		return "half_open"
	}
	return "unknown"
}

// Transition 是一次状态转移（验收 3 的「状态转移事件」载体；装配层桥接到
// telemetry 总线 KindCircuit）。OpenFor 仅 to==StateOpen 时非零：本次打开时长。
type Transition struct {
	From, To State
	At       time.Time
	OpenFor  time.Duration
}

// ErrOpen 表示熔断拒流：RetryAfter 是「再过多久值得再试」的提示——open 态为
// 距半开探测的冷却余量；半开名额耗尽时为当前打开时长（粗粒度提示，探测结果
// 即将重新决定状态）。
type ErrOpen struct{ RetryAfter time.Duration }

func (e *ErrOpen) Error() string {
	return fmt.Sprintf("gateway: 熔断打开（约 %v 后半开探测）", e.RetryAfter)
}

// Breaker 是一个「上游 × 模型」粒度的熔断器（01 §6.5 / ADR-0007 手写）。
// 多粒度由持有方各建一个实例；本包不含粒度注册表（那是 T3.5 路由层的职责）。
//
// 并发形态（02 验收 1：转移用原子操作、不持大锁）：状态/冷却/名额/计数全部
// 原子；唯一的 mutex 只护秒桶窗口的「定位 + 可能的周期重置 + 累加」复合记账
// 动作——临界区纳秒级，状态转移不在锁内。时间检查惰性（读时比较 Clock.Now()），
// 不挂定时器 goroutine，因此没有 goroutine 退出路径负担。
//
// 复合动作的竞态语义：两个 goroutine 可能同时判「该打开/该关闭」——取「任一
// 先到即转、后到者看到已转」的无损语义（CAS 保证恰一次转移与恰一次事件）。
// 在途探测的结果落在状态已变化的周期里时只记账不转移（状态机不变量由测试钉住）。
type Breaker struct {
	// OnTransition/OnReject 是装配期注入的回调位（nil 安全；在触发方 goroutine
	// 同步回调，必须快速返回——telemetry.Bus.Publish 永不阻塞，安全）。装配层
	// 接线见 WireTelemetry（接管两个回调位）。
	OnTransition func(Transition)
	OnReject     func()

	cfg   Config
	clock testutil.Clock

	state      atomic.Int32 // State
	openFor    atomic.Int64 // 当前打开时长（纳秒）；关闭时重置回 cfg.OpenFor
	openUntil  atomic.Int64 // 冷却截止（unixnano）；open 态的惰性判定线
	probesLeft atomic.Int32 // 半开探测名额余量
	probeOK    atomic.Int32 // 半开连续成功数（凑满 Probes 关闭）
	rejected   atomic.Int64 // 被拒总数（验收 3 的核对口径）

	// 时间滑动窗口（口径 1：秒桶数组，total/failures 双计数，口径 2）。
	// stamp[i] 是桶 i 最近一次写入的秒（Unix 秒）：sec%n 定位；跨周期复用时
	// 整桶清零（mu 内完成，无部分清零竞态）。查询只累计 stamp ∈ (sec-n, sec] 的桶。
	mu    sync.Mutex
	stamp []int64
	total []atomic.Int64
	fails []atomic.Int64
	n     int
}

// New 构造熔断器。clock 为 nil 时用真实时钟（生产路径；测试一律注入 FakeClock）。
func New(cfg Config, clock testutil.Clock) *Breaker {
	cfg = cfg.fill()
	if clock == nil {
		clock = wallClock{}
	}
	n := int(cfg.Window / time.Second)
	if n < 1 {
		n = 1
	}
	b := &Breaker{
		cfg: cfg, clock: clock,
		stamp: make([]int64, n),
		total: make([]atomic.Int64, n),
		fails: make([]atomic.Int64, n),
		n:     n,
	}
	b.state.Store(int32(StateClosed))
	b.openFor.Store(int64(cfg.OpenFor))
	return b
}

// wallClock 生产缺省时钟（retry 包同款；假实现只在 internal/testutil）。
type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Allow 报告本粒度当前是否放行：nil = 放行；*ErrOpen = 拒（含 retryAfter 提示）。
// 冷却到期的 open 态在此惰性转入 half_open 并发放探测名额。
func (b *Breaker) Allow() error {
	now := b.clock.Now()
	var hint time.Duration
	switch State(b.state.Load()) {
	case StateClosed:
		return nil
	case StateOpen:
		until := time.Unix(0, b.openUntil.Load())
		if now.Before(until) {
			return b.reject(until.Sub(now))
		}
		// 冷却到期：open → half_open（CAS 保证恰一次转移、恰一次事件）
		if b.state.CompareAndSwap(int32(StateOpen), int32(StateHalfOpen)) {
			b.probesLeft.Store(int32(b.cfg.Probes))
			b.probeOK.Store(0)
			b.emit(Transition{From: StateOpen, To: StateHalfOpen, At: now})
		}
		hint = time.Duration(b.openFor.Load()) // 名额耗尽时的粗粒度提示
	default: // half_open：正常流量不抢探测名额
		hint = time.Duration(b.openFor.Load())
	}
	for {
		left := b.probesLeft.Load()
		if left <= 0 {
			return b.reject(hint)
		}
		if b.probesLeft.CompareAndSwap(left, left-1) {
			return nil // 领到探测名额
		}
	}
}

// Record 记账一次 attempt 结果并推进状态机（口径 2：total 全记；failures 仅
// Transient/Capacity——Fatal/Capability/Auth 计请求不计失败，01 §6.5）。
func (b *Breaker) Record(class anthropic.Class) {
	now := b.clock.Now()
	fail := class == anthropic.ClassTransient || class == anthropic.ClassCapacity
	b.add(now, fail)
	switch State(b.state.Load()) {
	case StateHalfOpen:
		if fail {
			// 任一探测失败 → 立即重开，打开时长翻倍封顶（01 §6.5）
			next := time.Duration(b.openFor.Load()) * 2
			if next > b.cfg.MaxOpen {
				next = b.cfg.MaxOpen
			}
			b.openFor.Store(int64(next))
			b.openUntil.Store(now.Add(next).UnixNano())
			b.probesLeft.Store(0)
			if b.state.CompareAndSwap(int32(StateHalfOpen), int32(StateOpen)) {
				b.emit(Transition{From: StateHalfOpen, To: StateOpen, At: now, OpenFor: next})
			}
			return
		}
		// 探测成功：凑满 Probes 个 → 关闭并重置（窗口清零 + 打开时长归位）
		if b.probeOK.Add(1) >= int32(b.cfg.Probes) {
			if b.state.CompareAndSwap(int32(StateHalfOpen), int32(StateClosed)) {
				b.resetWindow()
				b.openFor.Store(int64(b.cfg.OpenFor))
				b.emit(Transition{From: StateHalfOpen, To: StateClosed, At: now})
			}
		}
	case StateClosed:
		if fail {
			// 打开条件两条同时满足（01 §6.5：min_requests ∧ failure_ratio）
			total, fails := b.counts(now)
			if total >= int64(b.cfg.MinRequests) && float64(fails)/float64(total) >= b.cfg.FailureRatio {
				if b.state.CompareAndSwap(int32(StateClosed), int32(StateOpen)) {
					of := time.Duration(b.openFor.Load())
					b.openUntil.Store(now.Add(of).UnixNano())
					b.emit(Transition{From: StateClosed, To: StateOpen, At: now, OpenFor: of})
				}
			}
		}
	}
	// StateOpen 下到达的结果只进窗口（在途探测/冷却期巧合——状态由探测流程治理）
}

// State 返回当前状态（验收 3 的「当前状态」核对口径；指标面是聚合 gauge）。
func (b *Breaker) State() State { return State(b.state.Load()) }

// Probing 报告是否处于探测位（half_open；或 open 冷却已到期——下次 Allow 将
// 进入半开探测）。T3.5 路由选择器用它判断「本 attempt 是否在决定该上游的命运」。
func (b *Breaker) Probing() bool {
	switch State(b.state.Load()) {
	case StateHalfOpen:
		return true
	case StateOpen:
		return !b.clock.Now().Before(time.Unix(0, b.openUntil.Load()))
	}
	return false
}

// Available 报告当前是否值得把流量发给它（closed；或探测位）。只探询、
// 不转移不消耗名额——选择 ≠ 放行（放行走 Allow）。T3.5 路由选择器用。
func (b *Breaker) Available() bool {
	return State(b.state.Load()) == StateClosed || b.Probing()
}

// RetryAfterHint 返回 open 冷却余量（未到期 >0；否则 0）——池全开时路由层取
// 各上游最小值作为 503 的 retry-after 提示。
func (b *Breaker) RetryAfterHint() time.Duration {
	if State(b.state.Load()) != StateOpen {
		return 0
	}
	if d := time.Unix(0, b.openUntil.Load()).Sub(b.clock.Now()); d > 0 {
		return d
	}
	return 0
}

// Rejected 返回被拒总数（打开拒流 + 半开名额耗尽；验收 3 的核对口径）。
func (b *Breaker) Rejected() int64 { return b.rejected.Load() }

// reject 记一次拒流（原子计数 + 回调）并返回 ErrOpen。
func (b *Breaker) reject(d time.Duration) error {
	b.rejected.Add(1)
	if b.OnReject != nil {
		b.OnReject()
	}
	return &ErrOpen{RetryAfter: d}
}

func (b *Breaker) emit(tr Transition) {
	if b.OnTransition != nil {
		b.OnTransition(tr)
	}
}

// add 窗口记账：sec%n 定位桶；跨周期复用整桶清零（mu 内，无部分清零竞态）。
func (b *Breaker) add(now time.Time, fail bool) {
	sec := now.Unix()
	idx := int(sec % int64(b.n))
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stamp[idx] != sec {
		b.stamp[idx] = sec
		b.total[idx].Store(0)
		b.fails[idx].Store(0)
	}
	b.total[idx].Add(1)
	if fail {
		b.fails[idx].Add(1)
	}
}

// counts 汇总窗口内计数：只累计 stamp ∈ (sec-n, sec] 的桶（未来的戳来自时钟
// 回拨，不计）。
func (b *Breaker) counts(now time.Time) (total, fails int64) {
	sec := now.Unix()
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := 0; i < b.n; i++ {
		if s := b.stamp[i]; s > sec-int64(b.n) && s <= sec {
			total += b.total[i].Load()
			fails += b.fails[i].Load()
		}
	}
	return total, fails
}

// resetWindow 清零全部桶（半开探测全部成功转关闭时调用——01 §6.5：关闭后重新
// 累计，历史失败不为新周期买单）。
func (b *Breaker) resetWindow() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.stamp {
		b.stamp[i] = 0
		b.total[i].Store(0)
		b.fails[i].Store(0)
	}
}

// openForForTest 读当前打开时长（白盒测试钩子；翻倍封顶断言用）。
func (b *Breaker) openForForTest() time.Duration {
	return time.Duration(b.openFor.Load())
}
