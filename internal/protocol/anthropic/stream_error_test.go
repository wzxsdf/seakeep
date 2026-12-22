package anthropic

import "testing"

// StreamErrorClass：流内 error 事件的 error.type → §6.4 类别（拍板口径 3）。
// unknown 一律 Fatal（不重试，保守透传——避免未知错误被重试放大）。
func TestStreamErrorClass(t *testing.T) {
	cases := []struct {
		errType string
		want    Class
	}{
		{"overloaded_error", ClassCapacity},
		{"rate_limit_error", ClassThrottle},
		{"api_error", ClassTransient},
		{"invalid_request_error", ClassFatal},
		{"authentication_error", ClassAuth},
		{"permission_error", ClassAuth},
		{"not_found_error", ClassFatal},
		{"request_too_large", ClassFatal},
		{"timeout_error", ClassTransient},
		{"some_future_type", ClassFatal}, // unknown 保守
		{"", ClassFatal},
	}
	for _, c := range cases {
		if got := StreamErrorClass(c.errType); got != c.want {
			t.Fatalf("StreamErrorClass(%q) = %q, want %q", c.errType, got, c.want)
		}
	}
}

// StreamErrorType 从流内 error 事件 data 原文提取 error.type；畸形输入返回空串。
func TestStreamErrorType(t *testing.T) {
	cases := []struct {
		name string
		data string
		want string
	}{
		{"标准形态", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, "overloaded_error"},
		{"缺 error 对象", `{"type":"error"}`, ""},
		{"非 JSON", `not json`, ""},
		{"空", "", ""},
	}
	for _, c := range cases {
		if got := StreamErrorType([]byte(c.data)); got != c.want {
			t.Fatalf("%s: StreamErrorType = %q, want %q", c.name, got, c.want)
		}
	}
}
