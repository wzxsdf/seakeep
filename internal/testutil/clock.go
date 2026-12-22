package testutil

import (
	"sync"
	"time"
)

// Clock 是时间注入接口（AGENTS.md：时间与随机数必须通过本包注入）。
// 生产代码通过构造函数接收接口；真实时钟的缺省实现由使用方自带（不进本包，
// 本包只提供测试用假实现）。After 于 T3.2b 落地（重试等待注入），T3.3 四段超时复用。
type Clock interface {
	Now() time.Time
	// After 返回在 Now()+d 触发一次当前时刻的通道（time.After 语义；d<=0 尽快触发）。
	After(d time.Duration) <-chan time.Time
}

// fakeTimer 是假时钟的挂起定时器（截止时刻 + 就绪通道）。
type fakeTimer struct {
	at time.Time
	ch chan time.Time
}

// FakeClock 是确定性假时钟：Advance 相对推进，越过挂起定时器截止即触发
// （通道带缓冲，Advance 永不阻塞）。互斥保护使其可被多 goroutine 共享。
type FakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []fakeTimer
}

// NewFakeClock 以指定时刻构造假时钟。
func NewFakeClock(start time.Time) *FakeClock {
	return &FakeClock{now: start}
}

// Now 实现 Clock。
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// After 实现 Clock：注册挂起定时器，Advance 越过截止时触发。
func (c *FakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.timers = append(c.timers, fakeTimer{at: c.now.Add(d), ch: ch})
	return ch
}

// PendingTimers 返回当前挂起的定时器数——测试用它等待「被测方已注册定时器」
// 的同步点（否则主测试的 Advance 可能跑在注册之前，属测试自身的竞态）。
func (c *FakeClock) PendingTimers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

// Advance 相对推进时钟；被越过的定时器按注册序触发（值 = 推进后的时刻）。
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	var remaining []fakeTimer
	for _, t := range c.timers {
		if t.at.After(c.now) {
			remaining = append(remaining, t)
			continue
		}
		t.ch <- c.now // 缓冲为 1，永不阻塞
	}
	c.timers = remaining
}
