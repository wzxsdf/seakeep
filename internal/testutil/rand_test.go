package testutil

import "testing"

// SeqRand：按序循环返回注入的值序列——决策类测试用它把「随机」变成确定剧本。
func TestSeqRandCycles(t *testing.T) {
	r := NewSeqRand(5, 7)
	want := []int64{5, 7, 5, 7}
	for i, w := range want {
		if got := r.Int64N(100); got != w {
			t.Fatalf("第 %d 次采样 = %d, want %d", i, got, w)
		}
	}
}

func TestSeqRandEmpty(t *testing.T) {
	r := NewSeqRand()
	if got := r.Int64N(10); got != 0 {
		t.Fatalf("空序列采样 = %d, want 0", got)
	}
}

// SweepRand：第 i 次调用（i 取模 n）返回 (i mod n)·bound/n——
// 每整轮把 [0, bound) 均分成 n 份精确遍历一次，验收 1 的分位断言因此是精确断言而非统计断言。
func TestSweepRandUniformCycle(t *testing.T) {
	const n = 10
	r := NewSweepRand(n)
	for i := 0; i < 2*n; i++ {
		want := int64(i%n) * 1000 / n
		if got := r.Int64N(1000); got != want {
			t.Fatalf("第 %d 次采样 = %d, want %d", i, got, want)
		}
	}
}

func TestSweepRandEdgeBounds(t *testing.T) {
	r := NewSweepRand(4)
	if got := r.Int64N(1); got != 0 {
		t.Fatalf("bound=1 采样 = %d, want 0", got)
	}
	if got := r.Int64N(0); got != 0 {
		t.Fatalf("bound=0 采样 = %d, want 0", got)
	}
}
