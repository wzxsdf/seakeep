package route

import (
	"fmt"
	"math"
	"net/url"
	"sync"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/circuit"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// Reason 是一次选择的原因（口径 4：固定小集合）。
type Reason string

const (
	ReasonPrimary       Reason = "primary"        // 主可用（含主处于探测位——主优先回探）
	ReasonFailoverOpen  Reason = "failover_open"  // 主 open 未到期 → 备可用
	ReasonFailoverProbe Reason = "failover_probe" // 主 open 未到期 → 处于探测位的备（本 attempt 决定其命运）
	ReasonAllOpen       Reason = "all_open"       // 池全开 → 拒
)

// ErrAllOpen 表示池内全部上游熔断打开且均未到期：RetryAfter 取各上游冷却余量
// 的最小值（先恢复者先值得再试）。
type ErrAllOpen struct{ RetryAfter time.Duration }

func (e *ErrAllOpen) Error() string {
	return fmt.Sprintf("gateway: 全部上游熔断打开（约 %v 后首个冷却到期）", e.RetryAfter)
}

// key 是熔断粒度键（01 §6.5：上游 × 模型）。上游以 Host（host:port）区分——
// v0.3 的上游即 host 根，同 host 不同 path 视为同一上游。
type key struct{ upstream, model string }

// Registry 是上游池与粒度熔断注册表（01 §6.7：同协议多上游按优先级主→备）。
// 并发安全：breakers 由 mu 护（惰性创建的「恰一实例 + 恰一次 wire」是复合动作）；
// upstreams/cfg/clock 装配期固定后只读。
type Registry struct {
	mu        sync.Mutex
	upstreams []*url.URL
	cfg       Config
	clock     testutil.Clock
	breakers  map[key]*circuit.Breaker

	// Wire 是装配期注入的回调：每个新粒度实例创建时恰回调一次（serve 侧接
	// circuit.WireTelemetry 用）。须在首个请求前设置（运行期并发读写不受保护）。
	Wire func(b *circuit.Breaker, up *url.URL, model string)
}

// NewRegistry 装配注册表；upstreams 按优先级排列（第一个为主），池序即路由序。
// clock 为 nil 时用真实时钟（生产路径；测试一律注入 FakeClock）。
func NewRegistry(upstreams []*url.URL, cfg Config, clock testutil.Clock) *Registry {
	if clock == nil {
		clock = wallClock{}
	}
	return &Registry{
		upstreams: append([]*url.URL(nil), upstreams...),
		cfg:       cfg,
		clock:     clock,
		breakers:  map[key]*circuit.Breaker{},
	}
}

// wallClock 生产缺省时钟（retry/circuit 同款；假实现只在 internal/testutil）。
type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Upstreams 返回池（优先级序；调用方不得改写元素——只读视图纪律）。
func (r *Registry) Upstreams() []*url.URL { return r.upstreams }

// Breaker 返回粒度实例（惰性创建；同 key 恰一实例，wire 恰一次——都在 mu 内）。
func (r *Registry) Breaker(up *url.URL, model string) *circuit.Breaker {
	k := key{upstream: up.Host, model: model}
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.breakers[k]
	if b == nil {
		b = circuit.New(r.cfg.Circuit, r.clock)
		r.breakers[k] = b
		if r.Wire != nil {
			r.Wire(b, up, model) // 创建与接线在同一临界区：恰一次
		}
	}
	return b
}

// Pick 头部扫描选上游（无粘性，验收 1/2）：主优先，open 且未到期的跳过，
// 探测位（half_open 或冷却到期的 open）算可用；全不可用 → ErrAllOpen。
// 主恢复即切回——选择器零状态，不记录「当前活跃上游」。
func (r *Registry) Pick(model string) (*url.URL, Reason, error) {
	return r.pickFiltered(model, "")
}

// PickAvoid 与 Pick 同构，但跳过 Host == avoid 的上游（T3.7b 口径 4「优先换上游」
// 的落点：识别为客户端重试的请求不再撞同一个刚失败的上游）。偏好不是硬约束：
// 避免项之外全不可用时退化为 Pick 本体（可用性优先），全开照常 ErrAllOpen；
// avoid 为空串等价 Pick。
func (r *Registry) PickAvoid(model, avoid string) (*url.URL, Reason, error) {
	return r.pickFiltered(model, avoid)
}

func (r *Registry) pickFiltered(model, avoid string) (*url.URL, Reason, error) {
	for i, up := range r.upstreams {
		if avoid != "" && up.Host == avoid {
			continue
		}
		b := r.Breaker(up, model)
		if !b.Available() {
			continue
		}
		switch {
		case i == 0:
			return up, ReasonPrimary, nil
		case b.Probing():
			return up, ReasonFailoverProbe, nil
		default:
			return up, ReasonFailoverOpen, nil
		}
	}
	if avoid != "" {
		// 偏好退化为 Pick：避免项是最后可用的上游时，发给它好过硬失败。
		return r.Pick(model)
	}
	min := time.Duration(math.MaxInt64)
	for _, up := range r.upstreams {
		if d := r.Breaker(up, model).RetryAfterHint(); d < min {
			min = d
		}
	}
	if min == math.MaxInt64 || min < 0 {
		min = 0
	}
	return nil, ReasonAllOpen, &ErrAllOpen{RetryAfter: min}
}
