package core

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// Timeouts 四段超时（01 §6.3；connect 由 Transport 既有配置承载——T1.4/T1.5 先例，
// 本结构只含流式三段）。零值段取默认；显式覆盖优先。
type Timeouts struct {
	TTFT         time.Duration // 请求发出到上游首个事件；<=0 取默认 120s（客户端 API_TIMEOUT_MS 默认 600s，网关必须先失败才能重试）
	StreamIdle   time.Duration // 两个事件最大间隔（ping 也算）；<=0 取默认 150s（客户端看门狗 300s，C11）
	MaxDuration  time.Duration // 单 attempt 总时长兜底；<=0 取默认 30m
	KeepaliveGap time.Duration // 保活补发 ping 的间隔；<=0 取默认 100s（T3.3b 口径 4：≈客户端事件级看门狗 300s 的 1/3，与 stream_idle 150s 错开——补发先于中止）
}

const (
	defaultTTFT         = 120 * time.Second
	defaultStreamIdle   = 150 * time.Second
	defaultMaxDuration  = 30 * time.Minute
	defaultKeepaliveGap = 100 * time.Second
)

// DefaultTimeouts 返回 01 §6.3 的默认值。
func DefaultTimeouts() Timeouts {
	return Timeouts{TTFT: defaultTTFT, StreamIdle: defaultStreamIdle, MaxDuration: defaultMaxDuration, KeepaliveGap: defaultKeepaliveGap}
}

// fill 把零值段替换为默认（校验与看门狗都用生效值）。
func (t Timeouts) fill() Timeouts {
	if t.TTFT <= 0 {
		t.TTFT = defaultTTFT
	}
	if t.StreamIdle <= 0 {
		t.StreamIdle = defaultStreamIdle
	}
	if t.MaxDuration <= 0 {
		t.MaxDuration = defaultMaxDuration
	}
	if t.KeepaliveGap <= 0 {
		t.KeepaliveGap = defaultKeepaliveGap
	}
	return t
}

// Validate 装配期校验（C11）：stream_idle 必须短于客户端看门狗——否则客户端先断开，
// 网关的超时与重试白做。校验零值语义后的生效值。
func (t Timeouts) Validate(clientWatchdog time.Duration) error {
	t = t.fill()
	if t.StreamIdle >= clientWatchdog {
		return fmt.Errorf("timeouts: stream_idle %v 必须短于客户端看门狗 %v（C11）", t.StreamIdle, clientWatchdog)
	}
	return nil
}

// guardReason 看门狗触发原因：谁取消了这次 attempt。
type guardReason int32

const (
	guardNone guardReason = iota
	guardTTFT             // 首事件未在 ttft 内到达（窗口内 → 可重试）
	guardIdle             // 流式期两事件间隔超限（头已写出 → 不重试，Stalled）
	guardMax              // 单 attempt 总时长兜底（超限即中止）
)

// attemptGuard 是单 attempt 的超时看门狗（T3.3 口径 2）：ttft（首事件前）→
// stream_idle（首事件后，每次成功 Read 重置）→ max_duration（全程兜底），三线合并
// 一个 goroutine；到点 cancel attempt ctx 使阻塞中的上游 Read 立即返回。
// 退出路径：自身触发 return；actx 取消（客户端断开 / attempt 结束的显式 cancel）。
type attemptGuard struct {
	cancel context.CancelFunc
	clock  testutil.Clock
	t      Timeouts
	reason atomic.Int32
	first  chan struct{} // 首事件（TTFT→idle 相位切换），缓冲 1 非阻塞
	reset  chan struct{} // idle 重置，缓冲 1 非阻塞（pending 即丢弃——多次 Read 只需一次延期）
	sw     atomic.Int32  // 已消费相位切换数（测试同步点）
	rs     atomic.Int32  // 已消费 idle 重置数（测试同步点）
	gone   chan struct{} // 关闭于看门狗退出（测试同步点）
}

func newAttemptGuard(ctx context.Context, t Timeouts, clock testutil.Clock) (*attemptGuard, context.Context, context.CancelFunc) {
	t = t.fill()
	if clock == nil {
		clock = wallClock{}
	}
	actx, cancel := context.WithCancel(ctx)
	g := &attemptGuard{
		cancel: cancel, clock: clock, t: t,
		first: make(chan struct{}, 1),
		reset: make(chan struct{}, 1),
		gone:  make(chan struct{}),
	}
	go g.loop(actx)
	return g, actx, cancel
}

func (g *attemptGuard) loop(actx context.Context) {
	defer close(g.gone)
	hard := g.clock.After(g.t.MaxDuration)
	line := guardTTFT // 当前定时器语义线：ttft（首事件前）或 idle（首事件后）
	timer := g.clock.After(g.t.TTFT)
	for {
		select {
		case <-hard: // 全程兜底：无论相位，超限即中止
			g.reason.Store(int32(guardMax))
			g.cancel()
			return
		case <-timer:
			g.reason.Store(int32(line))
			g.cancel()
			return
		case <-g.first:
			if line == guardTTFT { // 首事件已到：ttft 线解除，转 idle 线
				line = guardIdle
				timer = g.clock.After(g.t.StreamIdle) // 旧 ttft 通道不再被选中，随 GC 消亡
				g.sw.Add(1)                           // 注册完成后才置位——这是给测试的同步点，语义是「idle 已挂上」
			}
		case <-g.reset:
			if line == guardIdle {
				timer = g.clock.After(g.t.StreamIdle)
				g.rs.Add(1) // 同上：注册后置位
			}
		case <-actx.Done():
			return
		}
	}
}

// MarkFirstEvent 通知首事件到达（TTFT→idle 相位切换；非阻塞，重复调用无害）。
func (g *attemptGuard) MarkFirstEvent() {
	select {
	case g.first <- struct{}{}:
	default:
	}
}

// Reset 延长 idle 期限（每次成功 Read 调用；非阻塞）。
func (g *attemptGuard) Reset() {
	select {
	case g.reset <- struct{}{}:
	default:
	}
}

// Reason 返回触发原因（未触发为 guardNone）。
func (g *attemptGuard) Reason() guardReason { return guardReason(g.reason.Load()) }

// exited 供测试等待看门狗 goroutine 退出。
func (g *attemptGuard) exited() bool {
	select {
	case <-g.gone:
		return true
	default:
		return false
	}
}

func (g *attemptGuard) consumedSwitches() int32 { return g.sw.Load() }
func (g *attemptGuard) consumedResets() int32   { return g.rs.Load() }

// wallClock 生产缺省时钟（假实现在 internal/testutil——边界：不进生产路径）。
type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// guardNamedErr 看门狗触发时把传输层错误如实命名为超时（观测/日志可读；wraps 原因）。
func guardNamedErr(g *attemptGuard, err error) error {
	switch g.Reason() {
	case guardTTFT:
		return fmt.Errorf("gateway: ttft 超时（首事件 %v 内未到）: %w", g.t.TTFT, err)
	case guardIdle:
		return fmt.Errorf("gateway: stream_idle 超时: %w", err)
	case guardMax:
		return fmt.Errorf("gateway: max_duration 超时（%v）: %w", g.t.MaxDuration, err)
	}
	return err
}
