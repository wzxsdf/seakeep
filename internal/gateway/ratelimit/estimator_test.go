package ratelimit

import (
	"strings"
	"testing"
)

// ---- T3.6a：TPM 估算器（口径 3：注入接口 + 默认启发式——CJK≈1、其它≈0.25 token/字符）----

func TestHeuristicEstimator(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want int
	}{
		{"空体", "", 0},
		{"纯 ASCII 4 字符=1", "abcd", 1},
		{"汉字每字符 1", "你好", 2},
		{"假名每字符 1", "アイウエオ", 5},
		{"混合（0.25+1+0.25 → ceil 1.5 = 2）", "a你b", 2},
		{"汉字+ASCII（2 + 5×0.25=1.25 → ceil 3.25 = 4）", "你好world", 4},
		{"标点按其它字符（0.25+1+0.25+0.25 → ceil 1.75 = 2）", "a你。b", 2}, // 「。」是 CJK 标点但非 CJK 文字
		{"全汉字", "测试测试", 4},
	}
	for _, tc := range cases {
		var e HeuristicEstimator
		if got := e.Estimate([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: Estimate(%q) = %d, want %d", tc.name, tc.body, got, tc.want)
		}
	}
}

func TestEstimatorNonEmptyAtLeastOne(t *testing.T) {
	// 非 0 字节体估值 ≥ 1（ceil 语义），随追加单调不减（预扣只影响额度不影响正确性，
	// 但估算必须保守方向可用——单调是注入接口的基本契约）。
	var e HeuristicEstimator
	base := "中文 body with ascii"
	prev := e.Estimate([]byte(base))
	if prev < 1 {
		t.Fatalf("非空体估值 = %d, want ≥ 1", prev)
	}
	for _, suffix := range []string{"a", "更", strings.Repeat("x", 100)} {
		got := e.Estimate([]byte(base + suffix))
		if got < prev {
			t.Fatalf("追加 %q 后估值 %d < 原值 %d（单调破）", suffix, got, prev)
		}
		prev = got
	}
}
