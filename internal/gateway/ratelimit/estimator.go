package ratelimit

import (
	"math"
	"unicode"
)

// Estimator 是 TPM 预扣的估算注入接口（口径 3）：b 段按请求体调用，
// 测试可钉住行为，将来可替换为 count_tokens 精确值（随 T3.7 挂账）。
// 实现必须无状态并发安全；返回值必须 ≥ 0。
type Estimator interface {
	Estimate(body []byte) int
}

// HeuristicEstimator 默认启发式（01 §6.6）：CJK 文字字符约 1 token、其它字符
// 约 0.25 token/字符，向上取整。估算只影响预扣额、不影响正确性（结算以
// usage 为准），方向上宁高勿低——高估由结算补回，低估会挤压后续请求。
type HeuristicEstimator struct{}

// Estimate 实现 Estimator。空体返回 0；非法 UTF-8 字节按普通字符计。
func (HeuristicEstimator) Estimate(body []byte) int {
	if len(body) == 0 {
		return 0
	}
	var sum float64
	for _, r := range string(body) {
		if isCJKText(r) {
			sum += 1
		} else {
			sum += 0.25
		}
	}
	return int(math.Ceil(sum))
}

// isCJKText 判断是否 CJK 文字（汉/假名/谚文——01 的「CJK 字符」指文字而非标点；
// CJK 标点与全角符号按普通字符 0.25 计）。
func isCJKText(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r)
}
