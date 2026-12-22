package testutil

import (
	"sync"
	"time"
)

// Clock 是时间注入接口（AGENTS.md：时间与随机数必须通过本包注入）。
// 生产代码通过构造函数接收接口；真实时钟的缺省实现由使用方自带（不进本包，
// 本包只提供测试用假实现）。After/Timer 等能力随 T3.3 四段超时按需扩展，不预先堆接口。
type Clock interface {
	Now() time.Time
}

// FakeClock 是确定性假时钟：Advance 相对推进，供测试模拟真实时间流逝。
// 互斥保护使其可被多 goroutine 共享（-race 下验证调用方的并发正确性）。
type FakeClock struct {
	mu  sync.Mutex
	now time.Time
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

// Advance 相对推进时钟。
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
