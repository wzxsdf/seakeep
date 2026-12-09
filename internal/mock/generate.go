package mock

import (
	"io"
)

// Generator 按脚本顺序生成响应；rng 由 Script.Seed 播种，同脚本同请求序列输出逐字节相同。
type Generator struct {
	seq int
}

// NewGenerator 构造生成器。
func NewGenerator(script *Script) *Generator { return &Generator{} }

// WriteStream 向 w 写 SSE 事件序列（含每事件延迟）。
func (g *Generator) WriteStream(w io.Writer, resp *Respond, model string) error {
	return nil // stub：红
}

// MessageJSON 生成非流式 message 响应体。
func (g *Generator) MessageJSON(resp *Respond, model string) []byte {
	return nil // stub：红
}

// ErrorBodyBytes 生成错误响应体。
func (g *Generator) ErrorBodyBytes(resp *Respond) []byte {
	return nil // stub：红
}

// CountTokensJSON 生成 count_tokens 响应体。
func (g *Generator) CountTokensJSON(body []byte, resp *Respond) []byte {
	return nil // stub：红
}
