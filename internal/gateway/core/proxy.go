package core

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// Proxy 是单上游的代理核心（T1.4 只有单次 attempt；attempt 循环在 T3.x）。
type Proxy struct {
	Upstream *url.URL
	Client   *http.Client
	Limit    int64
}

// NewProxy 装配代理：上游地址只来自配置，请求中任何字段都不能影响目标 URL。
func NewProxy(upstream *url.URL) *Proxy {
	return &Proxy{Upstream: upstream, Limit: DefaultMaxRequestBody}
}

// ServeHTTP 实现 http.Handler：读请求 → 单次 attempt → 原样回写。
func (p *Proxy) ServeHTTP(http.ResponseWriter, *http.Request) {}

// stripHopByHop 原地删除逐跳头与 Connection 中列出的头（RFC 7230 §6.1）。
func stripHopByHop(http.Header) {}

// copyResponse 把上游响应原样回写给客户端（逐跳头除外），并追加诊断头。
func copyResponse(http.ResponseWriter, *http.Response, int) {}

// buildUpstreamRequest 从不可变快照重建上游请求：同一份字节、可重放。
func buildUpstreamRequest(context.Context, *Proxy, *Request) (*http.Request, error) {
	return nil, errors.New("stub: T1.4 请求侧未实现")
}
