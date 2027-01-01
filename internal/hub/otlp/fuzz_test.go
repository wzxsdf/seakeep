package otlp

// T4.1a 口径 5：解码器必须带 fuzz（AGENTS：解析器类必 fuzz）——任意 (content-type,
// body) 下永不 panic、永不阻塞语义外的影响（纯函数）。

import "testing"

func FuzzDecode(f *testing.F) {
	f.Add("application/json", []byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"x"}}]}]}]}`))
	f.Add("application/x-protobuf", []byte{0x0a, 0x02, 0x0a, 0x00})
	f.Add("application/json", []byte(`{"resourceSpans":[]}`))
	f.Add("text/plain", []byte("hello"))
	f.Add("", []byte{})
	f.Fuzz(func(t *testing.T, ct string, body []byte) {
		_, _ = DecodeLogs(body, ct)
		_, _ = DecodeMetrics(body, ct)
		_, _ = DecodeTraces(body, ct)
	})
}
