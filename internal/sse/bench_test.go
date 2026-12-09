package sse

import (
	"bytes"
	"testing"
)

// benchPayload 生成类 Anthropic Messages 的确定性流：message_start → ping →
// 32 个 text_delta → message_stop，夹注释行；重复到 ≥256 KiB。纯 ASCII、无随机数。
func benchPayload() []byte {
	var unit bytes.Buffer
	send := func(typ, body string) {
		unit.WriteString("event: ")
		unit.WriteString(typ)
		unit.WriteString("\ndata: ")
		unit.WriteString(body)
		unit.WriteString("\n\n")
	}
	send("message_start", `{"type":"message_start","message":{"id":"msg_01","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5","stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1234,"output_tokens":0}}}`)
	unit.WriteString(": keep-alive\n\n")
	send("ping", `{"type":"ping"}`)
	send("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	for i := 0; i < 32; i++ {
		send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"The quick brown fox jumps over the lazy dog. "}}`)
	}
	send("content_block_stop", `{"type":"content_block_stop","index":0}`)
	send("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":64}}`)
	send("message_stop", `{"type":"message_stop"}`)

	payload := make([]byte, 0, 256<<10)
	for len(payload) < 256<<10 {
		payload = append(payload, unit.Bytes()...)
	}
	return payload
}

// BenchmarkDecoder_WholeFeed 单次 Feed 整条流：衡量纯解析吞吐（验收第 3 条，目标 ≥300 MB/s）。
func BenchmarkDecoder_WholeFeed(b *testing.B) {
	payload := benchPayload()
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		d := NewDecoder()
		evs, err := d.Feed(payload)
		if err != nil || len(evs) == 0 {
			b.Fatalf("err=%v events=%d", err, len(evs))
		}
	}
}

// BenchmarkDecoder_Chunked4KiB 按 4 KiB 分块喂入：衡量跨块扫描与缓冲搬移的开销，
// 与 T1.5 流式泵的实际读块粒度一致。
func BenchmarkDecoder_Chunked4KiB(b *testing.B) {
	payload := benchPayload()
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		d := NewDecoder()
		total := 0
		for pos := 0; pos < len(payload); pos += 4096 {
			end := pos + 4096
			if end > len(payload) {
				end = len(payload)
			}
			evs, err := d.Feed(payload[pos:end])
			if err != nil {
				b.Fatal(err)
			}
			total += len(evs)
		}
		rest, err := d.Flush()
		if err != nil {
			b.Fatal(err)
		}
		if total+len(rest) == 0 {
			b.Fatal("没有解析出事件")
		}
	}
}
