package core

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/retry"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.3a：超时的端到端形态（注入时钟，确定性；时间敏感家族预防——无绝对毫秒断言）----
// 推进纪律：时钟推进只到「目标事件发生」为止；attempt 2 起依赖真实交付、不再推进
// （避免推进叠加越过 idle 间隔造成伪停顿）。

func timeoutsProxy(t *testing.T, up *httptest.Server, factory func() RetryController, clk *testutil.FakeClock, mut func(*Timeouts), onDone func(RequestInfo)) *httptest.Server {
	t.Helper()
	p := NewProxy(mustURL(t, up.URL))
	p.Clock = clk
	p.RetryFactory = factory
	if mut != nil {
		p.Timeouts = DefaultTimeouts()
		mut(&p.Timeouts)
	}
	if onDone != nil {
		p.OnRequestDone = onDone
	}
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })
	return ts
}

// 验收 1：ttft 超时（前导期上游静默）→ 失败进窗口 → 第二个 attempt 交付完整流——
// 客户端完全无感（注入时钟把 ttft 驱动到点，无真实等待）。
func TestTTFTTimeoutRetriedInvisibly(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			<-r.Context().Done() // 静默到被网关超时取消
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, f := range winFull {
			_, _ = w.Write(f)
		}
	}))
	t.Cleanup(func() { up.Close() })

	r := &observRetrier{ds: []retry.Decision{{Retry: true}}}
	clk := testutil.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	var info atomic.Value
	ts := timeoutsProxy(t, up, func() RetryController { return r }, clk, nil, func(ri RequestInfo) { info.Store(ri) })

	done := make(chan struct{})
	var status int
	var body []byte
	var postErr error
	go func() {
		defer close(done)
		// goroutine 内不得 t.Fatalf（Goexit 会让 <-done 永闭）——错误带回主 goroutine 断言。
		client := &http.Client{Timeout: 20 * time.Second}
		resp, err := client.Post(ts.URL+"/v1/messages?beta=true", "application/json", strings.NewReader(matrixBody))
		if err != nil {
			postErr = err
			return
		}
		defer func() { _ = resp.Body.Close() }()
		status = resp.StatusCode
		body, _ = io.ReadAll(resp.Body)
	}()

	// 双同步点：① 看门狗注册（hard+ttft 挂上）；② attempt 1 已在上游静默挂住
	//（calls==1）。缺②时推进可能跑在 dial 完成前——attempt 1 被取消于拨号途中、
	// 重试反而吃到 n==1 静默剧本，整个序列失去确定性（本次挂死的根因）。
	spinUntil(t, func() bool { return clk.PendingTimers() == 2 }, "attempt1 看门狗注册")
	spinUntil(t, func() bool { return calls.Load() == 1 }, "attempt1 已在上游静默挂住")
	// 定数推进：恰好 2×60s 触发 ttft，然后完全停手——attempt 2 实时交付。
	clk.Advance(60 * time.Second)
	clk.Advance(60 * time.Second)
	t.Logf("probe: after advances calls=%d pendingTimers=%d", calls.Load(), clk.PendingTimers())
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Logf("probe: 3s 后仍未完成 calls=%d pending=%d", calls.Load(), clk.PendingTimers())
	}
	<-done
	if postErr != nil {
		t.Fatalf("请求失败: %v", postErr)
	}
	if status != 200 || !bytes.Equal(body, bytes.Join(winFull, nil)) {
		t.Fatalf("ttft 重试交付异常: status=%d len=%d", status, len(body))
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("上游被调用 %d 次, want 2", got)
	}
	ri := info.Load().(RequestInfo)
	if ri.Attempts != 2 || ri.Stalled {
		t.Fatalf("快照不符: attempts=%d stalled=%v", ri.Attempts, ri.Stalled)
	}
}

// 验收 2：stream_idle 超时（流式期上游静默）→ 中止并标记 stalled——
// 头已写出不重试，客户端收到截断前的原始字节，Stalled 如实（Truncated 语义不变）。
func TestIdleTimeoutMarksStalled(t *testing.T) {
	partial := [][]byte{
		winStart,
		sseFrame("content_block_start", `{"index":0,"type":"text"}`),
		sseFrame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"half"}}`),
	}
	started := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, f := range partial {
			_, _ = w.Write(f)
		}
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		close(started)
		<-r.Context().Done() // 之后一直静默，直到被 idle 看门狗取消
	}))
	t.Cleanup(func() { up.Close() })

	clk := testutil.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	var info atomic.Value
	ts := timeoutsProxy(t, up, nil, clk, nil, func(ri RequestInfo) { info.Store(ri) })

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Post(ts.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200（头已在窗口出口写出）", resp.StatusCode)
	}
	first, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	if len(first) == 0 {
		t.Fatal("未收到首批字节")
	}
	<-started // 前导三帧已写、上游静默挂住

	// 注册同步：此刻挂起的应为 hard + 首事件前的 ttft（已因首事件被替换、再未触发）+
	// 首事件后的 idle + keepalive gap（T3.3b：头已写出即挂上，100s 未到点）= 4 个；
	// 挂上后才推进。
	spinUntil(t, func() bool { return clk.PendingTimers() == 4 }, "idle 定时器注册")
	// 单次推进 150s：流式期 idle 定时器（首事件后注册）恰好在本次越过——只推进一次，
	// 不给「推进叠加越过读间间隔」留机会。
	clk.Advance(150 * time.Second)
	t.Logf("probe: after advance pending=%d", clk.PendingTimers())
	rest, _ := io.ReadAll(resp.Body)
	_ = rest
	for i := 0; i < 300; i++ {
		if _, ok := info.Load().(RequestInfo); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ri, ok := info.Load().(RequestInfo); ok {
		t.Logf("probe: stalled=%v trunc=%v err=%v attempts=%d pendingAfter=%d",
			ri.Stalled, ri.Truncated, ri.Err, ri.Attempts, clk.PendingTimers())
	} else {
		t.Log("probe: 请求未收尾（info 未回填）")
	}

	ri := info.Load().(RequestInfo)
	if !ri.Stalled {
		t.Fatalf("idle 中止应标记 Stalled（快照: %+v）", ri)
	}
	if ri.Truncated {
		t.Fatal("Truncated 语义是「EOF 未见 stop」——idle 中止应走 Stalled 而非 Truncated")
	}
	if ri.Err == nil {
		t.Fatal("idle 中止是非正常收尾，Err 应非空")
	}
}

// 前导期静默 + 重试耗尽 → 网关错误（第二次仍静默，decider 停止）。MaxDuration 的
// 端到端面由 guard 单测钉住（本形态推进总量远小于 30m，不会到点）。
func TestPreambleSilenceExhaustedGatewayError(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	t.Cleanup(func() { up.Close() })

	r := &observRetrier{ds: []retry.Decision{{Retry: true}, {Retry: false, Stop: retry.StopClassFinal}}}
	clk := testutil.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	ts := timeoutsProxy(t, up, func() RetryController { return r }, clk,
		func(t2 *Timeouts) { t2.TTFT = 60 * time.Second }, nil)

	done := make(chan struct{})
	var status int
	go func() {
		defer close(done)
		status, _ = windowPost(t, ts.URL)
	}()
	for len(func() []retry.Facts { r.mu.Lock(); defer r.mu.Unlock(); return r.facts }()) < 2 {
		clk.Advance(60 * time.Second)
		select {
		case <-done:
			goto finished
		default:
		}
	}
	<-done
finished:
	if status != http.StatusBadGateway {
		t.Fatalf("耗尽后应得网关 502, got %d", status)
	}
}
