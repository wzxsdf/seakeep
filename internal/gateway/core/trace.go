// T4.2 trace 续接：网关 attempt Span 的数据面（口径 1 方案 B——core 手写最小 span，
// 经 SpanSink 窄接口交给装配层做遥测转换；core 不 import telemetry/hub）。
// W3C Trace Context 规范（2027-01-03 核实，facts.md 立据）：version 00；trace-id 32 位
// 小写 hex 非全零；parent-id 16 位小写 hex 非全零；总长 55；无效必须忽略——网关侧
// 兑现为请求级 root（口径 3），绝不报错、绝不影响请求（遥测不影响请求的延伸）。
package core

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"
)

// AttemptSpan 是一个 attempt 的 span 记录（纯数据；OTLP 语义映射在装配层完成）。
// 字段全为元数据——不含提示词与响应内容（ADR-0009 延伸）。
type AttemptSpan struct {
	TraceID      string    // 32 hex：入站 trace id 或请求级自生成 root
	SpanID       string    // 16 hex：每 attempt 新生成（crypto/rand）
	ParentSpanID string    // 入站 span id；root 形态为空串
	Attempt      int       // 序号，1 起
	Upstream     string    // host:port；all_open 等未选上游形态为空串
	Reason       string    // route.Reason；单上游形态为空串
	HTTPStatus   int       // 上游 HTTP 状态码；0 = 未触上游（网关自身拒/传输失败）
	TTFTMS       int64     // 首 byte 时延（hook 路径才有）；0 = 未记
	Class        string    // anthropic 分类词表 + 网关拒绝词表（rate_limit/circuit/all_open/client_cancel）
	Start        time.Time // 注入时钟
	End          time.Time // 注入时钟
}

// traceContext 是入站 traceparent 的解析结果（请求级恰一；各 attempt 共享）。
type traceContext struct {
	traceID      string
	parentSpanID string
}

// parseTraceparent 严格解析 W3C traceparent。无效返回 ("", "")——调用方走 root，
// 不报错不影响请求（口径 2：版本钉 00——规范对未来版本只要求尽力解析，本实现按
// 批准口径收紧到 00，facts.md 有记录）。
func parseTraceparent(v string) (string, string) {
	if len(v) != 55 || v[2] != '-' || v[35] != '-' || v[52] != '-' {
		return "", ""
	}
	if v[:2] != "00" {
		return "", ""
	}
	traceID, spanID, flags := v[3:35], v[36:52], v[53:55]
	if !isLowerHex(traceID) || !isLowerHex(spanID) || !isLowerHex(flags) {
		return "", ""
	}
	if allZero(traceID) || allZero(spanID) {
		return "", ""
	}
	return traceID, spanID
}

// resolveTraceContext 解析入站 traceparent；缺失/畸形 → 请求级 root（自生成 trace
// id、无 parent——验收 2 的「独立 trace」形态）。同请求各 attempt 共享同一 trace id。
func resolveTraceContext(headerVal string) traceContext {
	if traceID, spanID := parseTraceparent(headerVal); traceID != "" {
		return traceContext{traceID: traceID, parentSpanID: spanID}
	}
	return traceContext{traceID: randomHex(16)}
}

// newAttemptSpan 组装一个 attempt 的 span：每 attempt 新 span id；起止由调用方以注入
// 时钟给出——本函数不做任何本地时钟读取（挂钟坑家族预防，口径 5）。
func (p *Proxy) newAttemptSpan(tc traceContext, attemptNo int, upstream, reason string, httpStatus int, ttft time.Duration, class string, start, end time.Time) AttemptSpan {
	return AttemptSpan{
		TraceID:      tc.traceID,
		SpanID:       randomHex(8),
		ParentSpanID: tc.parentSpanID,
		Attempt:      attemptNo,
		Upstream:     upstream,
		Reason:       reason,
		HTTPStatus:   httpStatus,
		TTFTMS:       ttft.Milliseconds(),
		Class:        class,
		Start:        start,
		End:          end,
	}
}

// randomHex 返回 n 字节 crypto/rand 的小写 hex；熵源故障（实践中仅系统级异常）时返回
// 空串，调用方以空 id 守卫把该 span 降级为不产——绝不阻塞 attempt（口径 5）。
func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// isLowerHex 是 W3C 词表的小写 hex 检查（大写按规范无效）。
func isLowerHex(s string) bool {
	if s == "" {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) < 0
}

func allZero(s string) bool {
	return strings.Trim(s, "0") == ""
}
