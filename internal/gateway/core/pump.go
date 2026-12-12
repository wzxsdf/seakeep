package core

import (
	"context"
	"errors"
	"net/http"
	"time"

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
	Truncated bool  // 上游结束时未见 message_stop（C3 异常形态；日志在 T2.1 接线）
	Err       error // 非零 = 非正常收尾（上游读错误或写客户端失败）。响应头已发出，状态码无法再改
}

// pumpStream 把上游 SSE 响应泵给客户端。
func pumpStream(_ context.Context, _ http.ResponseWriter, _ *http.Response, _ time.Duration, _ func(sse.Event)) PumpResult {
	return PumpResult{} // stub: T1.5 未实现
}
