package cachehealth

// TTL 疑似过期归因提示（02 T2.5：append_only 却仍大量缓存写 + 间隔超过 TTL →
// 疑似过期）。口径与诚实边界：
//   - TTL 取**上一轮**写入的类型——上一轮写入的缓存条目才存在「这一轮过期了没」；
//     两类都写时取更短的 5m（先过期的是它）。
//   - 「大量缓存写」的机械口径：上一轮写过（>0）即具备过期前提——过期与否由间隔
//     决定，写量多寡不进判定（量级在逐轮表格里如实展示）。
//   - 间隔 = 两轮库内 ts（**收尾时刻**）之差。官方文档明确：缓存生命周期从**请求
//     开始**计时、命中即刷新——因此收尾间隔是「真过期」的充分不必要条件：不会误报
//     （间隔超 TTL 则真实流逝必然超），可能漏报（上轮生成耗时吃掉了 TTL 时）。
//     E5 报告的局限节按此如实写。

import "time"

// Hint 是一轮的归因提示判定。Expired=false 时 TTL 为 0（不适用，调用方输出 null/—）。
type Hint struct {
	Expired bool
	TTL     time.Duration // 触发判定所用的 TTL；不适用时 0
}

// HintInput 是判定的输入（调用方从相邻两轮的库行装配）。
type HintInput struct {
	Messages    Verdict       // 相邻轮 messages 判定；仅 AppendOnly 触发
	Gap         time.Duration // 上一轮收尾 → 本轮收尾；无上一轮为 0
	PrevWrite5m int64         // 上一轮 5m 缓存写入 tokens
	PrevWrite1h int64         // 上一轮 1h 缓存写入 tokens
}

// HintFor 判定「纯追加但疑似整体过期」：对话前缀未变（append_only），上一轮写入
// 的缓存按其 TTL 已经过期，于是本轮整段前缀重新计费写入——这正是「隔久了继续
// 旧会话」最贵的形态。
func HintFor(in HintInput) Hint {
	if in.Messages != VerdictAppendOnly || in.Gap <= 0 ||
		(in.PrevWrite5m <= 0 && in.PrevWrite1h <= 0) {
		return Hint{}
	}
	p := Official()
	ttl := p.TTL5m
	if in.PrevWrite5m <= 0 {
		ttl = p.TTL1h
	}
	if in.Gap > ttl {
		return Hint{Expired: true, TTL: ttl}
	}
	return Hint{}
}
