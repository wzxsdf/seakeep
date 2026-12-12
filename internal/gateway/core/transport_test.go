package core

import (
	"testing"
	"time"
)

// TestNewTransport_Defaults 钉住设计 §6.1 的默认参数：禁自动压缩、HTTP/2、
// 常规超时与连接池。DialTimeout 在 net.Dialer 闭包里无法内省，其行为由
// TestProxy_UpstreamUnavailable502（对死端口快速失败）间接覆盖。
func TestNewTransport_Defaults(t *testing.T) {
	tr := NewTransport(TransportConfig{})
	if tr == nil {
		t.Fatal("NewTransport 返回 nil")
	}
	if !tr.DisableCompression {
		t.Fatal("必须禁用自动压缩（Accept-Encoding 改写为 identity 的前提，§6.1）")
	}
	if !tr.ForceAttemptHTTP2 {
		t.Fatal("自定义 DialContext 下需显式 ForceAttemptHTTP2")
	}
	if tr.TLSHandshakeTimeout != 10*time.Second {
		t.Fatalf("TLSHandshakeTimeout = %v, want 10s", tr.TLSHandshakeTimeout)
	}
	if tr.IdleConnTimeout != 90*time.Second {
		t.Fatalf("IdleConnTimeout = %v, want 90s", tr.IdleConnTimeout)
	}
	if tr.MaxIdleConns != 128 || tr.MaxIdleConnsPerHost != 16 {
		t.Fatalf("连接池参数 = %d / %d, want 128 / 16", tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
	}
	if tr.ExpectContinueTimeout != time.Second {
		t.Fatalf("ExpectContinueTimeout = %v, want 1s", tr.ExpectContinueTimeout)
	}
	if tr.DialContext == nil {
		t.Fatal("DialContext 缺失")
	}
}

func TestNewTransport_Custom(t *testing.T) {
	tr := NewTransport(TransportConfig{
		TLSHandshakeTimeout: 3 * time.Second,
		IdleConnTimeout:     time.Minute,
		MaxIdleConns:        8,
		MaxIdleConnsPerHost: 2,
	})
	if tr.TLSHandshakeTimeout != 3*time.Second ||
		tr.IdleConnTimeout != time.Minute ||
		tr.MaxIdleConns != 8 || tr.MaxIdleConnsPerHost != 2 {
		t.Fatalf("自定义参数未生效: %v / %v / %d / %d",
			tr.TLSHandshakeTimeout, tr.IdleConnTimeout, tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
	}
}

// TestNewTransport_ResponseHeaderTimeout 钉住 issue #11：响应头等待（ttft）默认
// 120 s（§6.3，短于客户端 600 s 的 API_TIMEOUT_MS），且覆盖流式与非流式——
// Transport 层不区分两者，行为面由 TestPump_ResponseHeaderTimeout 验证。
func TestNewTransport_ResponseHeaderTimeout(t *testing.T) {
	tr := NewTransport(TransportConfig{})
	if tr.ResponseHeaderTimeout != 120*time.Second {
		t.Fatalf("ResponseHeaderTimeout = %v, want 120s（issue #11）", tr.ResponseHeaderTimeout)
	}
	tr = NewTransport(TransportConfig{ResponseHeaderTimeout: 250 * time.Millisecond})
	if tr.ResponseHeaderTimeout != 250*time.Millisecond {
		t.Fatalf("自定义 ResponseHeaderTimeout 未生效: %v", tr.ResponseHeaderTimeout)
	}
}
