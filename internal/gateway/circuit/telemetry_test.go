package circuit

import (
	"sync"
	"testing"
	"time"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/telemetry"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.4 验收 3（接线面）：状态转移 → 总线事件 + gauge；被拒 → counter ----
// 指标在回调里**同步**更新（回调不经总线——总线会丢弃，指标必须准）；
// 总线事件供日志/存储（丢了有 bus_dropped_total 旁证）。粒度（上游 × 模型）
// 进事件字段，绝不进指标标签（T2.1 标签白名单）。

func TestWireTelemetry(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	m := telemetry.NewMetrics()

	var mu sync.Mutex
	var evs []telemetry.Event
	bus := telemetry.NewBus(16, func(e telemetry.Event) {
		mu.Lock()
		defer mu.Unlock()
		evs = append(evs, e)
	})
	defer func() { _ = bus.Close() }() // Close 排空队列后再断言

	b := New(Defaults(), clk)
	WireTelemetry(b, "up1", "glm-5.3", m, bus)

	// 打开：closed→open → gauge +1；转移事件一条
	for i := 0; i < 20; i++ {
		_ = attempt(b, anthropic.ClassTransient)
		clk.Advance(time.Second)
	}
	if got := promtest.ToFloat64(m.CircuitOpen()); got != 1 {
		t.Fatalf("打开后 seakeep_circuit_open = %v, want 1", got)
	}
	// 被拒若干次 → counter 累加（打开态下 Allow 全拒）
	for i := 0; i < 5; i++ {
		_ = b.Allow()
	}
	if got := promtest.ToFloat64(m.CircuitRejected()); got < 5 {
		t.Fatalf("seakeep_circuit_rejected_total = %v, want ≥5", got)
	}
	// 冷却到期 → half_open → gauge -1（半开不再计入「打开中」）
	clk.Advance(15 * time.Second)
	if err := b.Allow(); err != nil {
		t.Fatalf("半开探测放行: %v", err)
	}
	b.Record(anthropic.ClassNone) // 该 Allow 消耗了探测名额 1——探测成功要记账
	if got := promtest.ToFloat64(m.CircuitOpen()); got != 0 {
		t.Fatalf("半开后 seakeep_circuit_open = %v, want 0", got)
	}
	// 探测 2/3 全成 → 关闭（H→C 转移的 openDelta 必须为 0，gauge 不再下探）
	for i := 0; i < 2; i++ {
		if err := b.Allow(); err != nil {
			t.Fatalf("探测 %d 放行: %v", i+2, err)
		}
		b.Record(anthropic.ClassNone)
	}
	if got := b.State(); got != StateClosed {
		t.Fatalf("3 探测全成应关闭, got %v", got)
	}
	if got := promtest.ToFloat64(m.CircuitOpen()); got != 0 {
		t.Fatalf("关闭后 seakeep_circuit_open = %v, want 0", got)
	}

	_ = bus.Close() // 排空
	mu.Lock()
	defer mu.Unlock()
	if len(evs) != 3 {
		t.Fatalf("总线转移事件 = %d 条, want 3（closed→open、open→half_open、half_open→closed）", len(evs))
	}
	e := evs[0]
	if e.Kind != telemetry.KindCircuit || e.Upstream != "up1" || e.Model != "glm-5.3" {
		t.Fatalf("事件身份字段不符: %+v", e)
	}
	if e.CircuitFrom != "closed" || e.CircuitTo != "open" || e.CircuitOpenForMS != 15000 {
		t.Fatalf("打开事件内容不符: %+v", e)
	}
	if evs[1].CircuitFrom != "open" || evs[1].CircuitTo != "half_open" {
		t.Fatalf("半开事件内容不符: %+v", evs[1])
	}
	if evs[2].CircuitFrom != "half_open" || evs[2].CircuitTo != "closed" {
		t.Fatalf("关闭事件内容不符: %+v", evs[2])
	}
}
