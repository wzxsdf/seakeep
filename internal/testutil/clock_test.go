package testutil

import (
	"testing"
	"time"
)

// 假时钟：Advance 相对推进，Now 读取当前值。
// 并发安全性由 retry 包的并发测试在 -race 下覆盖（多 goroutine 共享同一假时钟）。
func TestFakeClockAdvance(t *testing.T) {
	start := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	c := NewFakeClock(start)
	if got := c.Now(); !got.Equal(start) {
		t.Fatalf("初始 Now() = %v, want %v", got, start)
	}
	c.Advance(1500 * time.Millisecond)
	if got := c.Now(); got.Sub(start) != 1500*time.Millisecond {
		t.Fatalf("推进后偏差 = %v, want 1.5s", got.Sub(start))
	}
	c.Advance(0)
	if got := c.Now(); got.Sub(start) != 1500*time.Millisecond {
		t.Fatalf("Advance(0) 改变了时钟: %v", got.Sub(start))
	}
}
