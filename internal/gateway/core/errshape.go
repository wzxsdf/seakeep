package core

import (
	"encoding/json"
	"net/http"
)

// gatewayErrorWire 是网关自身错误的线格式：Anthropic 形状 JSON（C10）。
// 绝不能是 HTML 或裸文本——错误页标题会原样出现在用户的报错信息里。
type gatewayErrorWire struct {
	Type  string           `json:"type"`
	Error gatewayErrorBody `json:"error"`
}

type gatewayErrorBody struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// writeGatewayError 输出网关自身的错误。shouldRetry 落到 x-should-retry 头：
// SDK 与 Claude Code 据此决定重试，与 §6.4 的类别语义一致
// （413/400 是 Fatal → false；上游不可达是 Transient → true）。
func writeGatewayError(w http.ResponseWriter, status int, typ, msg string, shouldRetry bool) {
	// 结构体字段全是 string，Marshal 不会失败；仍然显式接住以过 errcheck。
	b, _ := json.Marshal(gatewayErrorWire{Type: "error", Error: gatewayErrorBody{Type: typ, Message: msg}})
	w.Header().Set("Content-Type", "application/json")
	if shouldRetry {
		w.Header().Set("X-Should-Retry", "true")
	} else {
		w.Header().Set("X-Should-Retry", "false")
	}
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
