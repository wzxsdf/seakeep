package sse

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// FuzzSSE 攻击解析器（验收第 2 条：无 panic、无死循环），并断言切块不变性：
// 同一输入无论按什么粒度切块喂入，事件序列与错误类别必须与整块喂入一致。
// fuzz 输入为 data + 切块方式 + 行上限三者，上限取小值以便在短输入内命中超限路径。
func FuzzSSE(f *testing.F) {
	seeds := []string{
		"data: hello\n\n",
		"event: ping\r\ndata: {}\r\n\r\n",
		": comment\r\r",
		"\xEF\xBB\xBFdata: x\n\ndata:",
		"id: 1\r\nretry: 5000\n\n",
		"data: a\ndata:\ndata: b\n\n",
		"event:\n\n\x00\r\n",
		strings.Repeat("x", 64),
	}
	for _, s := range seeds {
		f.Add([]byte(s), byte(0), uint16(0))
		f.Add([]byte(s), byte(3), uint16(64))
	}
	f.Fuzz(func(t *testing.T, data []byte, mode byte, limit uint16) {
		lim := int(limit)
		if lim <= 0 || lim > 1<<16 {
			lim = 1 << 16
		}
		whole := fuzzDecode(data, lim, nil)
		chunked := fuzzDecode(data, lim, fuzzChunkSize(data, mode))
		if !reflect.DeepEqual(whole, chunked) {
			t.Fatalf("切块不变性被破坏\n输入: %q\n整块: %#v\n切块: %#v", data, whole, chunked)
		}
	})
}

// fuzzChunkSize 从 data 自身派生切块大小（1–7 字节），mode==0 时退化为逐字节；
// 大小恒 ≥1，保证推进、无死循环。
func fuzzChunkSize(data []byte, mode byte) func(pos int) int {
	if mode == 0 || len(data) == 0 {
		return func(int) int { return 1 }
	}
	return func(pos int) int { return int(data[pos%len(data)])%7 + 1 }
}

type fuzzResult struct {
	Events []Event
	ErrIs  string // ""：无错误；否则错误类别（解析器只产 ErrLineTooLong，其余原样记录）
}

func fuzzDecode(data []byte, lim int, chunkSize func(pos int) int) fuzzResult {
	d := NewDecoder(WithLineLimit(lim))
	var res fuzzResult
	pos := 0
	for {
		end := len(data)
		if chunkSize != nil {
			if size := chunkSize(pos); size < end-pos {
				end = pos + size
			}
		}
		got, err := d.Feed(data[pos:end])
		res.Events = append(res.Events, got...)
		if err != nil {
			res.ErrIs = fuzzErrClass(err)
			return res
		}
		if end >= len(data) {
			break
		}
		pos = end
	}
	rest, err := d.Flush()
	res.Events = append(res.Events, rest...)
	if err != nil {
		res.ErrIs = fuzzErrClass(err)
	}
	return res
}

func fuzzErrClass(err error) string {
	if errors.Is(err, ErrLineTooLong) {
		return "line-too-long"
	}
	return "other: " + err.Error()
}
