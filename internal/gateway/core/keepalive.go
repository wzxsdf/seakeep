package core

import (
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// 本文件是 T3.3b 的保活补发（01 §6.3 验收 3，口径 4）：上游长时间不发 ping 且思考
// 很久时，网关向客户端补发保活帧。与不可协商项 2 的边界（必须随代码可验证）：
// 生成的 ping 是 01 §6.3 明文批准的**保活字节**，不是内容事件——绝不生成 message_stop
// 或任何内容；帧不经解析器、不进 tap、不计 Events（网关生成 ≠ 上游事件）。

// keepaliveFrame 与金样本逐字节一致（testdata/golden/glm53-docsum-*-20261214.sse，
// T1.8 真实流、人已批准入库）——客户端解析器无需认识「第二种 ping」。
const keepaliveFrame = "event: ping\ndata: {\"type\": \"ping\"}\n\n"

// keepalive 是流式交付期的保活器：每隔 gap 向客户端补发一帧 ping。
// 生命周期：窗口出口（响应头已写出，ADR-0004 前导期绝不生成）由 pumpWindowedExit
// start；pumpLoop 任何收尾路径 stop 后**必须 waitDone**（handler 不得在补发写进行中
// 返回——net/http finishRequest 会回收 bufio.Writer）——goroutine 退出路径明确（AGENTS）。
// 并发：mu 与 pumpLoop 的 writeChunk 共用，串行化同一 ResponseWriter 上的写与
// 写截止窗口；PumpResult/RequestInfo 一概不碰（遥测不受保活影响，且避免数据竞争）。
// 补发**不重置** stream_idle 看门狗——它不代表上游活性（口径 4）。
type keepalive struct {
	w            http.ResponseWriter
	gap          time.Duration
	writeTimeout time.Duration
	clock        testutil.Clock
	mu           sync.Mutex
	stopCh       chan struct{}
	stopOnce     sync.Once
	done         chan struct{} // 关闭于 goroutine 退出（测试同步点）
	firedN       atomic.Int32  // 成功补发帧数（测试观测）
}

// newKeepalive 构造保活器（不启动）。gap <= 0 取默认；clock nil 用 wallClock；
// writeTimeout <= 0 取 DefaultWriteTimeout（与泵同一写截止口径）。
func newKeepalive(w http.ResponseWriter, gap time.Duration, clock testutil.Clock, writeTimeout time.Duration) *keepalive {
	if gap <= 0 {
		gap = defaultKeepaliveGap
	}
	if clock == nil {
		clock = wallClock{}
	}
	if writeTimeout <= 0 {
		writeTimeout = DefaultWriteTimeout
	}
	return &keepalive{
		w: w, gap: gap, writeTimeout: writeTimeout, clock: clock,
		stopCh: make(chan struct{}), done: make(chan struct{}),
	}
}

func (k *keepalive) start() { go k.run() }

func (k *keepalive) run() {
	defer close(k.done)
	timer := k.clock.After(k.gap)
	for {
		select {
		case <-k.stopCh:
			return
		case <-timer:
			if !k.writePing() {
				// 客户端已断开：泵的下一次写会如实报错并收尾，这里不重复归因。
				return
			}
			k.firedN.Add(1)
			timer = k.clock.After(k.gap)
		}
	}
}

// writePing 在写截止窗口内补发一帧并立即冲刷（补发的意义就是立刻上线）。
// 返回 false 表示写失败（客户端断开/写超时）。
func (k *keepalive) writePing() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	rc := http.NewResponseController(k.w)
	_ = rc.SetWriteDeadline(time.Now().Add(k.writeTimeout))
	_, err := k.w.Write([]byte(keepaliveFrame))
	if err == nil {
		if fl, ok := k.w.(http.Flusher); ok {
			fl.Flush()
			if fe, ok := fl.(interface{ FlushError() error }); ok {
				err = fe.FlushError()
			}
		}
	}
	_ = rc.SetWriteDeadline(time.Time{})
	return err == nil
}

func (k *keepalive) stop() { k.stopOnce.Do(func() { close(k.stopCh) }) }

func (k *keepalive) waitDone()    { <-k.done }
func (k *keepalive) fired() int32 { return k.firedN.Load() }
