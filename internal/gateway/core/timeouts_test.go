package core

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.3a：四段超时配置（01 §6.3）与 C11 校验 ----

func TestDefaultTimeoutsPinned(t *testing.T) {
	d := DefaultTimeouts()
	if d.TTFT != 120*time.Second {
		t.Fatalf("TTFT 默认 = %v, want 120s（01 §6.3）", d.TTFT)
	}
	if d.StreamIdle != 150*time.Second {
		t.Fatalf("StreamIdle 默认 = %v, want 150s", d.StreamIdle)
	}
	if d.MaxDuration != 30*time.Minute {
		t.Fatalf("MaxDuration 默认 = %v, want 30m", d.MaxDuration)
	}
}

// TestContract_C11_TimeoutsBelowClientWatchdog：网关空闲阈值必须短于客户端看门狗
// （字节级/事件级 300s，01 §3 C11）——装配期拒绝，错误要指名道姓。
func TestContract_C11_TimeoutsBelowClientWatchdog(t *testing.T) {
	const watchdog = 300 * time.Second
	cases := []struct {
		name    string
		mutate  func(*Timeouts)
		wantErr bool
	}{
		{"idle 150s < 300s", func(t2 *Timeouts) {}, false},
		{"idle 299s < 300s", func(t2 *Timeouts) { t2.StreamIdle = 299 * time.Second }, false},
		{"idle 300s == 看门狗", func(t2 *Timeouts) { t2.StreamIdle = watchdog }, true},
		{"idle 301s > 看门狗", func(t2 *Timeouts) { t2.StreamIdle = 301 * time.Second }, true},
		{"idle 0（取默认 150s）", func(t2 *Timeouts) { t2.StreamIdle = 0 }, false},
	}
	for _, c := range cases {
		ts := DefaultTimeouts()
		c.mutate(&ts)
		err := ts.Validate(watchdog)
		if c.wantErr && err == nil {
			t.Fatalf("%s: Validate 应拒绝（C11）", c.name)
		}
		if !c.wantErr && err != nil {
			t.Fatalf("%s: Validate 不应拒绝: %v", c.name, err)
		}
		if c.wantErr && !strings.Contains(err.Error(), "看门狗") {
			t.Fatalf("%s: 错误信息应指名看门狗: %v", c.name, err)
		}
	}
}

// ---- 看门狗：三线合并（ttft → idle → max）的相位机，注入时钟确定性驱动 ----

func newTestGuard(t *testing.T, clk *testutil.FakeClock, mut func(*Timeouts)) (*attemptGuard, context.Context, context.CancelFunc) {
	t.Helper()
	ts := DefaultTimeouts()
	if mut != nil {
		mut(&ts)
	}
	g, _, cancel := newAttemptGuard(context.Background(), ts, clk)
	t.Cleanup(cancel)
	// 注册同步：看门狗 goroutine 的 hard+当前线两个定时器都挂上之后才允许 Advance
	//（否则推进跑在注册之前，属测试自身的竞态——T3.2b PendingTimers 同款教训）。
	spinUntil(t, func() bool { return clk.PendingTimers() == 2 }, "看门狗注册")
	return g, nil, cancel
}

// spinUntil 自旋等待条件成立（Gosched 让出；真实时刻截止兜底——确定性由假时钟承载，
// 这里只做「看门狗 goroutine 已消化通道信号」的同步）。
func spinUntil(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时：%s", what)
		}
		runtime.Gosched()
	}
}

func TestGuardTTFTFiresOnAdvance(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	g, _, _ := newTestGuard(t, clk, nil)
	if g.Reason() != guardNone {
		t.Fatalf("初始 Reason = %v, want none", g.Reason())
	}
	clk.Advance(120 * time.Second)
	spinUntil(t, func() bool { return g.Reason() == guardTTFT }, "ttft 到点触发")
}

// 首事件到达 → ttft 相位解除转 idle；原 ttft 时刻不再触发；idle 到点触发（验收 2 机制面）。
func TestGuardPhaseTransitionToIdle(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	g, _, _ := newTestGuard(t, clk, nil)
	g.MarkFirstEvent()
	spinUntil(t, func() bool { return g.consumedSwitches() == 1 }, "相位切换被消费")
	clk.Advance(120 * time.Second) // 原 ttft 时刻——已转 idle，不应触发
	if g.Reason() != guardNone {
		t.Fatalf("ttft 相位解除后到点不应触发: %v", g.Reason())
	}
	clk.Advance(30 * time.Second) // 自切换起累计 150s（idle）
	spinUntil(t, func() bool { return g.Reason() == guardIdle }, "idle 到点触发")
}

// 每次 Reset 延长 idle：持续推进但不越过单次间隔 → 永不触发（读活着的流不误杀）。
func TestGuardIdleResetExtends(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	g, _, _ := newTestGuard(t, clk, nil)
	g.MarkFirstEvent()
	spinUntil(t, func() bool { return g.consumedSwitches() == 1 }, "相位切换被消费")
	for i := 0; i < 10; i++ {
		clk.Advance(100 * time.Second)
		g.Reset()
		spinUntil(t, func() bool { return g.consumedResets() == int32(i)+1 }, "Reset 被消费")
		if g.Reason() != guardNone {
			t.Fatalf("第 %d 次 Reset 后不应触发: %v", i, g.Reason())
		}
	}
}

// max_duration 兜底：无论怎么 Reset，30m 到点触发 guardMax。
func TestGuardMaxDurationCaps(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	g, _, _ := newTestGuard(t, clk, nil)
	g.MarkFirstEvent()
	spinUntil(t, func() bool { return g.consumedSwitches() == 1 }, "相位切换被消费")
	for i := 0; i < 20 && g.Reason() == guardNone; i++ {
		clk.Advance(100 * time.Second)
		if g.Reason() != guardNone {
			break // max 兜底已触发，看门狗退出——不再喂 Reset
		}
		g.Reset()
		spinUntil(t, func() bool { return g.consumedResets() == int32(i)+1 || g.Reason() != guardNone }, "Reset 被消费")
	}
	spinUntil(t, func() bool { return g.Reason() == guardMax }, "max 兜底触发")
}

// ctx 取消（客户端断开/外部取消）→ 看门狗退出且不误标 reason。
func TestGuardExitsOnContextCancel(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	g, _, cancel := newTestGuard(t, clk, nil)
	cancel()
	spinUntil(t, func() bool { return g.exited() }, "看门狗退出")
	if g.Reason() != guardNone {
		t.Fatalf("ctx 取消不应设置 reason: %v", g.Reason())
	}
}
