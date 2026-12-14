package telemetry

// T2.1 验收 1 的测试：总线语义——Publish 永不阻塞、丢弃计数精确、Close 排空、
// 扇出到全部订阅者。同步用 gate channel 与「轮询 + 截止时间」（手册 §6.3：
// 禁止 sleep 后断言），阻塞用真实 1 秒量级（验收原文）。

import (
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

// waitUntil 轮询 cond 直至成立或截止；成立返回 true。
func waitUntil(cond func() bool) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return cond()
}

func TestBus_PublishNeverBlocksUnderSlowConsumer(t *testing.T) {
	gate := make(chan struct{}) // close 前永不放行 = 消费者阻塞 1 秒量级（验收 1 场景）
	var delivered atomic.Int64
	got := make(chan struct{}, 1) // handler 取到首事件后向发布方同步（消除与 dispatcher 的调度竞态）
	bus := NewBus(4, func(Event) {
		delivered.Add(1)
		select {
		case got <- struct{}{}:
		default:
		}
		<-gate
	})

	bus.Publish(Event{Kind: KindRequestDone}) // #1：等它真正进入 handler 再开始计时
	<-got

	const n = 100
	start := time.Now()
	for i := 0; i < n-1; i++ {
		bus.Publish(Event{Kind: KindRequestDone})
	}
	elapsed := time.Since(start)
	// 若 Publish 有任何阻塞，这里会逼近阻塞时长；500ms 余量排除调度噪声
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("发布 %d 个事件耗时 %v——Publish 发生了阻塞（验收 1）", n-1, elapsed)
	}
	// 确定性计数：1 个在 handler + 队列容量 4 = 5 个未丢，其余 n-5 精确丢弃
	if got_, want := bus.Dropped(), int64(n-5); got_ != want {
		t.Fatalf("Dropped = %d，期望精确 %d（验收 1：丢弃计数准确）", got_, want)
	}

	close(gate) // 放行：阻塞中的 handler 返回，队列中 4 个随后投递
	if !waitUntil(func() bool { return delivered.Load() == 5 }) {
		t.Fatalf("放行后应投递 5（1 阻塞 + 4 队列），实际 %d", delivered.Load())
	}
	if got_ := bus.Dropped(); got_ != n-5 {
		t.Fatalf("放行后丢弃计数不得变化：仍应 %d，实际 %d", n-5, got_)
	}
	if err := bus.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestBus_CloseDrainsRemainingAndRejectsAfter(t *testing.T) {
	var delivered atomic.Int64
	bus := NewBus(64, func(Event) { delivered.Add(1) })
	const n = 50
	for i := 0; i < n; i++ {
		bus.Publish(Event{Kind: KindRequestDone})
	}
	if err := bus.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// range 语义：Close 后队列余量必须全部投递完，dispatcher 才退出
	if delivered.Load() != n {
		t.Fatalf("Close 应排空队列（投递 %d/%d）", delivered.Load(), n)
	}
	// Close 后 Publish 不 panic、按丢弃计数
	before := bus.Dropped()
	bus.Publish(Event{Kind: KindRequestDone})
	if got := bus.Dropped(); got != before+1 {
		t.Fatalf("Close 后 Publish 应计丢弃：期望 %d，实际 %d", before+1, got)
	}
	if err := bus.Close(); err != nil { // 二次 Close 幂等
		t.Fatalf("二次 Close: %v", err)
	}
}

func TestBus_FansOutToAllHandlers(t *testing.T) {
	var a, b atomic.Int64
	bus := NewBus(16, func(Event) { a.Add(1) }, func(Event) { b.Add(1) })
	bus.Publish(Event{Kind: KindRequestDone})
	if !waitUntil(func() bool { return a.Load() == 1 && b.Load() == 1 }) {
		t.Fatalf("扇出失败：a=%d b=%d", a.Load(), b.Load())
	}
	if err := bus.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
