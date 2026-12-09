package anthropic

import "errors"

// ErrInvalidBody 表示请求体不是合法 JSON 对象；经 fmt.Errorf %w 包装返回，用 errors.Is 判断。
var ErrInvalidBody = errors.New("anthropic: 请求体不是合法的 JSON 对象")

// RequestMeta 是请求体的只读摘要（设计 §5）。
type RequestMeta struct {
	Model          string
	Stream         bool
	MaxTokens      int64
	HasMaxTokens   bool
	System         SystemSummary
	Tools          ToolsSummary
	Messages       MessagesSummary
	UserID         string
	OtherFields    []string
	EstInputTokens int
}

// SystemSummary 描述 system 字段形态。
type SystemSummary struct {
	Form            string
	BlockCount      int
	HasCacheControl bool
}

// ToolsSummary 描述 tools 数组摘要。
type ToolsSummary struct {
	Count            int
	Names            []string
	Types            []string
	CacheBreakpoints int
}

// MessagesSummary 描述 messages 数组摘要。
type MessagesSummary struct {
	Count         int
	LastRole      string
	ToolResultIDs []string
}

// ParseRequest 只读解析请求体。
func ParseRequest(body []byte) (RequestMeta, error) {
	return RequestMeta{}, nil // stub：红
}

// EstimateInputTokens 返回解析时估算的输入 token 数（EstInputTokens 字段的访问器，
// 便于接口消费方不解构结构体直接读取）。
func (m RequestMeta) EstimateInputTokens() int {
	return m.EstInputTokens // stub：红（实现后恒等于字段）
}
