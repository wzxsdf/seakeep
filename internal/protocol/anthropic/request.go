package anthropic

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"unicode"
)

// ErrInvalidBody 表示请求体不是合法 JSON 对象或已知字段类型不符；
// 经 fmt.Errorf %w 包装返回，用 errors.Is 判断。解析失败不影响字节转发，只影响遥测摘要。
var ErrInvalidBody = errors.New("anthropic: 请求体不是合法的 JSON 对象")

// RequestMeta 是请求体的只读摘要（设计 §5）。解析绝不修改输入字节——只经 encoding/json 读取。
type RequestMeta struct {
	Model          string
	Stream         bool
	MaxTokens      int64
	HasMaxTokens   bool
	System         SystemSummary
	Tools          ToolsSummary
	Messages       MessagesSummary
	UserID         string   // metadata.user_id
	SessionID      string   // metadata.session_id（Claude Code 实际发送的独立会话字段，facts.md 2026-12-20；缺省为空）
	OtherFields    []string // 未知顶层键（开放集合），字典序；只记存在性
	EstInputTokens int      // 解析时按 EstimateInputTokens 口径一次算好
}

// SystemSummary 描述 system 字段形态：Form 为 "string"、"array"，缺省为 ""。
type SystemSummary struct {
	Form            string
	BlockCount      int
	HasCacheControl bool
}

// ToolsSummary 描述 tools 数组；Types[i] 缺省时为 ""（开放集合，不猜类型）。
type ToolsSummary struct {
	Count            int
	Names            []string
	Types            []string
	CacheBreakpoints int
}

// MessagesSummary 描述 messages 数组；ToolResultIDs 按 tool_result 块出现顺序。
type MessagesSummary struct {
	Count         int
	LastRole      string
	ToolResultIDs []string
}

// EstimateInputTokens 返回解析时估算的输入 token 数（EstInputTokens 的访问器）。
func (m RequestMeta) EstimateInputTokens() int { return m.EstInputTokens }

// ParseRequest 只读解析 Anthropic Messages 请求体。已知字段抽成摘要，其余顶层键
// 只记存在性（开放集合）；解析失败返回包装过的 ErrInvalidBody。
func ParseRequest(body []byte) (RequestMeta, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return RequestMeta{}, fmt.Errorf("%w：%w", ErrInvalidBody, err)
	}
	var m RequestMeta
	// 顺序解码（不用 map 迭代）：错误信息与执行顺序必须确定。
	if err := decodeField(top, "model", &m.Model); err != nil {
		return RequestMeta{}, err
	}
	if err := decodeField(top, "stream", &m.Stream); err != nil {
		return RequestMeta{}, err
	}
	if raw, ok := top["max_tokens"]; ok {
		if err := json.Unmarshal(raw, &m.MaxTokens); err != nil {
			return RequestMeta{}, fmt.Errorf("%w: max_tokens 应为整数：%w", ErrInvalidBody, err)
		}
		m.HasMaxTokens = true
	}
	m.System = parseSystem(top["system"])
	m.Tools = parseTools(top["tools"])
	// 估算共用一个 cjkCount：除四向上取整必须作用在总和上，分来源各取整会偏大。
	var est cjkCount
	m.Messages = parseMessages(top["messages"], &est)
	systemChars(top["system"], &est)
	m.EstInputTokens = est.tokens()
	if raw, ok := top["metadata"]; ok {
		var meta struct {
			UserID    string `json:"user_id"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil {
			return RequestMeta{}, fmt.Errorf("%w: metadata 应为对象：%w", ErrInvalidBody, err)
		}
		m.UserID, m.SessionID = meta.UserID, meta.SessionID
	}
	for k := range top {
		switch k {
		case "model", "stream", "max_tokens", "system", "tools", "messages", "metadata":
		default:
			m.OtherFields = append(m.OtherFields, k)
		}
	}
	sort.Strings(m.OtherFields)
	return m, nil
}

// decodeField 在顶层键存在时按目标类型解码；类型不符归 ErrInvalidBody。
func decodeField(top map[string]json.RawMessage, name string, dst any) error {
	raw, ok := top[name]
	if !ok {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%w: 字段 %s 类型不符：%w", ErrInvalidBody, name, err)
	}
	return nil
}

// textBlock 是 system/messages 数组形态里摘要所需的最小块形状（开放集合：其余字段忽略）。
type textBlock struct {
	Type         string          `json:"type"`
	Text         string          `json:"text"`
	ToolUseID    string          `json:"tool_use_id"`
	CacheControl json.RawMessage `json:"cache_control,omitempty"`
}

func parseSystem(raw json.RawMessage) SystemSummary {
	var str string
	if raw == nil {
		return SystemSummary{}
	}
	if err := json.Unmarshal(raw, &str); err == nil {
		return SystemSummary{Form: "string", BlockCount: 1}
	}
	var blocks []textBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return SystemSummary{} // 非法形态不报错：摘要置空，字节转发不受影响
	}
	s := SystemSummary{Form: "array", BlockCount: len(blocks)}
	for _, b := range blocks {
		if len(b.CacheControl) > 0 {
			s.HasCacheControl = true
		}
	}
	return s
}

// systemChars 把 system 文本计入估算（string 与 array 两形态）。
func systemChars(raw json.RawMessage, est *cjkCount) {
	if raw == nil {
		return
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		est.add(str)
		return
	}
	var blocks []textBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return
	}
	for _, b := range blocks {
		est.add(b.Text)
	}
}

type toolBlock struct {
	Name         string          `json:"name"`
	Type         string          `json:"type"`
	CacheControl json.RawMessage `json:"cache_control,omitempty"`
}

func parseTools(raw json.RawMessage) ToolsSummary {
	var tools []toolBlock
	if raw == nil {
		return ToolsSummary{}
	}
	if err := json.Unmarshal(raw, &tools); err != nil {
		return ToolsSummary{}
	}
	t := ToolsSummary{Count: len(tools)}
	for _, tl := range tools {
		t.Names = append(t.Names, tl.Name)
		t.Types = append(t.Types, tl.Type)
		if len(tl.CacheControl) > 0 {
			t.CacheBreakpoints++
		}
	}
	return t
}

type messageBlock struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content,omitempty"`
}

func parseMessages(raw json.RawMessage, est *cjkCount) MessagesSummary {
	var msgs []messageBlock
	if raw == nil {
		return MessagesSummary{}
	}
	if err := json.Unmarshal(raw, &msgs); err != nil {
		return MessagesSummary{}
	}
	ms := MessagesSummary{Count: len(msgs)}
	for i, msg := range msgs {
		if i == len(msgs)-1 {
			ms.LastRole = msg.Role
		}
		var str string
		if err := json.Unmarshal(msg.Content, &str); err == nil {
			est.add(str)
			continue
		}
		var blocks []textBlock
		if err := json.Unmarshal(msg.Content, &blocks); err != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == "tool_result" && b.ToolUseID != "" {
				ms.ToolResultIDs = append(ms.ToolResultIDs, b.ToolUseID)
			}
			// 只计 text/thinking 正文；tool_result 的工具输出不计（见 EstimateInputTokens 口径）。
			if b.Type == "text" || b.Type == "thinking" {
				est.add(b.Text)
			}
		}
	}
	return ms
}

// cjkCount 累计字符分类，最后按 §6.6 口径折算 token。
type cjkCount struct {
	cjk   int
	other int
}

func (c *cjkCount) add(s string) {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
			unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			c.cjk++
		} else {
			c.other++
		}
	}
}

func (c *cjkCount) tokens() int { return c.cjk + int(math.Ceil(float64(c.other)/4)) }
