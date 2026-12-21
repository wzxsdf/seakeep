package cachehealth

// 官方参数配置表（拍板口径 3：Go 数据表而非散落的硬编码；02 验收 3：复核并记录
// 断点上限与价格倍率）。数值逐项对齐官方文档当日取证值（来源与日期在 Profile.Source
// 与 docs/facts.md）——改值必先复核官方文档，并同步 facts.md 与本表测试。

import "time"

// Profile 是一个提供商/线协议档位的缓存参数。T2.5b 只消费 TTL（hint 判定）；
// 其余字段为 T6 兼容性体检（check）备查——先入表入文档，届时复用。
type Profile struct {
	Name                string        // 档位名（线协议 + 来源平台）
	MaxBreakpoints      int           // cache_control 断点数量上限（显式 + 自动缓存共享额度）
	MinCacheablePrefix  string        // 最小可缓存前缀（逐模型，非单一值——官方逐模型表为准）
	TTL5m               time.Duration // 默认 TTL（cache_control 的 "5m"；命中即刷新）
	TTL1h               time.Duration // 扩展 TTL（cache_control 的 "1h"，写价更贵）
	WritePrice5m        float64       // 5m 缓存写相对基础输入价的倍率
	WritePrice1h        float64       // 1h 缓存写倍率
	ReadPrice           float64       // 缓存读倍率（标准档）
	ReadPriceExceptions string        // 读价逐模型例外（官方脚注的如实记录）
	Source              string        // 取证来源与日期
}

// Official 返回 Anthropic Messages 线协议的官方档。TTL（5m/1h）是 cache_control 的
// 线协议取值集合、不随模型变；写价 1.25×/2× 与读价 0.1× 是官方定价；最小可缓存
// 前缀逐模型不同（512–4096），因此是备注字段而非数值——诚实于「单一数字不存在」。
func Official() Profile {
	return Profile{
		Name:                "anthropic-messages（Claude API 官方）",
		MaxBreakpoints:      4,
		MinCacheablePrefix:  "逐模型 512–4096 tokens（低于下限不报错、不缓存；以官方逐模型表为准）",
		TTL5m:               5 * time.Minute,
		TTL1h:               time.Hour,
		WritePrice5m:        1.25,
		WritePrice1h:        2.0,
		ReadPrice:           0.1,
		ReadPriceExceptions: "读价逐模型例外（官方脚注）：Fable/Mythos 5.1–5.2 = 0.025×、Opus/Sonnet 5.5 = 0.05×；其余模型标准 0.1×",
		Source:              "https://platform.claude.com/docs/en/build-with-claude/prompt-caching（2026-12-21 取证）",
	}
}
