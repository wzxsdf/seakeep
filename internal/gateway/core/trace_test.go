package core

// T4.2 trace 续接——traceparent 解析矩阵（口径 2）与 AttemptSpan 组装（口径 3/5）。
// W3C Trace Context 规范（2027-01-03 核实，facts.md 立据）：version 00；trace-id 32
// 小写 hex 非全零；parent-id 16 小写 hex 非全零；flags 2 hex；无效必须忽略（重启
// trace——网关侧兑现为 root 形态，口径 3：不报错、不影响请求）。

import (
	"strings"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

const (
	tpValidTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	tpValidSpanID  = "00f067aa0ba902b7"
)

// hexOK 断言 s 是恰好 n 位的小写 hex（W3C 词表；大写按规范无效）。
func hexOK(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func TestParseTraceparentMatrix(t *testing.T) {
	cases := []struct {
		name    string
		header  string
		traceID string
		spanID  string
	}{
		{"合法 55 字符", "00-" + tpValidTraceID + "-" + tpValidSpanID + "-01", tpValidTraceID, tpValidSpanID},
		{"flags 00 同样合法", "00-" + tpValidTraceID + "-" + tpValidSpanID + "-00", tpValidTraceID, tpValidSpanID},
		{"版本非 00", "01-" + tpValidTraceID + "-" + tpValidSpanID + "-01", "", ""},
		{"版本 ff（规范禁止）", "ff-" + tpValidTraceID + "-" + tpValidSpanID + "-01", "", ""},
		{"长度不足", "00-" + tpValidTraceID + "-00f067aa0ba902b-01", "", ""},
		{"trace-id 大写（规范只许小写）", "00-" + strings.ToUpper(tpValidTraceID) + "-" + tpValidSpanID + "-01", "", ""},
		{"trace-id 全零", "00-" + strings.Repeat("0", 32) + "-" + tpValidSpanID + "-01", "", ""},
		{"span-id 全零", "00-" + tpValidTraceID + "-" + strings.Repeat("0", 16) + "-01", "", ""},
		{"非 hex 字符", "00-" + strings.Repeat("g", 32) + "-" + tpValidSpanID + "-01", "", ""},
		{"字段数不对", "00-" + tpValidTraceID + "-" + tpValidSpanID, "", ""},
		{"空串（未带头）", "", "", ""},
	}
	for _, tc := range cases {
		traceID, spanID := parseTraceparent(tc.header)
		if traceID != tc.traceID || spanID != tc.spanID {
			t.Fatalf("[%s] parseTraceparent = (%q, %q), want (%q, %q)", tc.name, traceID, spanID, tc.traceID, tc.spanID)
		}
	}
}

func TestResolveTraceContextRootFallback(t *testing.T) {
	// 畸形（口径 3）：fresh 32-hex trace id、无 parent——绝不报错。
	tc := resolveTraceContext("garbage")
	if !hexOK(tc.traceID, 32) {
		t.Fatalf("畸形头的 root trace id = %q, want 32 位小写 hex", tc.traceID)
	}
	if tc.parentSpanID != "" {
		t.Fatalf("畸形头的 parent = %q, want 空（root）", tc.parentSpanID)
	}
	// 合法头：原样解析。
	tc2 := resolveTraceContext("00-" + tpValidTraceID + "-" + tpValidSpanID + "-01")
	if tc2.traceID != tpValidTraceID || tc2.parentSpanID != tpValidSpanID {
		t.Fatalf("合法头解析 = (%q, %q), want (%q, %q)", tc2.traceID, tc2.parentSpanID, tpValidTraceID, tpValidSpanID)
	}
}

func TestNewAttemptSpanAssembly(t *testing.T) {
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	p := NewProxy(mustURL(t, "http://127.0.0.1:1"))
	p.Clock = clk
	tc := traceContext{traceID: tpValidTraceID, parentSpanID: tpValidSpanID}
	start := clk.Now()
	end := clk.Now().Add(3 * time.Millisecond)
	sp := p.newAttemptSpan(tc, 2, "up.example.com:443", "failover_open", 502,
		3*time.Millisecond, string(anthropic.ClassTransient), start, end)

	if sp.TraceID != tpValidTraceID {
		t.Fatalf("TraceID = %q, want %q（入站 trace 原样）", sp.TraceID, tpValidTraceID)
	}
	if sp.ParentSpanID != tpValidSpanID {
		t.Fatalf("ParentSpanID = %q, want %q（挂入站 span 之下——验收 1）", sp.ParentSpanID, tpValidSpanID)
	}
	if !hexOK(sp.SpanID, 16) || sp.SpanID == tpValidSpanID {
		t.Fatalf("SpanID = %q, want 全新 16 位小写 hex 且 ≠ 父", sp.SpanID)
	}
	if sp.Attempt != 2 || sp.Upstream != "up.example.com:443" || sp.Reason != "failover_open" {
		t.Fatalf("attempt/上游/reason = (%d, %q, %q), want (2, up.example.com:443, failover_open)", sp.Attempt, sp.Upstream, sp.Reason)
	}
	if sp.HTTPStatus != 502 || sp.TTFTMS != 3 || sp.Class != string(anthropic.ClassTransient) {
		t.Fatalf("status/ttft/class = (%d, %d, %q), want (502, 3, transient)", sp.HTTPStatus, sp.TTFTMS, sp.Class)
	}
	if sp.Start.UnixNano() != start.UnixNano() || sp.End.UnixNano() != end.UnixNano() {
		t.Fatalf("起止 = (%d, %d), want 注入时钟原样 (%d, %d)", sp.Start.UnixNano(), sp.End.UnixNano(), start.UnixNano(), end.UnixNano())
	}
}

// FuzzParseTraceparent（AGENTS：解析器类必须带 fuzz）：任何被接受的产物必须是
// 恰长的合法小写 hex；其余一律无效（走 root 兜底）。
func FuzzParseTraceparent(f *testing.F) {
	f.Add("00-" + tpValidTraceID + "-" + tpValidSpanID + "-01")
	f.Add("")
	f.Add("garbage")
	f.Add("00-00000000000000000000000000000000-00f067aa0ba902b7-01")
	f.Fuzz(func(t *testing.T, v string) {
		traceID, spanID := parseTraceparent(v)
		if traceID == "" {
			return // 无效 → resolveTraceContext 走请求级 root
		}
		if !hexOK(traceID, 32) || !hexOK(spanID, 16) {
			t.Fatalf("解析产物非法: (%q, %q)", traceID, spanID)
		}
	})
}
