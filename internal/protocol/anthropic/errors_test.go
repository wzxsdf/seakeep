package anthropic

import (
	"net/http"
	"testing"
	"time"
)

// h 是构造测试头的便捷函数。
func h(kv ...string) http.Header {
	hdr := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		hdr.Set(kv[i], kv[i+1])
	}
	return hdr
}

// TestClassifyResponse_Table 对设计 §6.4 错误分类表的**每一行**至少一个用例（验收 1）。
// shouldRetry 的默认规则与 SDK v2 一致：x-should-retry 头优先，否则 408/409/429/≥500 为 true。
func TestClassifyResponse_Table(t *testing.T) {
	tests := []struct {
		name              string
		status            int
		header            http.Header
		body              string
		wantClass         Class
		wantShouldRetry   bool
		wantRetryAfterDur time.Duration
		wantHasRetryAfter bool
	}{
		{
			// 表行 1：建连失败、首事件超时、响应被重置——网关层事实，以 status=0 表「无响应」。
			name: "无响应传输失败为Transient", status: 0, wantClass: ClassTransient, wantShouldRetry: true,
		},
		{
			name: "408为Transient", status: 408, wantClass: ClassTransient, wantShouldRetry: true,
		},
		{
			name: "500为Transient", status: 500, wantClass: ClassTransient, wantShouldRetry: true,
		},
		{
			name: "502为Transient", status: 502, wantClass: ClassTransient, wantShouldRetry: true,
		},
		{
			name: "503为Transient", status: 503, wantClass: ClassTransient, wantShouldRetry: true,
		},
		{
			name: "504为Transient", status: 504, wantClass: ClassTransient, wantShouldRetry: true,
		},
		{
			name: "429不带额度头为Throttle", status: 429,
			wantClass: ClassThrottle, wantShouldRetry: true,
		},
		{
			// 表行 4：429 且带 anthropic-ratelimit-unified-* → Quota，不空等。
			name: "429带unified额度头为Quota", status: 429,
			header:    h("anthropic-ratelimit-unified-5h-remaining-tokens", "0"),
			wantClass: ClassQuota, wantShouldRetry: true,
		},
		{
			name: "529为Capacity", status: 529, wantClass: ClassCapacity, wantShouldRetry: true,
		},
		{
			name: "400指名beta为Capability原样透传", status: 400,
			body:      `{"type":"error","error":{"type":"invalid_request_error","message":"This model does not support the beta: web-search"}}`,
			wantClass: ClassCapability, wantShouldRetry: false,
		},
		{
			name: "400指名字段为Capability", status: 400,
			body:      `{"type":"error","error":{"type":"invalid_request_error","message":"tools.1.extra_param: Extra inputs are not permitted"}}`,
			wantClass: ClassCapability, wantShouldRetry: false,
		},
		{
			// 表行 8：上下文超限虽是 400，但归 Fatal（原样透传，重试无意义）。
			name: "400上下文超限为Fatal", status: 400,
			body:      `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 234432 tokens > 200000 maximum"}}`,
			wantClass: ClassFatal, wantShouldRetry: false,
		},
		{
			name: "401为Auth", status: 401,
			body:      `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`,
			wantClass: ClassAuth, wantShouldRetry: false,
		},
		{
			name: "403为Auth", status: 403,
			body:      `{"type":"error","error":{"type":"permission_error","message":"not allowed"}}`,
			wantClass: ClassAuth, wantShouldRetry: false,
		},
		{
			name: "404为Fatal", status: 404,
			body:      `{"type":"error","error":{"type":"not_found_error","message":"model not found"}}`,
			wantClass: ClassFatal, wantShouldRetry: false,
		},
		{
			name: "413为Fatal", status: 413,
			body:      `{"type":"error","error":{"type":"request_too_large","message":"body too large"}}`,
			wantClass: ClassFatal, wantShouldRetry: false,
		},
		{
			// 表行 9：x-should-retry: false 覆盖一切——类不变，但不可重试。
			name: "529带should-retry-false不重试", status: 529,
			header:    h("X-Should-Retry", "false"),
			wantClass: ClassCapacity, wantShouldRetry: false,
		},
		{
			// 表行 10：x-should-retry: true 覆盖一切——Fatal 类也可重试（由网关动作裁决）。
			name: "404带should-retry-true可重试", status: 404,
			header:    h("X-Should-Retry", "true"),
			wantClass: ClassFatal, wantShouldRetry: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyResponse(tt.status, tt.header, []byte(tt.body))
			if got.Class != tt.wantClass {
				t.Fatalf("class=%q，want %q", got.Class, tt.wantClass)
			}
			if got.ShouldRetry != tt.wantShouldRetry {
				t.Fatalf("should_retry=%v，want %v", got.ShouldRetry, tt.wantShouldRetry)
			}
			if tt.wantHasRetryAfter && got.RetryAfter != tt.wantRetryAfterDur {
				t.Fatalf("retry_after=%v，want %v", got.RetryAfter, tt.wantRetryAfterDur)
			}
		})
	}
}

// TestClassifyResponse_BodyAndHeaders 错误体解析、request_id 回退与异常容忍。
func TestClassifyResponse_BodyAndHeaders(t *testing.T) {
	got := ClassifyResponse(429, h("Request-Id", "req_hdr"),
		[]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"Number of requests too high"},"request_id":"req_body"}`))
	if got.Type != "rate_limit_error" || got.Message != "Number of requests too high" {
		t.Fatalf("错误体解析不符：%+v", got)
	}
	if got.RequestID != "req_body" {
		t.Fatalf("body 的 request_id 优先：%q", got.RequestID)
	}

	got2 := ClassifyResponse(429, h("Request-Id", "req_hdr"), []byte(`{}`))
	if got2.RequestID != "req_hdr" {
		t.Fatalf("body 无 request_id 时应回退到头：%q", got2.RequestID)
	}

	got3 := ClassifyResponse(503, nil, []byte(`not json`))
	if got3.Type != "" || got3.Message != "" || got3.Class != ClassTransient {
		t.Fatalf("畸形错误体应被容忍并按状态码分类：%+v", got3)
	}

	if got4 := ClassifyResponse(200, nil, nil); got4.Class != ClassNone {
		t.Fatalf("成功响应不分类，got %q", got4.Class)
	}
}

// TestRetryAfter 三种格式（毫秒头 / 整数秒 / HTTP 日期）与无效值。
func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		header http.Header
		want   time.Duration
		ok     bool
	}{
		{"无头", nil, 0, false},
		{"整数秒", h("Retry-After", "3"), 3 * time.Second, true},
		{"毫秒头", h("Retry-After-Ms", "1500"), 1500 * time.Millisecond, true},
		{"毫秒头优先于秒", h("Retry-After-Ms", "1500", "Retry-After", "30"), 1500 * time.Millisecond, true},
		{"HTTP日期", h("Retry-After", "Wed, 09 Dec 2026 13:00:00 GMT"), time.Hour, true},
		{"过去的HTTP日期为零", h("Retry-After", "Wed, 09 Dec 2026 11:00:00 GMT"), 0, true},
		{"无效值", h("Retry-After", "soon"), 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := RetryAfter(tt.header, now)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("RetryAfter=(%v, %v)，want (%v, %v)", got, ok, tt.want, tt.ok)
			}
		})
	}
}

// TestClassifyResponse_CarriesRetryAfter 分类结果应携带解析出的 retry-after。
func TestClassifyResponse_CarriesRetryAfter(t *testing.T) {
	got := ClassifyResponse(429, h("Retry-After", "7"), []byte(`{}`))
	if got.RetryAfter != 7*time.Second {
		t.Fatalf("RetryAfter=%v，want 7s", got.RetryAfter)
	}
}
