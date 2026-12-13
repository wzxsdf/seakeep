package core

import (
	"net"
	"net/http"
	"time"
)

// 传输层默认值：connect 段 10s 与 ttft 段 120s 取自设计 §6.3 的四段超时表
// （ttft 必须短于客户端 API_TIMEOUT_MS 默认 600 s，网关先失败才能重试，issue #11）；
// 连接池给单机多上游留余量，PerHost 16 覆盖典型并发行（并发准入上限由 T3.x 专门管）。
const (
	defaultDialTimeout    = 10 * time.Second
	defaultTLSHandshake   = 10 * time.Second
	defaultIdleConn       = 90 * time.Second
	defaultMaxIdleConns   = 128
	defaultMaxIdlePerHost = 16
	// defaultResponseHeaderTimeout 覆盖流式与非流式：Transport 层不区分两者，
	// 流内空闲（stream_idle 150s）与总时长（30min）归 T3.3 的泵内超时管。
	defaultResponseHeaderTimeout = 120 * time.Second
)

// TransportConfig 是出站传输层的可调参数；零值（或负值）字段取默认值。
type TransportConfig struct {
	DialTimeout           time.Duration
	TLSHandshakeTimeout   time.Duration
	IdleConnTimeout       time.Duration
	MaxIdleConns          int
	MaxIdleConnsPerHost   int
	ResponseHeaderTimeout time.Duration // ttft：发出请求到上游响应头（issue #11，§6.3）
}

func (c TransportConfig) fill() TransportConfig {
	if c.DialTimeout <= 0 {
		c.DialTimeout = defaultDialTimeout
	}
	if c.TLSHandshakeTimeout <= 0 {
		c.TLSHandshakeTimeout = defaultTLSHandshake
	}
	if c.IdleConnTimeout <= 0 {
		c.IdleConnTimeout = defaultIdleConn
	}
	if c.MaxIdleConns <= 0 {
		c.MaxIdleConns = defaultMaxIdleConns
	}
	if c.MaxIdleConnsPerHost <= 0 {
		c.MaxIdleConnsPerHost = defaultMaxIdlePerHost
	}
	if c.ResponseHeaderTimeout <= 0 {
		c.ResponseHeaderTimeout = defaultResponseHeaderTimeout
	}
	return c
}

// NewTransport 构造出站 Transport（设计 §6.1）：
//   - DisableCompression：不让 Transport 自动作主加 Accept-Encoding: gzip，
//     网关默认请求 identity，T1.5 的流式泵才看得见未压缩字节；
//   - ForceAttemptHTTP2：自定义 DialContext 会关闭自动 HTTP/2 升级，须显式打开；
//   - 不跟随重定向由 Client.CheckRedirect 负责（见 proxy.go 的 newClient）。
func NewTransport(cfg TransportConfig) *http.Transport {
	cfg = cfg.fill()
	return &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   cfg.DialTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          cfg.MaxIdleConns,
		MaxIdleConnsPerHost:   cfg.MaxIdleConnsPerHost,
		IdleConnTimeout:       cfg.IdleConnTimeout,
		TLSHandshakeTimeout:   cfg.TLSHandshakeTimeout,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true,
		ResponseHeaderTimeout: cfg.ResponseHeaderTimeout,
	}
}
