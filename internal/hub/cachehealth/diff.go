package cachehealth

// 相邻轮的分层 diff 判定与命中率口径（T2.5a）。纯函数、零依赖（不 import protocol /
// telemetry / store——调用方各自映射 Turn / Sums），判定结果只描述「已存哈希上看到
// 什么」，封顶截断导致的不可知如实标注，绝不冒充全序列可比。

// Verdict 是一层结构的相邻轮判定。零值 Unknown =「无信息」（任一侧没有该层哈希：
// 老库行、解析失败、字段缺失、以及逐轮视图的首轮）——绝不解读为「无变化」。
type Verdict string

const (
	VerdictUnknown       Verdict = ""             // 无信息
	VerdictUnchanged     Verdict = "unchanged"    // 已存哈希逐项一致且可比全
	VerdictChanged       Verdict = "changed"      // system / tools：已存哈希出现分歧
	VerdictIncomparable  Verdict = "incomparable" // 封顶截断：存储段一致但尾部不可知
	VerdictAppendOnly    Verdict = "append_only"  // messages：前缀成立且总数增长
	VerdictPrefixChanged Verdict = "prefix_changed"
	// messages：存储段出现分歧，或序列缩短（含压缩裁剪）——对话不再纯追加
)

// Turn 是一轮请求的分层身份哈希（store.SessionTurn / telemetry.Event 的映射形态）。
type Turn struct {
	SystemHashes  []string
	SystemTotal   int
	ToolsHashes   []string
	ToolsTotal    int
	MessageHashes []string
	MessageTotal  int
}

// TurnDiff 是相邻两轮的判定结果。TailUnverified = 任一侧任一层存在封顶尾巴——
// 判定只覆盖已存哈希；「尾部未比对」不是缺陷，是哈希封顶（MaxLayerFacts）的诚实边界。
type TurnDiff struct {
	System         Verdict `json:"system"`
	Tools          Verdict `json:"tools"`
	Messages       Verdict `json:"messages"`
	TailUnverified bool    `json:"tail_unverified"`
}

// DiffTurns 判定 prev → cur 的逐层变化。各层独立判定；序列缩短按「对话不再纯追加」
// 归入 PrefixChanged（02 口径四类变化层之一）。
func DiffTurns(prev, cur Turn) TurnDiff {
	return TurnDiff{
		System:         diffLayer(prev.SystemHashes, prev.SystemTotal, cur.SystemHashes, cur.SystemTotal, false),
		Tools:          diffLayer(prev.ToolsHashes, prev.ToolsTotal, cur.ToolsHashes, cur.ToolsTotal, false),
		Messages:       diffLayer(prev.MessageHashes, prev.MessageTotal, cur.MessageHashes, cur.MessageTotal, true),
		TailUnverified: cappedTail(prev) || cappedTail(cur),
	}
}

// diffLayer 判定一层的相邻变化。msgs 决定词表（messages 有 append/prefix 语义，
// system/tools 只分「变了没变」）：
//   - 任一侧无信息 → Unknown；
//   - 已存段出现分歧 → PrefixChanged（messages）/ Changed（system、tools）；
//   - 一侧封顶（Total > 已存项数）：总数持平 → Incomparable（尾部内容不可知），
//     否则按总数走向给 AppendOnly / PrefixChanged（messages）或 Changed（其它层）；
//   - 全可比：总数相等 Unchanged，增长 AppendOnly / Changed，缩短 PrefixChanged。
func diffLayer(prevH []string, prevT int, curH []string, curT int, msgs bool) Verdict {
	if len(prevH) == 0 || len(curH) == 0 {
		return VerdictUnknown
	}
	n := min(len(prevH), len(curH))
	for i := 0; i < n; i++ {
		if prevH[i] != curH[i] {
			if msgs {
				return VerdictPrefixChanged
			}
			return VerdictChanged
		}
	}
	// 已存段一致。一侧封顶且总数持平：存储段之外不可知，只能如实判 incomparable。
	if (prevT > len(prevH) || curT > len(curH)) && curT == prevT {
		return VerdictIncomparable
	}
	switch {
	case curT > prevT:
		if msgs {
			return VerdictAppendOnly
		}
		return VerdictChanged
	case curT < prevT:
		if msgs {
			return VerdictPrefixChanged
		}
		return VerdictChanged
	default:
		return VerdictUnchanged
	}
}

// cappedTail 报告一轮是否带封顶尾巴（Total 超过已存哈希数）。
func cappedTail(t Turn) bool {
	return t.SystemTotal > len(t.SystemHashes) ||
		t.ToolsTotal > len(t.ToolsHashes) ||
		t.MessageTotal > len(t.MessageHashes)
}

// Sums 是命中率口径的四项输入侧 token 合计（拍板口径 1）。输出不在结构里——
// 结构上就进不了分母。
type Sums struct {
	Input        int64
	CacheRead    int64
	CacheWrite5m int64
	CacheWrite1h int64
}

// HitRate 按拍板口径 1 计算命中率：分子 = 缓存读，分母 = 未缓存输入 + 缓存读 +
// 两类缓存写（输入侧全部）。分母非正时返回 ok=false——调用方显示「—」或 null，
// 不出误导性的 0%。
func HitRate(s Sums) (float64, bool) {
	denom := s.Input + s.CacheRead + s.CacheWrite5m + s.CacheWrite1h
	if denom <= 0 {
		return 0, false
	}
	return float64(s.CacheRead) / float64(denom), true
}
