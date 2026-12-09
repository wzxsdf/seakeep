package anthropic

import (
	"net/http"
	"time"
)

// Class 是错误类别（设计 §6.4）。
type Class string

// 错误类别：驱动重试 / 熔断 / 透传决策（§6.4 表的「类别」列）。
const (
	ClassTransient  Class = "transient"
	ClassThrottle   Class = "throttle"
	ClassQuota      Class = "quota"
	ClassCapacity   Class = "capacity"
	ClassCapability Class = "capability"
	ClassAuth       Class = "auth"
	ClassFatal      Class = "fatal"
	// ClassNone 表示不是错误（成功响应）；分类器只对失败响应有意义。
	ClassNone Class = ""
)

// UpstreamError 是分类后的上游错误。
type UpstreamError struct {
	Status      int
	Type        string
	Message     string
	RequestID   string
	RetryAfter  time.Duration
	ShouldRetry bool
	Class       Class
}

// ClassifyResponse 按 §6.4 分类上游错误响应。
func ClassifyResponse(status int, header http.Header, body []byte) UpstreamError {
	return UpstreamError{Status: status} // stub：红
}

// RetryAfter 解析 retry-after 头。
func RetryAfter(header http.Header, now time.Time) (time.Duration, bool) {
	return 0, false // stub：红
}
