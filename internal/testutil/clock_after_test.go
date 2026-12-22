package testutil

import (
	"testing"
	"time"
)

// After 的假时钟语义：注册时以当前时刻 + d 为截止；Advance 越过的挂起定时器立即
// 触发（通道带缓冲，不阻塞 Advance）。生产语义对齐 time.After，等待方可注入（T3.2b）。
func TestFakeClockAfterFiresOnAdvance(t *testing.T) {
	start := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	c := NewFakeClock(start)
	ch := c.After(1500 * time.Millisecond)

	select {
	case <-ch:
		t.Fatal("Advance 之前定时器不应触发")
	default:
	}
	c.Advance(1499 * time.Millisecond)
	select {
	case <-ch:
		t.Fatal("差 1ms 不应触发")
	default:
	}
	c.Advance(1 * time.Millisecond)
	select {
	case got := <-ch:
		if want := start.Add(1500 * time.Millisecond); !got.Equal(want) {
			t.Fatalf("触发时刻 = %v, want %v", got, want)
		}
	default:
		t.Fatal("Advance 越过截止后定时器应触发")
	}
}

func TestFakeClockAfterMultipleTimers(t *testing.T) {
	c := NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	ch1 := c.After(100 * time.Millisecond)
	ch2 := c.After(300 * time.Millisecond)
	c.Advance(200 * time.Millisecond) // 越过 ch1、未到 ch2
	select {
	case <-ch1:
	default:
		t.Fatal("ch1 应已触发")
	}
	select {
	case <-ch2:
		t.Fatal("ch2 不应触发")
	default:
	}
	c.Advance(100 * time.Millisecond)
	select {
	case <-ch2:
	default:
		t.Fatal("ch2 应已触发")
	}
}

// 等待方的真实用法：阻塞在 After 上，另一处 Advance 唤醒——同进程内可同步。
func TestFakeClockAfterUnblocksWaiter(t *testing.T) {
	c := NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	ch := c.After(time.Second)
	done := make(chan time.Time, 1)
	go func() { done <- <-ch }()
	c.Advance(time.Second)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Advance 未唤醒等待者")
	}
}
