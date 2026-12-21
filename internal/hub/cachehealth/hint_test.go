package cachehealth

// T2.5b 红阶段：TTL 疑似过期归因提示（02 T2.5：append_only 却仍大量缓存写 +
// 间隔超过 TTL → 疑似过期）。口径要点：TTL 取**上一轮**写入的类型（上一轮写入
// 的缓存条目才存在过期问题）；间隔 = 两轮库内 ts（收尾时刻）之差——官方文档
// 明确生命周期从请求开始计时、命中即刷新，收尾间隔是「真过期」的充分不必要
// 条件（不会误报、可能漏报）——注释与 E5 局限都如实写。

import (
	"testing"
	"time"
)

func TestHintFor_Table(t *testing.T) {
	const (
		m5 = 5 * time.Minute
		h1 = time.Hour
	)
	cases := []struct {
		name    string
		in      HintInput
		expired bool
		ttl     time.Duration
	}{
		{"纯追加+上轮5m写+间隔超TTL→疑似过期",
			HintInput{Messages: VerdictAppendOnly, Gap: 10 * m5, PrevWrite5m: 500}, true, m5},
		{"纯追加+间隔未超TTL→不提示",
			HintInput{Messages: VerdictAppendOnly, Gap: 4 * time.Minute, PrevWrite5m: 500}, false, 0},
		{"间隔恰等于TTL→不提示（须严格大于）",
			HintInput{Messages: VerdictAppendOnly, Gap: m5, PrevWrite5m: 500}, false, 0},
		{"上轮1h写+间隔超1h→按1h判定",
			HintInput{Messages: VerdictAppendOnly, Gap: h1 + time.Minute, PrevWrite1h: 300}, true, h1},
		{"上轮1h写+间隔超5m但未超1h→不提示",
			HintInput{Messages: VerdictAppendOnly, Gap: 10 * m5, PrevWrite1h: 300}, false, 0},
		{"上轮两类都写→取min（5m）",
			HintInput{Messages: VerdictAppendOnly, Gap: 6 * m5, PrevWrite5m: 100, PrevWrite1h: 100}, true, m5},
		{"判定非追加（system变化+追加除外——messages仍是append_only才触发）",
			HintInput{Messages: VerdictAppendOnly, Gap: h1, PrevWrite5m: 1}, true, m5},
		{"messages前缀变化→不触发",
			HintInput{Messages: VerdictPrefixChanged, Gap: h1, PrevWrite5m: 500}, false, 0},
		{"messages无变化→不触发",
			HintInput{Messages: VerdictUnchanged, Gap: h1, PrevWrite5m: 500}, false, 0},
		{"messages无信息（首轮）→不触发",
			HintInput{Messages: VerdictUnknown, Gap: h1, PrevWrite5m: 500}, false, 0},
		{"间隔为零/无上轮→不触发",
			HintInput{Messages: VerdictAppendOnly, Gap: 0, PrevWrite5m: 500}, false, 0},
		{"上轮没写缓存→不触发（没写就谈不上过期）",
			HintInput{Messages: VerdictAppendOnly, Gap: h1, PrevWrite5m: 0, PrevWrite1h: 0}, false, 0},
	}
	for _, tc := range cases {
		h := HintFor(tc.in)
		if h.Expired != tc.expired || h.TTL != tc.ttl {
			t.Fatalf("%s: got expired=%v ttl=%v, want %v/%v", tc.name, h.Expired, h.TTL, tc.expired, tc.ttl)
		}
	}
}

func TestHintFor_CacheWriteAmountIrrelevant(t *testing.T) {
	// 「大量缓存写」的机械口径：只要上一轮写过（>0）就具备过期前提——写量的多寡
	// 不改变判定（过期与否由间隔决定；量级在表格里如实展示，不进判定）。
	small := HintInput{Messages: VerdictAppendOnly, Gap: time.Hour, PrevWrite5m: 1}
	large := HintInput{Messages: VerdictAppendOnly, Gap: time.Hour, PrevWrite5m: 1_000_000}
	if !HintFor(small).Expired || !HintFor(large).Expired {
		t.Fatalf("写过缓存且超 TTL 的追加轮都应提示（与写量无关）")
	}
	zero := HintInput{Messages: VerdictAppendOnly, Gap: time.Hour}
	if HintFor(zero).Expired {
		t.Fatalf("上一轮零写入不应提示")
	}
}
