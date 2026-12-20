package anthropic

// 响应侧「元事实」采集（T2.4a）：真实 usage 与 tool_use 身份——不含任何正文。
//
// 与 StreamAssembler 的分工：装配器累积内容块（供实验报告核对），这里只要
// usage 与 tool_use 的身份三元组。所以流式只解析携带元事实的三类事件，其余
// delta 在读 JSON 之前就跳过；usage 合并规则与装配器同源（mergeUsage）。
// 采集运行在遥测旁路：畸形 data 一律忽略不报错——字节转发不受影响。

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wzxsdf/seakeep/internal/sse"
)

// ErrInvalidResponse 表示非流式响应体不是合法 JSON 对象、或已知字段类型不符。
// 经 fmt.Errorf %w 包装返回，用 errors.Is 判断。解析失败只影响遥测侧，转发不受影响。
var ErrInvalidResponse = errors.New("anthropic: 响应体不是合法的 JSON 对象")

// MaxToolUsesPerResponse 是单个响应里记录的 tool_use 条数上限：AGENTS 禁无上限缓冲，
// 而上游可以发任意多个 content_block_start。真实响应远达不到；超出部分静默丢弃。
const MaxToolUsesPerResponse = 256

// ToolUseRef 是 tool_use 块的身份三元组（index / id / name）——不累积入参 JSON。
type ToolUseRef struct {
	Index     int
	ToolUseID string
	ToolName  string
}

// ResponseFacts 是响应携带的元事实：usage（流式跨事件合并）与 tool_use 身份。
// 单 goroutine 使用（与流式泵同一读取方）；零值可用。
type ResponseFacts struct {
	Usage    Usage
	ToolUses []ToolUseRef
}

// ObserveStream 观察一个 SSE 事件并合并元事实。只解析 message_start / message_delta /
// content_block_start 三类（usage 与 tool_use 身份只出现在这里），其余事件在读 JSON
// 之前跳过。畸形 data / 类型不符忽略——此前已采集的事实不受影响。
func (f *ResponseFacts) ObserveStream(ev sse.Event) {
	switch ev.Type {
	case "message_start":
		var v struct {
			Message struct {
				Usage usageJSON `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(ev.Data, &v) == nil {
			mergeUsage(&f.Usage, nonNegative(v.Message.Usage.usage()))
		}
	case "message_delta":
		var v struct {
			Usage usageJSON `json:"usage"`
		}
		if json.Unmarshal(ev.Data, &v) == nil {
			mergeUsage(&f.Usage, nonNegative(v.Usage.usage()))
		}
	case "content_block_start":
		var v struct {
			Index        int `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
		}
		if json.Unmarshal(ev.Data, &v) == nil && v.ContentBlock.Type == "tool_use" &&
			len(f.ToolUses) < MaxToolUsesPerResponse {
			f.ToolUses = append(f.ToolUses, ToolUseRef{
				Index: v.Index, ToolUseID: v.ContentBlock.ID, ToolName: v.ContentBlock.Name,
			})
		}
	}
}

// ParseResponse 解析非流式 Messages 响应体的元事实：usage 与 content 里的 tool_use
// 身份（Index 是块在 content 数组里的位置）。正文（text / input）不进结果。
// 不是合法 JSON 对象、或已知字段类型不符 → 包装的 ErrInvalidResponse；
// 无 usage 的合法体（如错误信封）给出零事实且不报错。
func ParseResponse(body []byte) (ResponseFacts, error) {
	var v struct {
		Content []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"content"`
		Usage usageJSON `json:"usage"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return ResponseFacts{}, fmt.Errorf("%w：%w", ErrInvalidResponse, err)
	}
	f := ResponseFacts{Usage: nonNegative(v.Usage.usage())}
	for i, b := range v.Content {
		if b.Type == "tool_use" && len(f.ToolUses) < MaxToolUsesPerResponse {
			f.ToolUses = append(f.ToolUses, ToolUseRef{Index: i, ToolUseID: b.ID, ToolName: b.Name})
		}
	}
	return f, nil
}

// nonNegative 把负用量按 0 处理：负 token 数是无意义输入，合并规则是「非零覆盖」，
// 不置零的话一个畸形事件会把已采集的正值写成负数。
func nonNegative(u Usage) Usage {
	if u.InputTokens < 0 {
		u.InputTokens = 0
	}
	if u.OutputTokens < 0 {
		u.OutputTokens = 0
	}
	if u.CacheReadTokens < 0 {
		u.CacheReadTokens = 0
	}
	if u.CacheWrite5m < 0 {
		u.CacheWrite5m = 0
	}
	if u.CacheWrite1h < 0 {
		u.CacheWrite1h = 0
	}
	return u
}

// SessionIDFromUserID 从 metadata.user_id 严格提取会话 UUID：Claude Code 把会话标识
// 嵌在 user_id 的 `_session_<UUID>` 段（facts.md 待复核 11，内嵌格式未取证——
// 所以只认规范 UUID 形态，匹配不上返回空串：回退链宁可留空也不猜）。多段时取最后一段。
func SessionIDFromUserID(userID string) string {
	const marker = "_session_"
	i := strings.LastIndex(userID, marker)
	if i < 0 {
		return ""
	}
	id := userID[i+len(marker):]
	if !isUUID(id) {
		return ""
	}
	return id
}

// isUUID 判断 s 是否规范形态的 UUID：8-4-4-4-12 个十六进制字符（不区分大小写）。
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if s[i] != '-' {
				return false
			}
			continue
		}
		if !isHexDigit(s[i]) {
			return false
		}
	}
	return true
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}
