package core

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
)

// DefaultMaxRequestBody 是请求体读入上限的默认值（设计 §6.1，32 MiB），
// 与 mock 上游同口径——防畸形客户端撑爆内存。
const DefaultMaxRequestBody = 32 << 20

// ErrBodyTooLarge 表示请求体超过上限；用 errors.Is 判断。
var ErrBodyTooLarge = errors.New("gateway: 请求体超过上限")

// Request 是转发用的不可变快照：原始字节 + 头快照 + 只读摘要。
// 构造完成后任何中间件都不得改写（AGENTS.md 不可协商项 1、C9）。
type Request struct {
	Method   string
	Path     string // 解码形式的路径，如 /v1/messages（%2F 已解为 /）
	RawPath  string // 转义形式的路径（r.URL.EscapedPath()）；转发时原样使用，见 buildUpstreamRequest
	RawQuery string // 原样保留，含 ?beta=true 之类
	Header   http.Header
	Body     []byte
	Meta     anthropic.RequestMeta
	MetaErr  error
}

// ReadRequest 读入并缓冲请求体（limit 上限，<=0 取默认值），构造不可变 Request。
// 每个后续 attempt 都用同一份字节重建请求，天然可重放（设计 §6.1）。
// 摘要解析失败不影响字节转发（C9），只记进 MetaErr 供遥测使用。
func ReadRequest(r *http.Request, limit int64) (*Request, error) {
	if limit <= 0 {
		limit = DefaultMaxRequestBody
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("gateway: 读取请求体: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, ErrBodyTooLarge
	}
	meta, metaErr := anthropic.ParseRequest(body)
	return &Request{
		Method:   r.Method,
		Path:     r.URL.Path,
		RawPath:  r.URL.EscapedPath(),
		RawQuery: r.URL.RawQuery,
		Header:   r.Header.Clone(),
		Body:     body,
		Meta:     meta,
		MetaErr:  metaErr,
	}, nil
}
