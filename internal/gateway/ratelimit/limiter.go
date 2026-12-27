package ratelimit

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ErrQueueTimeout 排队超时（ADR-0010：超时即失败返回 429，不无限等待）。
var ErrQueueTimeout = errors.New("ratelimit: 排队超时")

// sessionSem 每会话的信号量与占用/等待计数——占用与等待都归零即从注册表摘除，
// 保证 per-session 结构不随会话数无界增长（AGENTS：禁止无上限的缓冲）。
type sessionSem struct {
	sem     chan struct{}
	held    int
	waiting int
}

// Limiter 双层并发信号量：全局 max_inflight + 每会话 per_session_inflight（01 §6.6
// 「防一个 Agent 饿死其它 Agent」）。未启用的层自动跳过；双层都未启用的 Limiter
// 是恒通过的无操作体（b 段可无脑接线，默认配置 = 现状零改动）。
type Limiter struct {
	cfg  Config
	clk  testutil.Clock
	glob chan struct{} // nil = 全局层未启用

	sessMu sync.Mutex
	sess   map[string]*sessionSem // nil map = 会话层未启用
}

// NewLimiter 构造；cfg 需先过 Validate（装配期校验，调用方负责）。clk 为 nil 时用生产时钟。
func NewLimiter(cfg Config, clk testutil.Clock) *Limiter {
	if clk == nil {
		clk = wallClock{}
	}
	l := &Limiter{cfg: cfg, clk: clk}
	if cfg.MaxInflight > 0 {
		l.glob = make(chan struct{}, cfg.MaxInflight)
	}
	if cfg.PerSessionInflight > 0 {
		l.sess = make(map[string]*sessionSem)
	}
	return l
}

// Acquire 获取一个并发名额：两层依次通过才成功。返回的 release 必须**恰一次**调用
// （b 段接线纪律，同 circuit 的 Allow→Record）。排队至多 QueueTimeout（从进入
// Acquire 起算的总额，覆盖两层等待），超时返回 ErrQueueTimeout；ctx 取消返回其错误。
// 任一层失败都回滚已拿到的名额（防槽泄漏——其它会话不得替失败请求买单）。
func (l *Limiter) Acquire(ctx context.Context, sessionKey string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err // 已取消的请求不占额度（快速路径之前就拒绝）
	}
	if l.glob == nil && l.sess == nil {
		return func() {}, nil // 双层未启用：零成本通行
	}
	deadline := l.clk.Now().Add(l.cfg.QueueTimeout)

	var rel []func()
	if l.glob != nil {
		if err := l.takeSlot(ctx, l.glob, deadline); err != nil {
			releaseAll(rel)
			return nil, err
		}
		rel = append(rel, func() { <-l.glob })
	}
	if l.sess != nil {
		relSess, err := l.takeSession(ctx, sessionKey, deadline)
		if err != nil {
			releaseAll(rel)
			return nil, err
		}
		rel = append(rel, relSess)
	}
	return func() { releaseAll(rel) }, nil
}

func releaseAll(rel []func()) {
	for i := len(rel) - 1; i >= 0; i-- {
		rel[i]()
	}
}

// takeSlot 先快速路径试一次（不注册定时器——绝大多数请求有闲槽，不该为它们
// 挂 FakeClock 定时器），满了才进入带超时的等待。
func (l *Limiter) takeSlot(ctx context.Context, sem chan struct{}, deadline time.Time) error {
	select {
	case sem <- struct{}{}:
		return nil
	default:
	}
	return l.waitSlot(ctx, sem, deadline)
}

func (l *Limiter) waitSlot(ctx context.Context, sem chan struct{}, deadline time.Time) error {
	remaining := deadline.Sub(l.clk.Now())
	if remaining <= 0 {
		return ErrQueueTimeout
	}
	timer := l.clk.After(remaining)
	select {
	case sem <- struct{}{}:
		return nil
	case <-timer:
		return ErrQueueTimeout
	case <-ctx.Done():
		return ctx.Err()
	}
}

// takeSession 取会话层名额。快速路径在锁内完成「占槽 + 记账」，摘除条件
// 「held==0 && waiting==0」因此永远看不到中间态；且成功获取不挂定时器——
// FakeClock 的挂起定时器只剩真正排队的请求（测试同步点依赖这一点）。
func (l *Limiter) takeSession(ctx context.Context, key string, deadline time.Time) (func(), error) {
	l.sessMu.Lock()
	s, ok := l.sess[key]
	if !ok {
		s = &sessionSem{sem: make(chan struct{}, l.cfg.PerSessionInflight)}
		l.sess[key] = s
	}
	select {
	case s.sem <- struct{}{}:
		s.held++
		l.sessMu.Unlock()
		return func() {
			<-s.sem
			l.sessMu.Lock()
			s.held--
			if s.held == 0 && s.waiting == 0 && l.sess[key] == s {
				delete(l.sess, key)
			}
			l.sessMu.Unlock()
		}, nil
	default:
	}
	s.waiting++
	l.sessMu.Unlock()

	err := l.waitSlot(ctx, s.sem, deadline)

	l.sessMu.Lock()
	s.waiting--
	if err == nil {
		s.held++
	}
	if s.held == 0 && s.waiting == 0 && l.sess[key] == s {
		delete(l.sess, key)
	}
	l.sessMu.Unlock()

	if err != nil {
		return nil, err
	}
	return func() {
		<-s.sem
		l.sessMu.Lock()
		s.held--
		if s.held == 0 && s.waiting == 0 && l.sess[key] == s {
			delete(l.sess, key)
		}
		l.sessMu.Unlock()
	}, nil
}
