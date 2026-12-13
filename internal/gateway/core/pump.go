package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/sse"
)

// DefaultWriteTimeout 是泵向客户端单次写的默认超时：60 s。设计 §6.3 没有这一段，
// 取「远短于客户端 300 s 看门狗（C11）」的量级——客户端停止读取时不悬挂。
const DefaultWriteTimeout = 60 * time.Second

// DefaultNonStreamLimit 是非流式响应的缓冲上限默认值：32 MiB，与请求体同口径。
const DefaultNonStreamLimit = 32 << 20

// errNonStreamTooLarge 表示非流式响应超过缓冲上限（网关自身的错误，转 502）。
var errNonStreamTooLarge = errors.New("gateway: 上游响应超过缓冲上限")

// PumpResult 汇总一次流式泵送的结果，供遥测（T2.1）与测试观测。
type PumpResult struct {
	Bytes     int64 // 写给客户端的原始字节数
	Events    int   // sse 解析出的完整事件数
	ParseErrs int   // sse 解析失败次数（转发不中断——字节保真优先，问题留给遥测）
	Truncated bool  // 上游结束时未见 message_stop（C3 异常形态；日志在 T2.1 接线）
	Err       error // 非零 = 泵送非正常收尾（上游读错误或写客户端失败）。响应头已发出，状态码无法再改
}

// pumpStream 把上游 SSE 响应泵给客户端：原始字节逐块写 + 立即 Flush（C2/C4），
// 同一份字节喂 sse 解析器产生事件回调。EOF 未见 message_stop → Truncated；
// 绝不伪造任何事件（AGENTS 不可协商项 2）。调用方已写出响应头，故任何失败都
// 只能截断流并记录，不能改状态码。writeTimeout <= 0 取 DefaultWriteTimeout。
func pumpStream(_ context.Context, w http.ResponseWriter, resp *http.Response, writeTimeout time.Duration, onEvent func(sse.Event)) PumpResult {
	// ctx 目前经 resp.Body 生效（上游请求以 r.Context() 构造，客户端断开即取消读取）；
	// 显式参数留给 T3.x 的 attempt 循环注入超时上下文。
	if writeTimeout <= 0 {
		writeTimeout = DefaultWriteTimeout
	}
	rc := http.NewResponseController(w)
	dec := sse.NewDecoder()
	var res PumpResult
	sawStop := false
	handle := func(evs []sse.Event, ferr error) {
		if ferr != nil {
			res.ParseErrs++ // 解析失败不影响转发——发往客户端的始终是原始字节
			return
		}
		res.Events += len(evs)
		for _, ev := range evs {
			if onEvent != nil {
				onEvent(ev)
			}
			if !sawStop && isMessageStop(ev) {
				sawStop = true
			}
		}
	}

	buf := make([]byte, 32*1024)
	// writeChunk 把「写+冲」放进同一个写截止窗口：armed 紧贴 Write、Flush 之后清零
	// ——Read 的阻塞段（上游帧间隔，长 thinking 靠 ping 保活的正是这种）绝不计入，
	// 健康流不会被误杀（审查 major-1a）。
	writeChunk := func(chunk []byte) error {
		_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
		var err error
		if _, err = w.Write(chunk); err == nil {
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush() // C2：有字节就给，绝不攒批；Flush 强制 2048 B 缓冲触网，小帧同样受写截止约束
				// net/http 的 response.Flush 丢弃错误（Go 源码：Flush() { FlushError() }），
				// 必须用 FlushError 断言取真实写错误，否则写超时会被误记成干净截断（major-1b）
				if fe, ok := fl.(interface{ FlushError() error }); ok {
					err = fe.FlushError()
				}
			}
		}
		_ = rc.SetWriteDeadline(time.Time{}) // 清零：下一轮 Read 不受本窗口约束
		return err
	}
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			res.Bytes += int64(n)
			if werr := writeChunk(chunk); werr != nil {
				res.Err = fmt.Errorf("gateway: 写客户端失败: %w", werr) // 客户端断开/写超时走这里
				return res
			}
			evs, ferr := dec.Feed(chunk)
			handle(evs, ferr)
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				res.Err = fmt.Errorf("gateway: 读上游失败: %w", rerr)
			}
			break
		}
	}
	// EOF：交付解析器内以终结符收尾的最后一帧（半帧按设计丢弃）
	fevs, ferr := dec.Flush()
	handle(fevs, ferr)
	res.Truncated = !sawStop
	return res
}

// isMessageStop 用协议层归一化判定完成事件；data 畸形的帧不算 stop——EOF 时
// 会如实标记 truncated，而不是放过残流。
func isMessageStop(ev sse.Event) bool {
	se, err := anthropic.NormalizeEvent(ev)
	return err == nil && se.Kind == anthropic.StreamMessageStop
}

// isEventStream 判断响应是否 SSE。C14 的 Bedrock 二进制流不是该类型，
// 走缓冲透传路径，字节不改写（v0.1 的透明透传语义）。
func isEventStream(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && mt == "text/event-stream"
}
