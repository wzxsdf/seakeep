package anthropic

// 请求体逐层身份哈希（T2.5a）：system / tools / messages 的逐元素「结构哈希」序列，
// 供缓存健康做相邻轮的分层 diff（01 §8.3——归因只有网关能做）。ADR-0009 结账过的
// 边界：哈希的是原始 JSON 切片的 SHA-256 截短，不是内容、不可反推内容；解析只读、
// 失败置零值，绝不影响字节转发与请求结果（T2.4a ResponseFacts 同款纪律）。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// MaxLayerFacts 是单层序列保留哈希的上限。保留**前**缀（前缀比较靠头部），超出部分
// 只计数不哈希（Total 承载真实项数）——超长对话的尾部比对如实降级为「未比对」，
// 消费方（cachehealth / cli）标注，不静默冒充全序列可比。
const MaxLayerFacts = 256

// LayerSeq 是一层结构的身份哈希序列。同一客户端同一会话内未变层的原始字节逐轮
// 稳定，前缀比较因此成立；不做规范化重序列化——diff 只在同会话相邻两请求间进行，
// 跨客户端的格式差异无关。64 位截短在个人流量规模碰撞可忽略。
type LayerSeq struct {
	Hashes []string `json:"hashes,omitempty"` // 最多 MaxLayerFacts 项（保留前缀）；16 hex 小写
	Total  int      `json:"total"`            // 实际项数（含未哈希的封顶尾巴）；0 = 该层无信息
}

// LayerFacts 是请求体的逐层身份摘要。OK=false = 请求体不是合法 JSON 对象（三层置零）。
type LayerFacts struct {
	OK       bool
	System   LayerSeq
	Tools    LayerSeq
	Messages LayerSeq
}

// ParseLayerFacts 只读解析请求体并计算逐层身份哈希。顶层不是 JSON 对象时返回
// 包装过的 ErrInvalidBody（与 ParseRequest 同款）；各层独立解析——一层形态不符
// （非 string / 非数组）按 parseSystem 先例置空该层，不报错、不牵连其它层。
func ParseLayerFacts(body []byte) (LayerFacts, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return LayerFacts{}, fmt.Errorf("%w：%w", ErrInvalidBody, err)
	}
	f := LayerFacts{OK: true}
	f.System = layerSeqOf(top["system"], true)
	f.Tools = layerSeqOf(top["tools"], false)
	f.Messages = layerSeqOf(top["messages"], false)
	return f, nil
}

// layerSeqOf 取一层的哈希序列：数组逐元素；标量形态仅 system 的 string 形态视为
// 单元素（Claude Code 的 system 两形态，facts.md 2026-12-14）；其余形态置空。
func layerSeqOf(raw json.RawMessage, scalarAsString bool) LayerSeq {
	if raw == nil {
		return LayerSeq{}
	}
	var elems []json.RawMessage
	if err := json.Unmarshal(raw, &elems); err == nil {
		return seqFromElems(elems)
	}
	if scalarAsString {
		var str string
		if err := json.Unmarshal(raw, &str); err == nil {
			return LayerSeq{Hashes: []string{hashShort(raw)}, Total: 1}
		}
	}
	return LayerSeq{}
}

// seqFromElems 把元素切片封顶取前缀哈希；Total 不丢尾巴计数。
func seqFromElems(elems []json.RawMessage) LayerSeq {
	seq := LayerSeq{Total: len(elems)}
	n := len(elems)
	if n > MaxLayerFacts {
		n = MaxLayerFacts
	}
	if n > 0 {
		seq.Hashes = make([]string, n)
		for i := 0; i < n; i++ {
			seq.Hashes[i] = hashShort(elems[i])
		}
	}
	return seq
}

func hashShort(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:16]
}
