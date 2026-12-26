package circuit

import (
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.5a：路由选择器的「探询面」——不消耗探测名额地问「现在能不能发」----
// Pick 需要 closed/half_open/冷却到期三种形态都判「可用」；open 冷却余量经
// RetryAfterHint 供池全开时取 min。不经过 Allow（避免触发 open→half_open
// 转移与名额消耗——选择 ≠ 放行）。

func TestAvailableAndRetryAfterHint(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	b := New(Defaults(), clk)

	// closed：可用，hint 0
	if !b.Available() {
		t.Fatal("closed 应可用")
	}
	if got := b.RetryAfterHint(); got != 0 {
		t.Fatalf("closed hint = %v, want 0", got)
	}
	// 打开（trip 在 S+19，until S+34）
	for i := 0; i < 20; i++ {
		_ = attempt(b, anthropic.ClassTransient)
		clk.Advance(time.Second)
	}
	if b.Available() {
		t.Fatal("open 冷却未到应不可用")
	}
	if got := b.RetryAfterHint(); got <= 0 || got > 15*time.Second {
		t.Fatalf("open hint 应为冷却余量 (0,15s], got %v", got)
	}
	// 冷却到期（未 Allow——状态仍是 open）：探询面应判可用、hint 0
	clk.Advance(15 * time.Second)
	if !b.Available() {
		t.Fatal("冷却到期的 open 应判可用（探测入口）")
	}
	if got := b.RetryAfterHint(); got != 0 {
		t.Fatalf("冷却到期 hint = %v, want 0", got)
	}
	// Allow 完成转移后：half_open 可用
	if err := b.Allow(); err != nil {
		t.Fatalf("半开探测放行: %v", err)
	}
	if !b.Available() {
		t.Fatal("half_open 应可用")
	}
	// Probing：closed=false / open 未到期=false / 冷却到期=true / half_open=true
	//（前三相已在上面走过，此处补 half_open 与 closed 两侧）
	if !b.Probing() {
		t.Fatal("half_open 应处于探测位")
	}
	b2 := New(Defaults(), clk)
	if b2.Probing() {
		t.Fatal("closed 不处于探测位")
	}
}
