package ratelimit

import (
	"testing"

	"golang.org/x/time/rate"
)

// ---- T3.6a：对照基准（验收 2：吞吐对照——x/time/rate 仅 _test.go，ADR-0007）----
// 双方同配额（超大桶避免拒绝干扰计时），比较单次 Allow 的吞吐与分配；
// 延迟分布对照随证据节的 -benchtime 跑数一并呈现（基准报告，不要求一致）。

func BenchmarkRPMAllow(b *testing.B) {
	l := NewRPMLimiter(1_000_000_000, wallClock{})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ok, _ := l.Allow("up", "bench-key"); !ok {
			b.Fatal("超大桶不应拒绝")
		}
	}
}

func BenchmarkXRateAllow(b *testing.B) {
	l := rate.NewLimiter(rate.Limit(1_000_000_000.0/60.0), 1_000_000_000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !l.Allow() {
			b.Fatal("超大桶不应拒绝")
		}
	}
}
