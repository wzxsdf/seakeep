package anthropic

import "encoding/json"

// StreamErrorType 从流内 error 事件的 data 原文提取 error.type；畸形输入返回空串。
// 流内 error 与 HTTP 错误响应共用同一错误体形状（docs/facts.md 2026-12-07）。
func StreamErrorType(data []byte) string {
	var v struct {
		Error *struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &v); err != nil || v.Error == nil {
		return ""
	}
	return v.Error.Type
}

// StreamErrorClass 把流内 error 事件的 error.type 映射到 §6.4 类别（T3.2b 拍板口径 3）。
// 流内 error 没有状态码，分类只能按错误类型推导；unknown 一律 Fatal——
// 不重试、保守透传，避免未知错误被重试放大。
func StreamErrorClass(errorType string) Class {
	switch errorType {
	case "overloaded_error":
		return ClassCapacity
	case "rate_limit_error":
		return ClassThrottle
	case "api_error", "timeout_error":
		return ClassTransient
	case "authentication_error", "permission_error":
		return ClassAuth
	default: // invalid_request_error / not_found_error / request_too_large / unknown
		return ClassFatal
	}
}
