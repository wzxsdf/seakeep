package mock

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"time"
)

// mockRunes 是生成文本的字符池（中英混排，模拟真实载荷的字符构成）。
var mockRunes = []rune("mock 示例文本 abcdefghijklmnopqrstuvwxyz THE QUICK BROWN FOX 0123456789 你好世界！")

// Generator 按脚本配置顺序生成响应。rng 由 Script.Seed 播种，请求按到达顺序消耗
// 同一序列——同脚本同请求序列的输出逐字节相同（验收 2）；消息与工具 ID 按序号递增。
type Generator struct {
	rng *rand.Rand
	seq int
}

// NewGenerator 构造生成器。
func NewGenerator(script *Script) *Generator {
	return &Generator{rng: rand.New(rand.NewSource(script.Seed))}
}

// 以下是与真实 wire 形态一致的事件载荷（字段顺序即输出字节顺序，保持稳定）。

type messageBody struct {
	ID           string         `json:"id"`
	Type         string         `json:"type"`
	Role         string         `json:"role"`
	Model        string         `json:"model"`
	Content      []contentBlock `json:"content"`
	StopReason   *string        `json:"stop_reason"`
	StopSequence *string        `json:"stop_sequence"`
	Usage        usageBody      `json:"usage"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
}

type usageBody struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
}

type messageStartPayload struct {
	Type    string      `json:"type"`
	Message messageBody `json:"message"`
}

type contentBlockStartPayload struct {
	Type         string       `json:"type"`
	Index        int          `json:"index"`
	ContentBlock contentBlock `json:"content_block"`
}

type contentBlockStopPayload struct {
	Type  string `json:"type"`
	Index int    `json:"index"`
}

type deltaBody struct {
	Type        string `json:"type"`
	Text        string `json:"text,omitempty"`
	Thinking    string `json:"thinking,omitempty"`
	Signature   string `json:"signature,omitempty"`
	PartialJSON string `json:"partial_json,omitempty"`
}

type deltaPayload struct {
	Type  string    `json:"type"`
	Index int       `json:"index"`
	Delta deltaBody `json:"delta"`
}

type messageDeltaPayload struct {
	Type  string `json:"type"`
	Delta struct {
		StopReason   string  `json:"stop_reason"`
		StopSequence *string `json:"stop_sequence"`
	} `json:"delta"`
	Usage usageBody `json:"usage"`
}

type simplePayload struct {
	Type string `json:"type"`
}

func randText(rng *rand.Rand, n int) string {
	out := make([]rune, n)
	for i := range out {
		out[i] = mockRunes[rng.Intn(len(mockRunes))]
	}
	return string(out)
}

func (g *Generator) nextID(prefix string) string {
	g.seq++
	return fmt.Sprintf("%s_mock_%06d", prefix, g.seq)
}

// counts 返回各块的字符量（输出 token 口径 = 全部内容字符数，确定性且可核对）。
func counts(resp *Respond) (textTotal, thinkTotal, toolChars int) {
	textTotal = resp.Text.Chunks * resp.Text.ChunkChars
	if resp.Thinking != nil {
		thinkTotal = resp.Thinking.Chunks * thinkingChunkChars
	}
	if resp.ToolUse != nil {
		toolChars = len([]rune(resp.ToolUse.Args))
	}
	return textTotal, thinkTotal, toolChars
}

func (g *Generator) buildContent(resp *Respond) []contentBlock {
	var blocks []contentBlock
	if resp.Thinking != nil {
		thinking := ""
		for i := 0; i < resp.Thinking.Chunks; i++ {
			thinking += randText(g.rng, thinkingChunkChars)
		}
		blk := contentBlock{Type: "thinking", Thinking: thinking}
		if resp.Thinking.WithSignature {
			blk.Signature = "sk-mock-" + randText(g.rng, 16)
		}
		blocks = append(blocks, blk)
	}
	blocks = append(blocks, contentBlock{Type: "text", Text: randText(g.rng, resp.Text.Chunks*resp.Text.ChunkChars)})
	if resp.ToolUse != nil {
		blocks = append(blocks, contentBlock{
			Type: "tool_use", ID: g.nextID("toolu"), Name: resp.ToolUse.Name,
			Input: json.RawMessage(resp.ToolUse.Args),
		})
	}
	return blocks
}

// WriteStream 向 w 写完整 SSE 事件序列；resp.DelayMS>0 时每帧后等待（字节不受影响）。
func (g *Generator) WriteStream(w io.Writer, resp *Respond, model string) error {
	textTotal, thinkTotal, toolChars := counts(resp)
	inTokens := int64(10 + g.rng.Intn(40))
	stopReason := "end_turn"
	if resp.ToolUse != nil {
		stopReason = "tool_use"
	}
	emit := func(event string, payload any) error {
		if _, err := w.Write(frame(event, payload)); err != nil {
			return fmt.Errorf("mock: 写流：%w", err)
		}
		if resp.DelayMS > 0 {
			time.Sleep(time.Duration(resp.DelayMS) * time.Millisecond)
		}
		return nil
	}
	// 每 PingEvery 个非 ping 事件后插一个 ping（保活底料，供 chaos 变异）。
	nonPing := 0
	pingAfter := func() error {
		if resp.PingEvery <= 0 {
			return nil
		}
		nonPing++
		if nonPing%resp.PingEvery != 0 {
			return nil
		}
		return emit("ping", simplePayload{Type: "ping"})
	}

	if err := emit("message_start", messageStartPayload{Type: "message_start", Message: messageBody{
		ID: g.nextID("msg"), Type: "message", Role: "assistant", Model: model,
		Usage: usageBody{InputTokens: inTokens},
	}}); err != nil {
		return err
	}
	if err := pingAfter(); err != nil {
		return err
	}

	index := -1
	block := func(cb contentBlock, deltas func() error) error {
		index++
		if err := emit("content_block_start", contentBlockStartPayload{
			Type: "content_block_start", Index: index, ContentBlock: cb}); err != nil {
			return err
		}
		if err := pingAfter(); err != nil {
			return err
		}
		if err := deltas(); err != nil {
			return err
		}
		if err := emit("content_block_stop", contentBlockStopPayload{
			Type: "content_block_stop", Index: index}); err != nil {
			return err
		}
		return pingAfter()
	}
	delta := func(deltaType, text, partial string) error {
		body := deltaBody{Type: deltaType}
		switch deltaType {
		case "thinking_delta":
			body.Thinking = text
		case "signature_delta":
			body.Signature = text
		case "input_json_delta":
			body.PartialJSON = partial
		default:
			body.Text = text
		}
		return emit("content_block_delta", deltaPayload{
			Type: "content_block_delta", Index: index, Delta: body})
	}

	if resp.Thinking != nil {
		err := block(contentBlock{Type: "thinking"}, func() error {
			for i := 0; i < resp.Thinking.Chunks; i++ {
				if err := delta("thinking_delta", randText(g.rng, thinkingChunkChars), ""); err != nil {
					return err
				}
				if err := pingAfter(); err != nil {
					return err
				}
			}
			if !resp.Thinking.WithSignature {
				return nil
			}
			return delta("signature_delta", "sk-mock-"+randText(g.rng, 16), "")
		})
		if err != nil {
			return err
		}
	}
	if err := block(contentBlock{Type: "text"}, func() error {
		for i := 0; i < resp.Text.Chunks; i++ {
			if err := delta("text_delta", randText(g.rng, resp.Text.ChunkChars), ""); err != nil {
				return err
			}
			if err := pingAfter(); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if resp.ToolUse != nil {
		if err := block(contentBlock{Type: "tool_use"}, func() error {
			return delta("input_json_delta", "", resp.ToolUse.Args)
		}); err != nil {
			return err
		}
	}

	md := messageDeltaPayload{Type: "message_delta", Usage: usageBody{OutputTokens: int64(textTotal + thinkTotal + toolChars)}}
	md.Delta.StopReason = stopReason
	if err := emit("message_delta", md); err != nil {
		return err
	}
	return emit("message_stop", simplePayload{Type: "message_stop"})
}

// frame 写一帧 SSE。payload 为内部构造的结构体，序列化不会失败。
func frame(event string, payload any) []byte {
	data, _ := json.Marshal(payload)
	out := make([]byte, 0, len(event)+len(data)+16)
	out = append(out, "event: "...)
	out = append(out, event...)
	out = append(out, "\ndata: "...)
	out = append(out, data...)
	out = append(out, "\n\n"...)
	return out
}

// MessageJSON 生成非流式 message 响应体（与流式同一内容构成，一次交付）。
func (g *Generator) MessageJSON(resp *Respond, model string) []byte {
	textTotal, thinkTotal, toolChars := counts(resp)
	body := messageBody{
		ID: g.nextID("msg"), Type: "message", Role: "assistant", Model: model,
		Content: g.buildContent(resp),
		Usage:   usageBody{InputTokens: int64(10 + g.rng.Intn(40)), OutputTokens: int64(textTotal + thinkTotal + toolChars)},
	}
	stopReason := "end_turn"
	if resp.ToolUse != nil {
		stopReason = "tool_use"
	}
	body.StopReason = &stopReason
	out, _ := json.Marshal(body)
	return out
}

type errorWire struct {
	Type      string     `json:"type"`
	Error     errorInner `json:"error"`
	RequestID string     `json:"request_id,omitempty"`
}

type errorInner struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// ErrorBodyBytes 生成 Anthropic 形状的错误体。
func (g *Generator) ErrorBodyBytes(resp *Respond) []byte {
	out, _ := json.Marshal(errorWire{
		Type:      "error",
		Error:     errorInner{Type: resp.Error.Type, Message: resp.Error.Message},
		RequestID: resp.Error.RequestID,
	})
	return out
}

// CountTokensJSON 生成 count_tokens 响应；未配置 InputTokens 时按请求体每 4 字节
// 1 token 向上取整估算（粗估即可，官方口径见 facts.md 待复核清单 3）。
func (g *Generator) CountTokensJSON(body []byte, resp *Respond) []byte {
	n := resp.InputTokens
	if n == 0 {
		n = (len(body) + 3) / 4
	}
	return []byte(fmt.Sprintf(`{"input_tokens":%d}`, n))
}
