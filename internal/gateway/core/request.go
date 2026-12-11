package core

import (
	"errors"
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
	Path     string // 已转义路径，如 /v1/messages
	RawQuery string // 原样保留，含 ?beta=true 之类
	Header   http.Header
	Body     []byte
	Meta     anthropic.RequestMeta
	MetaErr  error
}

// ReadRequest 读入并缓冲请求体（limit 上限），构造不可变 Request。
func ReadRequest(r *http.Request, limit int64) (*Request, error) {
	return nil, errors.New("stub: T1.4 请求侧未实现")
}
