package anthropic

// T2.5a 红阶段：请求体逐层身份哈希（system / tools / messages 的原始 JSON 切片
// SHA-256 截短 16 hex——ADR-0009 的「结构哈希」，不是内容）。期望哈希用测试自己的
// crypto/sha256 对照算出，不与实现共享算式；raw 切片由 stdlib json.RawMessage 原样
// 切出（与实现的取材方式一致——被测的是走层/封顶/形态分派，不是切片本身）。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// shortHash 是测试侧的对照实现：原始字节的 SHA-256 截短 16 hex。
func shortHash(t *testing.T, raw string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:16]
}

// rawElems 把 JSON 数组文本切成逐元素原始字节串（顺序保留）。
func rawElems(t *testing.T, raw string) []string {
	t.Helper()
	var elems []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &elems); err != nil {
		t.Fatalf("测试装置切片数组失败: %v", err)
	}
	out := make([]string, len(elems))
	for i, e := range elems {
		out[i] = string(e)
	}
	return out
}

// assertSeq 断言一层序列的哈希与总数与期望元素一一对应。
func assertSeq(t *testing.T, name string, seq LayerSeq, elems []string) {
	t.Helper()
	if seq.Total != len(elems) {
		t.Fatalf("%s Total = %d, want %d", name, seq.Total, len(elems))
	}
	if len(seq.Hashes) != len(elems) {
		t.Fatalf("%s 序列长度 = %d, want %d", name, len(seq.Hashes), len(elems))
	}
	for i := range elems {
		if want := shortHash(t, elems[i]); seq.Hashes[i] != want {
			t.Fatalf("%s[%d] 哈希 = %s, want %s", name, i, seq.Hashes[i], want)
		}
	}
}

func TestLayerFacts_StringSystem(t *testing.T) {
	body := []byte(`{"model":"m","system":"你是本地网关","messages":[]}`)
	f, err := ParseLayerFacts(body)
	if err != nil {
		t.Fatalf("ParseLayerFacts: %v", err)
	}
	if !f.OK {
		t.Fatalf("合法 JSON 对象应 OK=true")
	}
	assertSeq(t, "system", f.System, []string{`"你是本地网关"`})
	if len(f.Tools.Hashes) != 0 || f.Tools.Total != 0 {
		t.Fatalf("缺 tools 应为空序列: %+v", f.Tools)
	}
	if len(f.Messages.Hashes) != 0 || f.Messages.Total != 0 {
		t.Fatalf("messages:[] 应为空序列: %+v", f.Messages)
	}
}

func TestLayerFacts_ArrayLayers(t *testing.T) {
	sys := `[{"type":"text","text":"s1"},{"type":"text","text":"s2"}]`
	tools := `[{"name":"read"},{"name":"edit","input_schema":{"type":"object"}}]`
	msgs := `[{"role":"user","content":"q1"},{"role":"assistant","content":"a1"},{"role":"user","content":"q2"}]`
	body := []byte(`{"model":"m","system":` + sys + `,"tools":` + tools + `,"messages":` + msgs + `}`)
	f, err := ParseLayerFacts(body)
	if err != nil {
		t.Fatalf("ParseLayerFacts: %v", err)
	}
	assertSeq(t, "system", f.System, rawElems(t, sys))
	assertSeq(t, "tools", f.Tools, rawElems(t, tools))
	assertSeq(t, "messages", f.Messages, rawElems(t, msgs))
}

func TestLayerFacts_MissingFields(t *testing.T) {
	f, err := ParseLayerFacts([]byte(`{"model":"m","max_tokens":16}`))
	if err != nil || !f.OK {
		t.Fatalf("合法对象不应出错: %v %+v", err, f)
	}
	if len(f.System.Hashes) != 0 || f.System.Total != 0 ||
		len(f.Tools.Hashes) != 0 || f.Tools.Total != 0 ||
		len(f.Messages.Hashes) != 0 || f.Messages.Total != 0 {
		t.Fatalf("缺字段应为全空序列: %+v", f)
	}
}

func TestLayerFacts_Malformed(t *testing.T) {
	for name, body := range map[string]string{
		"不是JSON": `{"model":`,
		"顶层是标量":  `42`,
		"顶层是数组":  `[1,2]`,
	} {
		f, err := ParseLayerFacts([]byte(body))
		if !errors.Is(err, ErrInvalidBody) {
			t.Fatalf("%s: 应返回 ErrInvalidBody 包装，实际 %v", name, err)
		}
		if f.OK || len(f.System.Hashes) != 0 || len(f.Messages.Hashes) != 0 {
			t.Fatalf("%s: 失败时应返回零值 facts: %+v", name, f)
		}
	}
}

func TestLayerFacts_FieldShapeAnomaly(t *testing.T) {
	// 单层形态不符（非 string / 非数组）按 parseSystem 先例置空该层，不报错、不牵连其它层。
	f, err := ParseLayerFacts([]byte(`{"system":42,"tools":"x","messages":{"role":"user"}}`))
	if err != nil || !f.OK {
		t.Fatalf("形态异常不应整体失败: %v %+v", err, f)
	}
	if len(f.System.Hashes) != 0 || f.System.Total != 0 {
		t.Fatalf("system 形态异常应为空序列: %+v", f.System)
	}
	if len(f.Tools.Hashes) != 0 || len(f.Messages.Hashes) != 0 {
		t.Fatalf("tools/messages 形态异常应为空序列: %+v %+v", f.Tools, f.Messages)
	}
}

func TestLayerFacts_CapKeepsPrefix(t *testing.T) {
	const n = 301
	var sb strings.Builder
	sb.WriteString(`{"model":"m","messages":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`{"role":"user","content":"m` + strconv.Itoa(i) + `"}`)
	}
	sb.WriteString(`]}`)
	f, err := ParseLayerFacts([]byte(sb.String()))
	if err != nil {
		t.Fatalf("ParseLayerFacts: %v", err)
	}
	if len(f.Messages.Hashes) != MaxLayerFacts {
		t.Fatalf("封顶后应保留前 %d 项，实际 %d", MaxLayerFacts, len(f.Messages.Hashes))
	}
	if f.Messages.Total != n {
		t.Fatalf("Total = %d, want %d（超限尾巴计数不丢）", f.Messages.Total, n)
	}
	// 前 256 项必须就是前 256 个元素（保留前缀，不保留尾部）
	prefix := len(`{"model":"m","messages":[`)
	elems := rawElems(t, sb.String()[prefix-1:len(sb.String())-1]) // prefix-1 = `[` 的位置
	for i := 0; i < MaxLayerFacts; i++ {
		if want := shortHash(t, elems[i]); f.Messages.Hashes[i] != want {
			t.Fatalf("封顶后第 %d 项不是前缀元素: got %s want %s", i, f.Messages.Hashes[i], want)
		}
	}
}

func TestLayerFacts_PrefixStability(t *testing.T) {
	base := `{"model":"m","system":[{"type":"text","text":"sys"}],"tools":[{"name":"a"}],` +
		`"messages":[{"role":"user","content":"q1"},{"role":"assistant","content":"a1"},{"role":"user","content":"q2"}]}`
	// 只改最后一条消息：前两层序列逐项不变，messages 前缀不变、末项变
	mutated := `{"model":"m","system":[{"type":"text","text":"sys"}],"tools":[{"name":"a"}],` +
		`"messages":[{"role":"user","content":"q1"},{"role":"assistant","content":"a1"},{"role":"user","content":"Q2"}]}`
	fb, err := ParseLayerFacts([]byte(base))
	if err != nil {
		t.Fatalf("base: %v", err)
	}
	fm, err := ParseLayerFacts([]byte(mutated))
	if err != nil {
		t.Fatalf("mutated: %v", err)
	}
	for i := range fb.System.Hashes {
		if fb.System.Hashes[i] != fm.System.Hashes[i] {
			t.Fatalf("未变的 system 哈希变了: %s vs %s", fb.System.Hashes[i], fm.System.Hashes[i])
		}
	}
	for i := range fb.Tools.Hashes {
		if fb.Tools.Hashes[i] != fm.Tools.Hashes[i] {
			t.Fatalf("未变的 tools 哈希变了")
		}
	}
	if fb.Messages.Hashes[0] != fm.Messages.Hashes[0] || fb.Messages.Hashes[1] != fm.Messages.Hashes[1] {
		t.Fatalf("未变的消息前缀哈希变了: %+v vs %+v", fb.Messages.Hashes, fm.Messages.Hashes)
	}
	if fb.Messages.Hashes[2] == fm.Messages.Hashes[2] {
		t.Fatalf("改动的末项哈希不应相同")
	}
}

func FuzzLayerFacts(f *testing.F) {
	f.Add(`{"system":"s","messages":[{"role":"user","content":"hi"}]}`)
	f.Add(`{}`)
	f.Add(`[1]`)
	f.Add(`{"messages":42}`)
	f.Add(`not json`)
	f.Fuzz(func(t *testing.T, body string) {
		facts, err := ParseLayerFacts([]byte(body))
		if err != nil {
			if facts.OK {
				t.Fatalf("出错时应返回零值 facts，实际 OK=true")
			}
			if !errors.Is(err, ErrInvalidBody) {
				t.Fatalf("错误必须包装 ErrInvalidBody，实际 %v", err)
			}
			return
		}
		if !facts.OK {
			t.Fatalf("不出错应 OK=true")
		}
		for name, seq := range map[string]LayerSeq{"system": facts.System, "tools": facts.Tools, "messages": facts.Messages} {
			if len(seq.Hashes) > MaxLayerFacts {
				t.Fatalf("%s 序列超过封顶: %d", name, len(seq.Hashes))
			}
			if seq.Total < len(seq.Hashes) {
				t.Fatalf("%s Total(%d) < 已哈希项(%d)", name, seq.Total, len(seq.Hashes))
			}
			for _, h := range seq.Hashes {
				if len(h) != 16 {
					t.Fatalf("%s 哈希长度 = %d, want 16", name, len(h))
				}
			}
		}
	})
}
