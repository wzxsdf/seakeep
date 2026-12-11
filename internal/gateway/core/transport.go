package core

import (
	"net/http"
	"time"
)

// TransportConfig 是出站传输层的可调参数；零值字段取默认值。
type TransportConfig struct {
	DialTimeout         time.Duration
	TLSHandshakeTimeout time.Duration
	IdleConnTimeout     time.Duration
	MaxIdleConns        int
	MaxIdleConnsPerHost int
}

// NewTransport 构造出站 Transport：连接超时、禁用自动压缩、连接池参数（设计 §6.1）。
func NewTransport(cfg TransportConfig) *http.Transport { return nil }
