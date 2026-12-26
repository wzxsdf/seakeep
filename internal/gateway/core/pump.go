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
	Stalled   bool  // T3.3a：网关主动中止（stream_idle/max_duration 超时）且未见 message_stop——与 Truncated 的分界：EOF = truncated，网关超时 = stalled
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
	return pumpLoop(w, resp.Body, writeTimeout, sse.NewDecoder(), PumpResult{}, false, onEvent, nil, nil)
}

// pumpLoop 是泵送主循环（pumpStream 与窗口出口 pumpWindowedExit 共用）：原始字节
// 逐块写 + 立即 Flush，同一份字节喂解析器产生事件回调；sawStop 由调用方带入
// （窗口出口可能已在缓冲期见到 stop——无内容完整流不算截断）。guard 非 nil 时
// 每次成功 Read 重置 idle 期限、读错误按触发原因标记 Stalled（T3.3a 口径 2/3）。
// ka 非 nil 时启用保活补发（T3.3b）：写经 ka.mu 串行化，任何收尾路径 stop 补发器。
func pumpLoop(w http.ResponseWriter, body io.Reader, writeTimeout time.Duration, dec *sse.Decoder, res PumpResult, sawStop bool, onEvent func(sse.Event), guard *attemptGuard, ka *keepalive) PumpResult {
	if ka != nil {
		// 正常 EOF / 截断 / stalled / 写失败——所有出口都停掉保活 goroutine，
		// 且**等它完全退出**再让 handler 返回：net/http 在 finishRequest 会回收
		// bufio.Writer，补发写若还进行中即数据竞争（全包 -race 实测抓到）。
		// 等待上界 = 一次带写截止的补发写（writeTimeout），不会无界悬挂。
		defer func() {
			ka.stop()
			ka.waitDone()
		}()
	}
	rc := http.NewResponseController(w)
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
		if ka != nil {
			ka.mu.Lock() // 与保活补发串行化同一 ResponseWriter（含写截止窗口）
			defer ka.mu.Unlock()
		}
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
		n, rerr := body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			res.Bytes += int64(n)
			if werr := writeChunk(chunk); werr != nil {
				res.Err = fmt.Errorf("gateway: 写客户端失败: %w", werr) // 客户端断开/写超时走这里
				return res
			}
			evs, ferr := dec.Feed(chunk)
			handle(evs, ferr)
			if guard != nil {
				guard.Reset() // 有字节即上游活着：延长 idle 期限
			}
		}
		if rerr != nil {
			// 归因顺序（T3.3a）：看门狗已触发时，即使上游因被取消而「干净关流」
			// （Read 以 EOF 形态返回），也归因网关超时——stalled，绝不标 truncated。
			if guard != nil && guard.Reason() != guardNone {
				res.Stalled = true
				res.Err = fmt.Errorf("gateway: %s 超时中止（未见 message_stop）", guardReasonText(guard.Reason()))
			} else if !errors.Is(rerr, io.EOF) {
				res.Err = fmt.Errorf("gateway: 读上游失败: %w", rerr)
			}
			break
		}
	}
	// EOF：交付解析器内以终结符收尾的最后一帧（半帧按设计丢弃）
	fevs, ferr := dec.Flush()
	handle(fevs, ferr)
	// 语义分界（T3.3a）：EOF 未见 stop = truncated；网关超时主动中止 = stalled——互斥。
	res.Truncated = !sawStop && !res.Stalled
	return res
}

// isMessageStop 用协议层归一化判定完成事件；data 畸形的帧不算 stop——EOF 时
// 会如实标记 truncated，而不是放过残流。
func isMessageStop(ev sse.Event) bool {
	se, err := anthropic.NormalizeEvent(ev)
	return err == nil && se.Kind == anthropic.StreamMessageStop
}

// ---- T3.2a：前导缓冲与安全窗口（ADR-0004）----
// pumpStream 保持 v0.1 契约（调用方先写头）——T1.5 既有测试零改动；窗口语义由
// pumpWindowed 承载：前导原始字节进有界缓冲、绝不写给客户端，窗口出口（首个内容
// 证据或 message_stop）才写头并放行；窗口内失败以 windowFailure 交 attempt 循环决策。
// 主循环抽为 pumpLoop 供两处共用——前导解码器状态天然续流，事件/字节都不重复。

// windowFailKind 区分窗口内失败源——决策与交付方式都取决于它。
type windowFailKind uint8

const (
	windowTransport   windowFailKind = iota + 1 // 前导内 EOF/读错误——可重试，耗尽给网关错误
	windowStreamError                           // 前导内流内 error 事件——可重试，耗尽透传原文
	windowAbort                                 // 前导超限——中止，不可重试
)

// windowFailure 描述一次未交付的窗口失败；preamble 是已缓冲的原始字节
// （流内 error 透传时原样写给客户端）；errType 是流内 error 事件的 error.type
// （b 段口径 3：分类进 protocol.StreamErrorClass）。
type windowFailure struct {
	kind     windowFailKind
	preamble []byte
	err      error
	errType  string
}

// errPreambleTooLarge 表示前导缓冲超过上限（网关自身的错误，转 502）。
var errPreambleTooLarge = errors.New("gateway: 前导缓冲超过上限")

// isPreambleKind 判定「仍属前导」的事件类别：message_start、ping、message_delta
// （空消息流的 delta 可先于任何内容块）。白名单之外的类别——content_block_*、
// 以及协议不认识的未识别/畸形事件——一律按内容证据处理：窗口出口，字节照常透传。
// 理由有二：合法流的第一个内容事件是 content_block_start（delta/stop 先到属畸形
// 但同样证明内容已开始）；协议外事件不认识就放行——缓冲语义下宁可早出口（多
// 透传）也不吞内容，v0.1 对任意 SSE 原样转发的语义在窗口下保持。
func isPreambleKind(k anthropic.StreamKind) bool {
	switch k {
	case anthropic.StreamMessageStart, anthropic.StreamPing, anthropic.StreamMessageDelta:
		return true
	}
	return false
}

// pumpWindowed 带安全窗口的流式泵：Preamble（缓冲）→ 窗口出口（写头 + 放行）→
// pumpLoop 继续 Streaming → Done/Truncated（v0.1 语义不变）。未见内容证据而
// EOF/读错误/流内 error/前导超限 → 返回 (false, 已解析统计, 失败描述)，此刻客户端
// 零字节、头未写出。onEvent 照常收到前导期事件（遥测旁路不缺席，且只此一次）。
func pumpWindowed(ctx context.Context, w http.ResponseWriter, resp *http.Response, writeTimeout time.Duration, onEvent func(sse.Event), preambleLimit int64, attempts int, fb *time.Duration, guard *attemptGuard, ka *keepalive) (bool, PumpResult, *windowFailure) {
	if writeTimeout <= 0 {
		writeTimeout = DefaultWriteTimeout
	}
	dec := sse.NewDecoder()
	var res PumpResult
	var buf []byte
	sawStop := false
	scratch := make([]byte, 32*1024)
	fail := func(kind windowFailKind, err error) (bool, PumpResult, *windowFailure) {
		return false, res, &windowFailure{kind: kind, preamble: buf, err: err}
	}
	for {
		n, rerr := resp.Body.Read(scratch)
		if n > 0 {
			chunk := scratch[:n]
			if int64(len(buf))+int64(len(chunk)) > preambleLimit {
				return fail(windowAbort, errPreambleTooLarge)
			}
			buf = append(buf, chunk...)
			evs, ferr := dec.Feed(chunk)
			if ferr != nil {
				res.ParseErrs++ // 解析失败不影响缓冲——原始字节在窗口出口原样放行
			}
			res.Events += len(evs)
			// 出口扫描扫完整批：单次 Read 常把多帧凑在一块，content_block_start 与
			// message_stop 可能同批——提前 break 会丢掉同批的 stop，完整流被误标截断。
			exit := false
			for _, ev := range evs {
				if guard != nil {
					guard.MarkFirstEvent() // 首事件到达即解除 ttft 线（01 §6.3：ttft 管到首个事件）
				}
				if onEvent != nil {
					onEvent(ev) // 前导期事件也进遥测旁路（tap 只此一次，无重放）
				}
				se, nerr := anthropic.NormalizeEvent(ev)
				if nerr != nil {
					// 未识别/畸形事件按内容证据处理（见 isPreambleKind）：出口。
					exit = true // 继续扫完本批（stop 可能同批）
					continue
				}
				if se.Kind == anthropic.StreamError && !exit {
					// 仍在窗口内的 error 事件：失败但可透传（原文在 buf）；
					// error.type 留给决策层分类（b 段口径 3）。
					// exit 之后的 error 属内容阶段，字节照常透传（v0.1 语义）。
					return false, res, &windowFailure{
						kind:     windowStreamError,
						preamble: buf,
						err:      errors.New("gateway: 前导内收到流内 error 事件"),
						errType:  anthropic.StreamErrorType(ev.Data),
					}
				}
				if se.Kind == anthropic.StreamMessageStop {
					sawStop = true // 无内容完整流：成功出口
					exit = true
					continue
				}
				if isPreambleKind(se.Kind) {
					continue // 前导帧（message_start/ping/message_delta），继续缓冲
				}
				// 其余类别（content_block_* 与未来新增）：内容证据，出口。
				exit = true
			}
			if exit {
				return pumpWindowedExit(w, resp, buf, sawStop, res, writeTimeout, dec, onEvent, attempts, fb, guard, ka)
			}
		}
		if rerr != nil {
			// 归因顺序同 pumpLoop：看门狗已触发优先于 EOF 判定（max 若被 EOF 搪塞成
			// windowTransport 会被误重试——30m 再烧一轮）。
			if guard != nil && guard.Reason() != guardNone {
				switch guard.Reason() {
				case guardTTFT:
					// 首事件未在 ttft 内到达——窗口内失败，走既有重试（验收 1）
					return fail(windowTransport, fmt.Errorf("gateway: ttft 超时（首事件 %v 内未到）", guard.t.TTFT))
				case guardIdle:
					return fail(windowTransport, fmt.Errorf("gateway: stream_idle 超时（前导期 %v 无事件）", guard.t.StreamIdle))
				default: // guardMax
					// 单 attempt 总时长兜底——中止不重试（重试只是再烧 30m）
					return fail(windowAbort, fmt.Errorf("gateway: max_duration 超时（%v 无首事件）", guard.t.MaxDuration))
				}
			}
			if errors.Is(rerr, io.EOF) {
				return fail(windowTransport, errors.New("gateway: 上游在前导内结束（未见内容与 message_stop）"))
			}
			return fail(windowTransport, fmt.Errorf("gateway: 读上游失败: %w", rerr))
		}
	}
}

// pumpWindowedExit 是窗口出口：写诊断头 + 写头（透传 + 剥 Content-Length）+ 放行前导原文 +
// 交 pumpLoop 继续（前导解码器原样续流——事件与字节都不重复）。出口写客户端失败时
// 头已发出无法重试，按泵语义记 res.Err 如实收尾。
func pumpWindowedExit(w http.ResponseWriter, resp *http.Response, buf []byte, sawStop bool, res PumpResult, writeTimeout time.Duration, dec *sse.Decoder, onEvent func(sse.Event), attempts int, fb *time.Duration, guard *attemptGuard, ka *keepalive) (bool, PumpResult, *windowFailure) {
	rc := http.NewResponseController(w)
	setTTFTHeader(w, fbDeref(fb))
	copyResponseHeader(w, resp, attempts, true)
	w.WriteHeader(resp.StatusCode)
	var werr error
	_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
	if len(buf) > 0 {
		if _, werr = w.Write(buf); werr == nil {
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
				if fe, ok := fl.(interface{ FlushError() error }); ok {
					werr = fe.FlushError()
				}
			}
		}
	}
	_ = rc.SetWriteDeadline(time.Time{})
	res.Bytes += int64(len(buf))
	if werr != nil {
		res.Err = fmt.Errorf("gateway: 写客户端失败: %w", werr)
		return true, res, nil // 头已发出：无法重试，按泵写失败语义如实收尾
	}
	// 头与前导原文均已写出：此刻起进入交付期——保活补发自此启动（ADR-0004：
	// 前导期绝不生成；写失败路径在上方 return，不会启动）。
	if ka != nil {
		ka.start()
	}
	out := pumpLoop(w, resp.Body, writeTimeout, dec, res, sawStop, onEvent, guard, ka)
	return true, out, nil
}

// guardReasonText 观测文本（日志/事件用）。
func guardReasonText(r guardReason) string {
	switch r {
	case guardTTFT:
		return "ttft"
	case guardIdle:
		return "stream_idle"
	case guardMax:
		return "max_duration"
	}
	return "unknown"
}

// isEventStream 判断响应是否 SSE。C14 的 Bedrock 二进制流不是该类型，
// 走缓冲透传路径，字节不改写（v0.1 的透明透传语义）。
func isEventStream(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && mt == "text/event-stream"
}

// fbDeref 解引用首字节时延观测位（nil 安全——零 hook 路径无观测）。
func fbDeref(fb *time.Duration) time.Duration {
	if fb == nil {
		return 0
	}
	return *fb
}
