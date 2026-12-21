package cachehealth

// T2.5a 红阶段：相邻轮的分层 diff 判定（02 验收 2：每种变化层有构造用例）与命中率
// 口径（拍板口径 1：分母 = 未缓存输入 + 缓存读 + 两类缓存写；输出不进分母——结构上
// Sums 就没有输出字段）。封顶截断的诚实语义：只比对已存哈希，尾部存疑如实标注。

import (
	"fmt"
	"testing"
)

// mkTurn 构造一轮的分层哈希。
func mkTurn(sys []string, sysT int, tools []string, toolT int, msgs []string, msgT int) Turn {
	return Turn{
		SystemHashes: sys, SystemTotal: sysT,
		ToolsHashes: tools, ToolsTotal: toolT,
		MessageHashes: msgs, MessageTotal: msgT,
	}
}

// seq 造 n 个互不相同的哈希串。
func seq(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s%03d", prefix, i)
	}
	return out
}

func TestDiffTurns_Table(t *testing.T) {
	full := func(prefix string, n int) ([]string, int) { return seq(prefix, n), n }
	s1, s1t := full("s", 1)
	s2, s2t := full("s", 1) // 与 s1 内容不同的另一个 system 哈希
	t1, t1t := full("t", 2)
	t2, t2t := full("u", 2) // 与 t1 不同的 tools 序列
	mAB, mABt := full("m", 2)
	mABC, mABCt := full("m", 3) // 前 2 项与 mAB 相同 + 追加
	mAX, mAXt := []string{seq("m", 2)[0], "changed"}, 2

	cases := []struct {
		name             string
		prev, cur        Turn
		sys, tools, msgs Verdict
		tailUnverified   bool
	}{
		{"无变化", mkTurn(s1, s1t, t1, t1t, mAB, mABt), mkTurn(s1, s1t, t1, t1t, mAB, mABt),
			VerdictUnchanged, VerdictUnchanged, VerdictUnchanged, false},
		{"仅追加", mkTurn(s1, s1t, t1, t1t, mAB, mABt), mkTurn(s1, s1t, t1, t1t, mABC, mABCt),
			VerdictUnchanged, VerdictUnchanged, VerdictAppendOnly, false},
		{"前缀变化（中段改动）", mkTurn(s1, s1t, t1, t1t, mAB, mABt), mkTurn(s1, s1t, t1, t1t, mAX, mAXt),
			VerdictUnchanged, VerdictUnchanged, VerdictPrefixChanged, false},
		{"system 变", mkTurn(s1, s1t, t1, t1t, mAB, mABt), mkTurn(s2, s2t, t1, t1t, mAB, mABt),
			VerdictChanged, VerdictUnchanged, VerdictUnchanged, false},
		{"tools 变", mkTurn(s1, s1t, t1, t1t, mAB, mABt), mkTurn(s1, s1t, t2, t2t, mAB, mABt),
			VerdictUnchanged, VerdictChanged, VerdictUnchanged, false},
		{"system+tools 同变且追加", mkTurn(s1, s1t, t1, t1t, mAB, mABt), mkTurn(s2, s2t, t2, t2t, mABC, mABCt),
			VerdictChanged, VerdictChanged, VerdictAppendOnly, false},
		{"前轮无信息→全未知", Turn{}, mkTurn(s1, s1t, t1, t1t, mAB, mABt),
			VerdictUnknown, VerdictUnknown, VerdictUnknown, false},
		{"当轮某层无信息→该层未知", mkTurn(s1, s1t, t1, t1t, mAB, mABt), mkTurn(s1, s1t, nil, 0, mABC, mABCt),
			VerdictUnchanged, VerdictUnknown, VerdictAppendOnly, false},
		{"序列缩短→前缀变化", mkTurn(s1, s1t, t1, t1t, mABC, mABCt), mkTurn(s1, s1t, t1, t1t, mAB, mABt),
			VerdictUnchanged, VerdictUnchanged, VerdictPrefixChanged, false},
	}
	for _, tc := range cases {
		d := DiffTurns(tc.prev, tc.cur)
		if d.System != tc.sys || d.Tools != tc.tools || d.Messages != tc.msgs {
			t.Fatalf("%s: got sys=%s tools=%s msgs=%s, want %s/%s/%s",
				tc.name, d.System, d.Tools, d.Messages, tc.sys, tc.tools, tc.msgs)
		}
		if d.TailUnverified != tc.tailUnverified {
			t.Fatalf("%s: TailUnverified = %v, want %v", tc.name, d.TailUnverified, tc.tailUnverified)
		}
	}
}

func TestDiffTurns_CappedSequences(t *testing.T) {
	const cap = 256
	stored := seq("m", cap)
	// 前 256 项一致、总数 300 → 310：判定追加但尾部未比对（诚实标注）
	prev := mkTurn(nil, 0, nil, 0, stored, 300)
	cur := mkTurn(nil, 0, nil, 0, stored, 310)
	d := DiffTurns(prev, cur)
	if d.Messages != VerdictAppendOnly || !d.TailUnverified {
		t.Fatalf("封顶追加应 append_only + TailUnverified: %+v", d)
	}
	// 前 256 项一致、总数同为 300：尾部内容不可知 → incomparable
	d = DiffTurns(prev, mkTurn(nil, 0, nil, 0, stored, 300))
	if d.Messages != VerdictIncomparable || !d.TailUnverified {
		t.Fatalf("封顶同总数应 incomparable + TailUnverified: %+v", d)
	}
	// 存储段内出现分歧：判定是确定的（changed 语义），尾部标注仍如实
	diverged := append(append([]string{}, stored[:10]...), "changed")
	diverged = append(diverged, stored[11:]...)
	curChanged := mkTurn(nil, 0, nil, 0, diverged, 300)
	d = DiffTurns(prev, curChanged)
	if d.Messages != VerdictPrefixChanged || !d.TailUnverified {
		t.Fatalf("封顶段内分歧应 prefix_changed + TailUnverified: %+v", d)
	}
}

func TestHitRate(t *testing.T) {
	cases := []struct {
		name string
		in   Sums
		rate float64
		ok   bool
	}{
		{"常规", Sums{Input: 600, CacheRead: 400}, 0.4, true},
		{"缓存写进分母", Sums{Input: 600, CacheRead: 400, CacheWrite5m: 100}, 400.0 / 1100.0, true},
		{"全命中", Sums{CacheRead: 100}, 1, true},
		{"全零→不可计", Sums{}, 0, false},
	}
	for _, tc := range cases {
		rate, ok := HitRate(tc.in)
		if !ok {
			t.Fatalf("%s: ok=false", tc.name)
		}
		if diff := rate - tc.rate; diff < -1e-9 || diff > 1e-9 {
			t.Fatalf("%s: rate = %v, want %v", tc.name, rate, tc.rate)
		}
	}
	if _, ok := HitRate(Sums{}); ok {
		t.Fatalf("分母为零必须 ok=false（输出 — / null，不出 0%）")
	}
}
