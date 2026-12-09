package mock

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/sse"
)

// setup 生成器辅助：写脚本、加载、构造生成器。
func setup(t *testing.T, yamlText string) (*Generator, *Script) {
	t.Helper()
	s, err := LoadScript(writeScript(t, yamlText))
	if err != nil {
		t.Fatalf("LoadScript：%v", err)
	}
	return NewGenerator(s), s
}

const streamScript = `
seed: 7
routes:
  - match: {model: claude-stream}
    respond:
      kind: stream
      text: {chunks: 3, chunk_chars: 10}
      thinking: {chunks: 2, with_signature: true}
      tool_use: {name: read_file, args: '{"path":"a.txt"}'}
      ping_every: 2
`

// feedSSE 把一次生成的 SSE 字节流喂进 T1.1/T1.2 的解析与归一化栈，返回归一化事件。
// 这同时是跨包集成：mock 生成的流必须被自家解析器与装配器无条件接受。
func feedSSE(t *testing.T, stream []byte) []anthropic.StreamEvent {
	t.Helper()
	d := sse.NewDecoder()
	evs, err := d.Feed(stream)
	if err != nil {
		t.Fatalf("生成的流解析失败：%v", err)
	}
	rest, err := d.Flush()
	if err != nil {
		t.Fatalf("生成的流 Flush 失败：%v", err)
	}
	evs = append(evs, rest...)
	var out []anthropic.StreamEvent
	asm := anthropic.NewStreamAssembler()
	for _, ev := range evs {
		nev, err := anthropic.NormalizeEvent(ev)
		if err != nil {
			t.Fatalf("生成的事件归一化失败（%s）：%v", ev.Type, err)
		}
		asm.Observe(nev)
		out = append(out, nev)
	}
	s := asm.Finish()
	if len(s.Anomalies) != 0 {
		t.Fatalf("生成的流被自家装配器判为异常：%v", s.Anomalies)
	}
	return out
}

// TestGenerator_DeterministicByteIdentical 验收 2：同脚本同种子，两次生成逐字节相同；
// 不同种子生成不同内容。
func TestGenerator_DeterministicByteIdentical(t *testing.T) {
	g1, s1 := setup(t, streamScript)
	g2, s2 := setup(t, streamScript)
	var b1, b2 bytes.Buffer
	if err := g1.WriteStream(&b1, &s1.Routes[0].Respond, "claude-stream"); err != nil {
		t.Fatalf("WriteStream：%v", err)
	}
	if err := g2.WriteStream(&b2, &s2.Routes[0].Respond, "claude-stream"); err != nil {
		t.Fatalf("WriteStream：%v", err)
	}
	if !bytes.Equal(b1.Bytes(), b2.Bytes()) {
		t.Fatalf("同脚本两次输出不同：\n%d 字节 vs %d 字节", b1.Len(), b2.Len())
	}
	m1, m2 := g1.MessageJSON(&s1.Routes[0].Respond, "claude-stream"), g2.MessageJSON(&s1.Routes[0].Respond, "claude-stream")
	if !bytes.Equal(m1, m2) {
		t.Fatalf("非流式响应两次输出不同")
	}

	g3, s3 := setup(t, strings.Replace(streamScript, "seed: 7", "seed: 8", 1))
	var b3 bytes.Buffer
	if err := g3.WriteStream(&b3, &s3.Routes[0].Respond, "claude-stream"); err != nil {
		t.Fatalf("WriteStream：%v", err)
	}
	if bytes.Equal(b1.Bytes(), b3.Bytes()) {
		t.Fatalf("不同种子输出竟相同")
	}
}

// TestGenerator_StreamCoversAllForms 验收 1：流式生成覆盖故障目录所需的全部正常形态
// （六类事件、text/thinking/signature/input_json delta、ping、tool_use、usage、stop_reason）。
func TestGenerator_StreamCoversAllForms(t *testing.T) {
	g, s := setup(t, streamScript)
	var b bytes.Buffer
	if err := g.WriteStream(&b, &s.Routes[0].Respond, "claude-stream"); err != nil {
		t.Fatalf("WriteStream：%v", err)
	}
	events := feedSSE(t, b.Bytes())

	kinds := map[anthropic.StreamKind]int{}
	var textLen, thinkingLen, pingsBeforeStop int
	seenSignature, seenStop := false, false
	for _, ev := range events {
		kinds[ev.Kind]++
		switch ev.Kind {
		case anthropic.StreamPing:
			if !seenStop {
				pingsBeforeStop++
			}
		case anthropic.StreamContentBlockDelta:
			if ev.DeltaKind == anthropic.DeltaText {
				textLen += len([]rune(ev.Text))
			}
			if ev.DeltaKind == anthropic.DeltaThinking {
				thinkingLen += len([]rune(ev.Text))
			}
			if ev.DeltaKind == anthropic.DeltaSignature {
				seenSignature = true
			}
		case anthropic.StreamMessageStop:
			seenStop = true
		}
	}
	want := map[anthropic.StreamKind]int{
		anthropic.StreamMessageStart: 1, anthropic.StreamContentBlockStart: 3,
		anthropic.StreamContentBlockDelta: 7, anthropic.StreamContentBlockStop: 3,
		anthropic.StreamMessageDelta: 1, anthropic.StreamMessageStop: 1,
	}
	for kind, n := range want {
		if kinds[kind] != n {
			t.Fatalf("事件 %s 数量=%d，want %d（全部计数：%v）", kind, kinds[kind], n, kinds)
		}
	}
	if kinds[anthropic.StreamPing] == 0 || pingsBeforeStop == 0 {
		t.Fatalf("ping_every 应在 message_stop 前产生 ping：%v", kinds)
	}
	if textLen != 30 || thinkingLen != 20 || !seenSignature {
		t.Fatalf("delta 长度/签名不符：text=%d thinking=%d signature=%v", textLen, thinkingLen, seenSignature)
	}

	// 装配器语义：stop_reason 与工具入参。
	var b2 bytes.Buffer
	g2, s2 := setup(t, streamScript)
	if err := g2.WriteStream(&b2, &s2.Routes[0].Respond, "claude-stream"); err != nil {
		t.Fatalf("WriteStream：%v", err)
	}
	asm := anthropic.NewStreamAssembler()
	d := sse.NewDecoder()
	evs, _ := d.Feed(b2.Bytes())
	rest, _ := d.Flush()
	for _, ev := range append(evs, rest...) {
		nev, err := anthropic.NormalizeEvent(ev)
		if err != nil {
			t.Fatalf("NormalizeEvent：%v", err)
		}
		asm.Observe(nev)
	}
	sum := asm.Finish()
	if sum.StopReason != "tool_use" {
		t.Fatalf("stop_reason=%q，want tool_use", sum.StopReason)
	}
	if sum.Usage.InputTokens <= 0 {
		t.Fatalf("message_start 的 input_tokens 应为正：%+v", sum.Usage)
	}
	for _, blk := range sum.Blocks {
		if blk.BlockType == "tool_use" && (!blk.ToolJSONValid || string(blk.ToolJSON) != `{"path":"a.txt"}`) {
			t.Fatalf("工具入参不符：%q valid=%v", blk.ToolJSON, blk.ToolJSONValid)
		}
	}
}

// TestGenerator_MessageForm 非流式响应：内容块、stop_reason、usage 齐全。
func TestGenerator_MessageForm(t *testing.T) {
	g, s := setup(t, streamScript)
	raw := g.MessageJSON(&s.Routes[0].Respond, "claude-stream")
	var v struct {
		ID         string `json:"id"`
		Type       string `json:"type"`
		Role       string `json:"role"`
		Model      string `json:"model"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("非流式响应不是合法 JSON：%v", err)
	}
	if v.Type != "message" || v.Role != "assistant" || v.Model != "claude-stream" || v.ID == "" {
		t.Fatalf("message 字段不符：%+v", v)
	}
	if v.StopReason != "tool_use" || len(v.Content) != 3 {
		t.Fatalf("content/stop_reason 不符：%+v", v)
	}
	if v.Usage.InputTokens <= 0 || v.Usage.OutputTokens <= 0 {
		t.Fatalf("usage 不符：%+v", v.Usage)
	}
}

// TestGenerator_ErrorBodyBytes 错误体形状与 §6.4 底料一致（Anthropic 错误结构）。
func TestGenerator_ErrorBodyBytes(t *testing.T) {
	g, _ := setup(t, streamScript)
	raw := g.ErrorBodyBytes(&Respond{
		Status: 429,
		Error:  &ErrorBody{Type: "rate_limit_error", Message: "Number of requests too high.", RequestID: "req_mock_1"},
	})
	var v struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Error     struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("错误体不是合法 JSON：%v", err)
	}
	if v.Type != "error" || v.Error.Type != "rate_limit_error" || v.RequestID != "req_mock_1" {
		t.Fatalf("错误体不符：%s", raw)
	}
}

// TestGenerator_CountTokens 配置值优先；未配置时按 body 估（每 4 字节 1 token，向上取整）。
func TestGenerator_CountTokens(t *testing.T) {
	g, _ := setup(t, streamScript)
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hello world"}]}`)
	if got := string(g.CountTokensJSON(body, &Respond{InputTokens: 123})); got != `{"input_tokens":123}` {
		t.Fatalf("配置值优先不符：%s", got)
	}
	want := (len(body) + 3) / 4
	if got := string(g.CountTokensJSON(body, &Respond{})); got != `{"input_tokens":`+strconv.Itoa(want)+`}` {
		t.Fatalf("估算口径不符：%s，want %d", got, want)
	}
}
