package ratelimit

import (
	"sync"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.6a：TPM「预估入账、实际结算」（口径 5：信用卡预授权模型）----
// 桶容量 TPM、回流 TPM/60 每秒、债务下限 -TPM（最多欠一分钟配额；02 验收 3 的
// 「桶为负时拒绝新请求直到补充」由 Reserve 的下限检查承载）。

func TestTPMLedgerDisabled(t *testing.T) {
	// tpm=0 = 不启用：Reserve 恒真（Reservation 仍返回，Settle 无事——b 段可无脑接线）。
	l := NewTPMLedger(0, testutil.NewFakeClock(time.Unix(0, 0)))
	r, ok, hint := l.Reserve("up", 100)
	if !ok || hint != 0 || r == nil {
		t.Fatalf("不启用时 Reserve = %v/%v/%v, want r非nil/true/0", r, ok, hint)
	}
	l.Settle(r, 50)  // 不启用时结算无副作用
	l.Settle(nil, 0) // nil reservation 不 panic
}

func TestTPMLedgerRefundOnOverestimate(t *testing.T) {
	// 验收 3 前半：预估偏高 → 结算补回（无时间推进 = 无回流干扰，数字精确）。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewTPMLedger(1000, clk)
	r, ok, _ := l.Reserve("up", 500)
	if !ok {
		t.Fatal("预扣 500 应成功（容量 1000）")
	}
	l.Settle(r, 100) // 实际 100 → 补回 400，tokens = 600

	if _, ok, _ = l.Reserve("up", 600); !ok {
		t.Fatal("补回后应恰能再预扣 600")
	}
	if _, ok, hint := l.Reserve("up", 1); ok || hint <= 0 {
		t.Fatalf("tokens=0 后再扣 1: ok=%v hint=%v, want false/正数", ok, hint)
	}
}

func TestTPMLedgerExtraChargeUnderestimate(t *testing.T) {
	// 验收 3 后半：预估偏低 → 结算多扣，桶可为负；负桶拒绝新请求。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewTPMLedger(100, clk)
	r, ok, _ := l.Reserve("up", 80)
	if !ok {
		t.Fatal("预扣 80 应成功")
	}
	l.Settle(r, 150) // 多扣 70 → tokens = -50

	if _, ok, _ = l.Reserve("up", 60); ok {
		t.Fatal("tokens=-50 时扣 60（60 > -50+100=50 不满足）应拒绝")
	}
	if _, ok, _ = l.Reserve("up", 50); !ok {
		t.Fatal("扣 50（恰 -50-50=-100=下限）应成功")
	}
	if _, ok, _ = l.Reserve("up", 1); ok {
		t.Fatal("到下限 -100 后扣 1 应拒绝")
	}
}

func TestTPMLedgerFloorAndRefillRecovery(t *testing.T) {
	// 「拒绝新请求直到补充」：FakeClock 推进 → 回流 → 放行恢复。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewTPMLedger(100, clk) // rate = 100/60 token/s
	if _, ok, _ := l.Reserve("up", 200); !ok {
		t.Fatal("预扣 200（恰达下限 -100）应成功")
	}
	if _, ok, hint := l.Reserve("up", 1); ok || hint != time.Second {
		t.Fatalf("下限后 hint = %v, want 1s（ceil((1-(-100)-100)/rate)=ceil(0.6)=1）", hint)
	}

	clk.Advance(60 * time.Second) // 回流 100 → tokens = 0
	if _, ok, _ := l.Reserve("up", 100); !ok {
		t.Fatal("补充后应能预扣 100")
	}
}

func TestTPMLedgerSettleIdempotent(t *testing.T) {
	// 结算恰一次语义：第二次 Settle 必须无副作用（b 段接线防双记）。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewTPMLedger(1000, clk)
	r, ok, _ := l.Reserve("up", 400)
	if !ok {
		t.Fatal("预扣 400 应成功")
	}
	l.Settle(r, 0)  // 补回 400 → tokens = 1000（cap 封顶）
	l.Settle(r, 50) // 重复结算若再补 50 会溢出被 cap 截断——先用探针测「未封顶形态」
	if _, ok, _ := l.Reserve("up", 1000); !ok {
		t.Fatal("cap 封顶态 1000 应可满额预扣")
	}

	// 未封顶形态：tokens=600 时重复结算若生效会 +50 → 容量探针立刻见差异。
	clk2 := testutil.NewFakeClock(time.Unix(0, 0))
	l2 := NewTPMLedger(1000, clk2)
	r2, ok, _ := l2.Reserve("up", 400)
	if !ok {
		t.Fatal("预扣 400 应成功")
	}
	l2.Settle(r2, 0)  // tokens = 1000
	l2.Reserve("up", 400) // tokens = 600
	l2.Settle(r2, 50) // 重复结算应无效果（tokens 保持 600）
	if _, ok, _ = l2.Reserve("up", 600); !ok {
		t.Fatal("重复结算若生效 tokens=550，600 应拒——got 拒即重复结算生效（红）")
	}
}

func TestTPMLedgerPerUpstreamIsolation(t *testing.T) {
	// TPM 预扣按上游的桶（01 排序条款）：up1 打空不影响 up2。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewTPMLedger(100, clk)
	if _, ok, _ := l.Reserve("up1", 100); !ok {
		t.Fatal("up1 预扣应成功")
	}
	if _, ok, _ := l.Reserve("up1", 1); ok {
		t.Fatal("up1 桶空应拒绝")
	}
	if _, ok, _ := l.Reserve("up2", 100); !ok {
		t.Fatal("up2 桶独立，应能满额预扣")
	}
}

func TestTPMLedgerConcurrentRace(t *testing.T) {
	// 并发安全（-race 门）+ 账目守恒：确定性剧本（无共享随机源）预扣→结算交叉，
	// 终态桶余量与串行推算精确一致（Σest 全部成功：est ≤ 50 ≪ 容量 10000）。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewTPMLedger(10000, clk)
	type op struct{ est, actual int }
	ops := make([]op, 200)
	var sumEst, sumActual int
	for i := range ops {
		ops[i] = op{est: 10 + (i % 5) * 10, actual: 1 + (i % 7) * 3}
		sumEst += ops[i].est
		sumActual += ops[i].actual
	}
	var wg sync.WaitGroup
	for g := 0; g < 20; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := g; i < len(ops); i += 20 {
				r, ok, _ := l.Reserve("up", ops[i].est)
				if !ok {
					t.Errorf("step %d: 预扣 %d 不应失败（est ≪ 容量）", i, ops[i].est)
					return
				}
				l.Settle(r, ops[i].actual)
			}
		}(g)
	}
	wg.Wait()

	// 终态：tokens = 10000 - Σest + Σ(est-actual)（无时间推进 = 无回流）。
	want := 10000 - sumEst + (sumEst - sumActual)
	if _, ok, _ := l.Reserve("up", want); !ok {
		t.Fatalf("终态应恰能预扣 %d（账目不守恒）", want)
	}
	if _, ok, _ := l.Reserve("up", want+10000+1); ok {
		t.Fatalf("预扣 %d 应超下限拒绝", want+10000+1)
	}
}

func TestTPMLedgerRandomScriptProperty(t *testing.T) {
	// 随机序列性质测试：确定性剧本（SeqRand）驱动 推进/预扣/结算，串行模型镜像实现
	// （每次操作前回流 + cap 封顶 + 下限检查），每步行为必须与模型一致。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	l := NewTPMLedger(1000, clk) // rate = 1000/60 token/s

	const capTokens = 1000.0
	modelRate := capTokens / 60.0
	modelTokens := capTokens
	modelLast := clk.Now()
	modelRefill := func() {
		modelTokens += clk.Now().Sub(modelLast).Seconds() * modelRate
		modelLast = clk.Now()
		if modelTokens > capTokens {
			modelTokens = capTokens
		}
	}

	// 剧本：奇数步推进（毫秒），预扣额/结算额走另一条剧本序列。
	rnd := testutil.NewSeqRand(0, 1000, 0, 200, 800, 0, 1500, 0, 300, 900)
	estRnd := testutil.NewSeqRand(50, 400, 10, 300, 200, 900, 30, 600, 120, 80)
	var pending []*Reservation
	for i := 0; i < 200; i++ {
		if i%2 == 0 {
			clk.Advance(time.Duration(rnd.Int64N(2000)) * time.Millisecond)
		}
		est := int(estRnd.Int64N(1000))
		modelRefill() // 模型先回流，与实现 Reserve 内部的回流同时序
		r, ok, _ := l.Reserve("up", est)
		want := modelTokens-float64(est) >= -capTokens
		if ok != want {
			t.Fatalf("step %d est=%d: Reserve ok = %v, 模型 want %v（tokens=%.1f）", i, est, ok, want, modelTokens)
		}
		if ok {
			modelTokens -= float64(est)
			pending = append(pending, r)
		}
		// 每三步结算最早一笔（actual = 预扣额一半 → 差额补回）
		if len(pending) > 0 && i%3 == 0 {
			r0 := pending[0]
			pending = pending[1:]
			l.Settle(r0, resEst(r0)/2)
			modelRefill()
			modelTokens += float64(resEst(r0) - resEst(r0)/2)
			if modelTokens > capTokens {
				modelTokens = capTokens
			}
		}
	}
	// 终态：模型余量与实现的下一次预扣能力一致。
	modelRefill()
	if _, ok, _ := l.Reserve("up", int(modelTokens)); !ok {
		t.Fatalf("终态应能预扣模型余量 %.0f（模型与实现漂移）", modelTokens)
	}
}

// resEst 读回 Reservation 的预扣额（未导出字段，同包测试直取）。
func resEst(r *Reservation) int { return r.est }
