package retry

import (
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// UpperBound(attempt) = min(cap, base·2^attempt)（attempt 从 0 计）——全抖动的值域上界，
// 也是与对照库（无抖动形态）完全一致的对齐面（验收 4）。
func TestUpperBoundSequence(t *testing.T) {
	b := NewBackoff(500*time.Millisecond, 32*time.Second, testutil.NewSeqRand(0))
	want := []time.Duration{
		500 * time.Millisecond, 1 * time.Second, 2 * time.Second, 4 * time.Second,
		8 * time.Second, 16 * time.Second, 32 * time.Second, 32 * time.Second, // attempt 6 恰达 cap
	}
	for attempt, w := range want {
		if got := b.UpperBound(attempt); got != w {
			t.Fatalf("UpperBound(%d) = %v, want %v", attempt, got, w)
		}
	}
}

func TestUpperBoundClampSmallCap(t *testing.T) {
	b := NewBackoff(time.Millisecond, 4*time.Millisecond, nil)
	want := []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 4 * time.Millisecond}
	for attempt, w := range want {
		if got := b.UpperBound(attempt); got != w {
			t.Fatalf("UpperBound(%d) = %v, want %v", attempt, got, w)
		}
	}
}

// 负 attempt 是编程错误，直接 panic（AGENTS.md：panic 只用于编程错误）。
func TestUpperBoundRejectsNegative(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("UpperBound(-1) 应 panic")
		}
	}()
	NewBackoff(time.Millisecond, time.Second, nil).UpperBound(-1)
}

// 验收 1：1 万次采样落在 [0, min(cap, base·2^n)) 且分布均匀。
// 随机源是 SweepRand 整轮精确遍历 [0, bound) 的 n 等分点，所以分位断言是精确断言（可复现、不抖 CI）。
func TestSampleDistributionTenThousand(t *testing.T) {
	const n = 10000
	ref := NewBackoff(500*time.Millisecond, 32*time.Second, nil)
	for attempt := 0; attempt <= 6; attempt++ {
		bound := int64(ref.UpperBound(attempt))
		b := NewBackoff(500*time.Millisecond, 32*time.Second, testutil.NewSweepRand(n))
		samples := make([]int64, n)
		for i := range samples {
			s := b.Sample(attempt)
			if s < 0 || int64(s) >= bound {
				t.Fatalf("attempt %d 第 %d 次采样 %v 越界 [0,%v)", attempt, i, time.Duration(s), time.Duration(bound))
			}
			samples[i] = int64(s)
		}
		// 整轮恰为 n 等分点：(i·B)/n，i = 0..n-1，严格递增 → 排序后第 k 小 = ((k-1)·B)/n
		for k := int64(1); k <= n; k += 997 {
			want := (k - 1) * bound / n
			if samples[k-1] != want {
				t.Fatalf("attempt %d 分位 k=%d = %v, want %v", attempt, k, time.Duration(samples[k-1]), time.Duration(want))
			}
		}
		if samples[0] != 0 {
			t.Fatalf("attempt %d 最小采样 = %v, want 0", attempt, time.Duration(samples[0]))
		}
		if samples[n-1] != (n-1)*bound/n {
			t.Fatalf("attempt %d 最大采样 = %v, want %v", attempt, time.Duration(samples[n-1]), time.Duration((n-1)*bound/n))
		}
	}
}

// 随机序列性质测试（固定种子，可复现）：任意采样都落在值域内，且粗粒度分布合理。
func TestSampleBoundedPropertySeeded(t *testing.T) {
	rng := rand.New(rand.NewPCG(2026, 1222)) // *rand.Rand 自带 Int63n，直接满足 testutil.Rand
	b := NewBackoff(500*time.Millisecond, 32*time.Second, rng)
	for attempt := 0; attempt < 4; attempt++ {
		bound := b.UpperBound(attempt)
		var belowHalf int
		const total = 1000
		for i := 0; i < total; i++ {
			s := b.Sample(attempt)
			if s < 0 || s >= bound {
				t.Fatalf("attempt %d 采样 %v 越界 [0,%v)", attempt, s, bound)
			}
			if s < bound/2 {
				belowHalf++
			}
		}
		// 固定种子 → 该比例是确定值；断言写宽（0.4–0.6）只为守住「均匀」的方向
		if belowHalf < total*2/5 || belowHalf > total*3/5 {
			t.Fatalf("attempt %d 落在前半区比例 = %d/%d, 偏离均匀", attempt, belowHalf, total)
		}
	}
}

// 并发安全（-race，AGENTS.md 对退避的要求）：默认全局随机源（nil 注入）可被多 goroutine 共享采样。
func TestSampleConcurrent(t *testing.T) {
	b := NewBackoff(500*time.Millisecond, 32*time.Second, nil)
	bound := b.UpperBound(3)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 2000; i++ {
				s := b.Sample(3)
				if s < 0 || s >= bound {
					t.Errorf("并发采样 %v 越界 [0,%v)", s, bound)
					return
				}
			}
		}()
	}
	wg.Wait()
}
