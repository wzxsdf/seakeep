package anthropic

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Class 是错误类别（设计 §6.4 表的「类别」列），驱动重试 / 熔断 / 透传决策。
type Class string

// 错误类别。
const (
	ClassTransient  Class = "transient"  // 建连失败/超时/重置；408；5xx——重试或换上游
	ClassThrottle   Class = "throttle"   // 429 无套餐额度头——退避后重试
	ClassQuota      Class = "quota"      // 429 带 unified 额度头——不空等，换上游或快速失败
	ClassCapacity   Class = "capacity"   // 529 overloaded——退避后重试
	ClassCapability Class = "capability" // 400 指名 beta/字段——原样透传，客户端自行降级
	ClassAuth       Class = "auth"       // 401/403——不重试
	ClassFatal      Class = "fatal"      // 404/413/上下文超限等——原样透传
	// ClassNone 表示不是错误；分类器只对失败响应有意义。
	ClassNone Class = ""
)

// UpstreamError 是分类后的上游错误。ShouldRetry 与 Class 相互独立：
// x-should-retry 头覆盖重试与否，不改变类别。
type UpstreamError struct {
	Status      int
	Type        string // 错误体 error.type（如 rate_limit_error）；体不可解析时为空
	Message     string
	RequestID   string
	RetryAfter  time.Duration
	ShouldRetry bool
	Class       Class
}

// ClassifyResponse 按 §6.4 分类上游错误响应。body 与 header 都当不可信输入，
// 畸形错误体被容忍（类别只按状态码与头推导）。status==0 表示「无响应」
// （建连失败、超时、重置），归 Transient。
func ClassifyResponse(status int, header http.Header, body []byte) UpstreamError {
	ue := UpstreamError{Status: status, Class: classifyClass(status, header, body)}
	// 错误体形状：{"type":"error","error":{"type","message"},"request_id"}（docs/facts.md 2026-12-07）。
	var v struct {
		Error *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(body, &v); err == nil {
		if v.Error != nil {
			ue.Type, ue.Message = v.Error.Type, v.Error.Message
		}
		ue.RequestID = v.RequestID
	}
	if ue.RequestID == "" && header != nil {
		ue.RequestID = header.Get("Request-Id")
	}
	if d, ok := RetryAfter(header, time.Now()); ok {
		ue.RetryAfter = d
	}
	ue.ShouldRetry = shouldRetry(status, header)
	return ue
}

// classifyClass 是 §6.4 表的状态码/头推导；x-should-retry 只影响 ShouldRetry，不影响类别。
func classifyClass(status int, header http.Header, body []byte) Class {
	switch {
	case status == 0:
		return ClassTransient // 建连失败、首事件超时、响应重置
	case status < 400:
		return ClassNone
	case status == 429:
		if hasUnifiedQuotaHeader(header) {
			return ClassQuota
		}
		return ClassThrottle
	case status == 529:
		return ClassCapacity
	case status == 400:
		if isContextOverrun(body) {
			return ClassFatal // 上下文超限重试无意义，透传
		}
		return ClassCapability // 指名 beta/字段的 400：客户端自行降级重试
	case status == 401 || status == 403:
		return ClassAuth
	case status == 404 || status == 413:
		return ClassFatal
	case status == 408 || status == 500 || status == 502 || status == 503 || status == 504:
		return ClassTransient
	case status >= 500:
		return ClassTransient
	default: // 其余 4xx（409、422……）：不在表内，保守归 Fatal；ShouldRetry 仍按 SDK 默认规则
		return ClassFatal
	}
}

// shouldRetry：x-should-retry 头优先（SDK v2 规则），否则 408/409/429/≥500 默认可重试；
// status==0（传输失败，无响应）天然可重试。
func shouldRetry(status int, header http.Header) bool {
	if header != nil {
		if v := header.Get("X-Should-Retry"); v != "" {
			if b, err := strconv.ParseBool(v); err == nil {
				return b
			}
		}
	}
	return status == 0 || status == 408 || status == 409 || status == 429 || status >= 500
}

// hasUnifiedQuotaHeader 判断是否存在 anthropic-ratelimit-unified-*（开放集合：
// 按前缀匹配，不枚举具体额度名——上游加新档位不破坏分类）。
func hasUnifiedQuotaHeader(header http.Header) bool {
	for k := range header {
		if strings.HasPrefix(strings.ToLower(k), "anthropic-ratelimit-unified-") {
			return true
		}
	}
	return false
}

// isContextOverrun 识别 400 里的上下文超限形态（Anthropic 文案固定含
// "prompt is too long"）。启发式：上游改文案会被归 Capability——透传行为不变，
// 只有熔断计数口径可能偏差，风险可接受。
func isContextOverrun(body []byte) bool {
	var v struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &v); err != nil || v.Error == nil {
		return false
	}
	return strings.Contains(strings.ToLower(v.Error.Message), "prompt is too long")
}

// RetryAfter 解析重试等待：Retry-After-Ms（毫秒，SDK v2 优先）、Retry-After 整数秒、
// HTTP 日期。now 由调用方注入保证可测；日期已过期视为零等待。
func RetryAfter(header http.Header, now time.Time) (time.Duration, bool) {
	if header == nil {
		return 0, false
	}
	if v := header.Get("Retry-After-Ms"); v != "" {
		if ms, err := strconv.ParseInt(v, 10, 64); err == nil && ms >= 0 {
			return time.Duration(ms) * time.Millisecond, true
		}
	}
	if v := header.Get("Retry-After"); v != "" {
		if sec, err := strconv.ParseInt(v, 10, 64); err == nil && sec >= 0 {
			return time.Duration(sec) * time.Second, true
		}
		if t, err := http.ParseTime(v); err == nil {
			if d := t.Sub(now); d > 0 {
				return d, true
			}
			return 0, true
		}
	}
	return 0, false
}
