package cli

import (
	"context"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/retry"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.2 b 段：serve 侧真实重试接线（拍板口径 4/6）----
// core.RetryController 的生产实现：决策委托 retry.Policy（每请求一个，装配期校验配置），
// 等待走注入时钟——真实时钟即 time.After 语义，测试可注入 testutil.FakeClock。

// defaultClientWatchdog 是 C11 校验基准的默认值：Claude Code 经自定义 base URL 的
// 字节级/事件级看门狗实测 300s（docs/facts.md / 01 §3 C11）。flag 只服务其它客户端。
const defaultClientWatchdog = 300 * time.Second

// serveClock 生产时钟：Now 与 After 都来自标准库（testutil 只提供假实现的边界不变）。
type serveClock struct{}

func (serveClock) Now() time.Time                         { return time.Now() }
func (serveClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// retryController 适配 retry.Policy 到 core.RetryController。
type retryController struct {
	policy *retry.Policy
	clock  testutil.Clock
}

// Decide 委托决策层（T3.1）。
func (r *retryController) Decide(f retry.Facts) retry.Decision { return r.policy.Decide(f) }

// Wait 真实等待：ctx 取消（客户端断开/关停）立即放弃重试。
func (r *retryController) Wait(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-r.clock.After(d):
		return true
	}
}

// newRetryController 按配置构造单请求控制器；非法配置装配期拒绝（T2.2 nit-2 先例）。
func newRetryController(attempts int, budget time.Duration, clock testutil.Clock) (*retryController, error) {
	cfg := retry.Defaults()
	cfg.MaxAttempts = attempts
	cfg.TotalBudget = budget
	cfg.Clock = clock
	p, err := retry.New(cfg)
	if err != nil {
		return nil, err
	}
	return &retryController{policy: p, clock: clock}, nil
}
