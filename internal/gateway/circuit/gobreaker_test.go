package circuit

import (
	"errors"
	"testing"
	"time"

	"github.com/sony/gobreaker"
	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// 验收 4：与 sony/gobreaker 在同一故障序列下对照（ADR-0007：对照库只进 _test.go）。
//
// 声明的差异点（02 允许半开策略存在差异；01 §6.5 为本实现口径）：
//  1. 窗口：gobreaker 是「连续次数窗口」（Interval 到期或半开代清零），本实现是
//     「时间滑动窗口」（60s 秒桶，01 §6.5 明文）——对照里把 20 个请求全部压进
//     同一时间窗，使两种窗口在「打开时机」上等价；
//  2. 半开放行：gobreaker MaxRequests 默认 1，本实现固定 3（01 §6.5）——半开
//     策略不做运行时对照（gobreaker 无时钟注入面，半开到点依赖真实时间；
//     AGENTS 禁真实等待），差异点以本注释为声明；
//  3. 打开时长：gobreaker Timeout 固定，本实现连续重开 ×2 封顶 5 min（01 §6.5）。
//
// 对照断言：同一序列下两者在**同一请求序号**打开（形状一致）；转移**时刻**的
// 绝对值不对照（时基不同，见差异点 3）。
func TestGobreakerParityTripsAtSameRequest(t *testing.T) {
	// 同一序列：9 失败 + 10 成功 + 1 失败（第 20 个请求两侧同时达到
	// requests≥20 ∧ ratio≥0.5）。时间在本实现侧推进（FakeClock 1s/请求），
	// gobreaker 侧 20 个请求在数毫秒内跑完（远小于 Timeout，不会中途恢复）。
	faults := func(i int) anthropic.Class {
		if i < 9 || i == 19 {
			return anthropic.ClassTransient
		}
		return anthropic.ClassNone
	}

	// 本实现
	clk := testutil.NewFakeClock(base)
	ours := New(Defaults(), clk)

	// gobreaker：ReadyToTrip 复刻 min_requests ∧ failure_ratio（Settings 级等价口径）
	gb := gobreaker.NewCircuitBreaker(gobreaker.Settings{
		Name:    "parity",
		Timeout: 30 * time.Second, // 打开时长：对照期内外保持 open（差异点 3 的固定时长）
		ReadyToTrip: func(c gobreaker.Counts) bool {
			return c.Requests >= 20 &&
				float64(c.TotalFailures)/float64(c.Requests) >= 0.5
		},
	})

	oursTrippedAt, gbTrippedAt := -1, -1
	for i := 0; i < 25; i++ {
		class := faults(i)
		// 本实现：Allow → 上游 → Record
		err := ours.Allow()
		if err == nil {
			ours.Record(class)
			if class != anthropic.ClassNone {
				err = errors.New("upstream fail")
			}
		}
		clk.Advance(time.Second)
		var eo *ErrOpen
		if err != nil && oursTrippedAt < 0 && errors.As(err, &eo) {
			oursTrippedAt = i + 1
		}

		// gobreaker：Execute 一体化（拒绝时返回 ErrOpenError，不执行 fn）
		_, gerr := gb.Execute(func() (any, error) {
			if class != anthropic.ClassNone {
				return nil, errors.New("upstream fail")
			}
			return nil, nil
		})
		if gerr != nil && gbTrippedAt < 0 && errors.Is(gerr, gobreaker.ErrOpenError) {
			gbTrippedAt = i + 1
		}
	}

	if oursTrippedAt < 0 || gbTrippedAt < 0 {
		t.Fatalf("两侧都应打开: ours=%d gobreaker=%d", oursTrippedAt, gbTrippedAt)
	}
	if oursTrippedAt != gbTrippedAt {
		t.Fatalf("打开请求序号不一致: ours=%d gobreaker=%d（同序列应同点）", oursTrippedAt, gbTrippedAt)
	}
	if ours.State() != StateOpen || gb.State() != gobreaker.StateOpen {
		t.Fatalf("终态应同为 open: ours=%v gobreaker=%v", ours.State(), gb.State())
	}
}
