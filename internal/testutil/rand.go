package testutil

// Rand 是随机数注入接口：返回 [0, n) 内的 int64（n<=0 时为 0），语义与 math/rand 的
// Int63n 一致、命名随 math/rand/v2。math/rand/v2 的 *rand.Rand 自带该方法，可直接注入。
// 两个假实现都只面向单 goroutine 的确定性剧本；并发场景由被测方注入并发安全的真实源
// （retry 包的默认源）或调用方自行加锁，-race 下有覆盖。
type Rand interface {
	Int64N(n int64) int64
}

// SeqRand 按序循环返回注入的值序列——把「随机」变成确定剧本；空序列恒返回 0。
// 值本身是否落在合法区间由调用方保证（本类型只负责剧本，不校验上界）。
type SeqRand struct {
	vals []int64
	i    int64
}

// NewSeqRand 以注入序列构造。
func NewSeqRand(vals ...int64) *SeqRand {
	return &SeqRand{vals: vals}
}

// Int64N 实现 Rand：返回剧本中的下一个值（循环），忽略上界。
func (r *SeqRand) Int64N(n int64) int64 {
	_ = n
	if len(r.vals) == 0 {
		return 0
	}
	v := r.vals[r.i%int64(len(r.vals))]
	r.i++
	return v
}

// SweepRand 把 [0, bound) 均分成 n 份，第 i 次调用返回第 i mod n 个等分点——
// 每整轮精确遍历全部等分点一次，分布断言因此是精确断言而非统计断言（验收 1）。
type SweepRand struct {
	n int64
	i int64
}

// NewSweepRand 以等分数 n 构造；n<=0 时恒返回 0。
func NewSweepRand(n int64) *SweepRand {
	return &SweepRand{n: n}
}

// Int64N 实现 Rand：返回本轮的第 i 个等分点 (i mod n)·bound/n。
func (r *SweepRand) Int64N(bound int64) int64 {
	if bound <= 0 || r.n <= 0 {
		return 0
	}
	v := (r.i % r.n) * bound / r.n
	r.i++
	return v
}
