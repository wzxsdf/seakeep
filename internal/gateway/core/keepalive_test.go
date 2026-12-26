package core

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.3b：保活补发 ping（口径 4）----
// 边界（01 §6.3 与不可协商项 2）：生成的 ping 是明文批准的保活字节，不是内容事件
// ——绕过解析器/tap/Events；前导期（响应头未写出）绝不生成（ADR-0004）；补发不
// 重置 stream_idle 看门狗（它不代表上游活性）。测试一律注入时钟，确定性推进。

// errWriter 模拟客户端已断开的写面（writePing 出错即静默退出，不碰 PumpResult）。
type errWriter struct{}

func (errWriter) Header() http.Header       { return http.Header{} }
func (errWriter) Write([]byte) (int, error) { return 0, errors.New("client gone") }
func (errWriter) WriteHeader(int)           {}
func (errWriter) Flush()                    {}

// 口径 4：默认 keepalive_gap = 100s（≈客户端事件级看门狗 300s 的 1/3，与
// stream_idle 150s 错开：补发先于中止）。
func TestKeepaliveGapDefault(t *testing.T) {
	if got := DefaultTimeouts().KeepaliveGap; got != 100*time.Second {
		t.Fatalf("默认 keepalive_gap = %v, want 100s", got)
	}
	if got := (Timeouts{}).fill().KeepaliveGap; got != 100*time.Second {
		t.Fatalf("零值 fill = %v, want 100s", got)
	}
}

// 生成字节与金样本逐字节一致（testdata/golden 真实流 T1.8 人批准形态：
// `event: ping\ndata: {"type": "ping"}\n\n`）——客户端解析器无需认识「第二种 ping」。
func TestKeepaliveFrameMatchesGolden(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC))
	rec := httptest.NewRecorder()
	k := newKeepalive(rec, 5*time.Second, clk, time.Second)
	k.start()
	spinUntil(t, func() bool { return clk.PendingTimers() == 1 }, "gap 定时器注册")
	clk.Advance(5 * time.Second)
	spinUntil(t, func() bool { return k.fired() == 1 }, "ping #1 发出")
	if got := rec.Body.String(); got != keepaliveFrame {
		t.Fatalf("ping 字节与金样本形态不符: %q", got)
	}
	clk.Advance(5 * time.Second)
	spinUntil(t, func() bool { return k.fired() == 2 }, "ping #2 发出")
	if got := rec.Body.String(); got != keepaliveFrame+keepaliveFrame {
		t.Fatalf("第二次补发字节不符: %q", got)
	}
	k.stop()
	k.waitDone() // 退出路径确定性（goleak 门）——stop 后绝不补发
	clk.Advance(5 * time.Second)
	if k.fired() != 2 {
		t.Fatalf("stop 后仍补发: fired=%d", k.fired())
	}
}

// 写失败（客户端已断开）→ 静默退出，不计数、不碰任何共享结果。
func TestKeepaliveWriteErrorStops(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC))
	k := newKeepalive(errWriter{}, 5*time.Second, clk, time.Second)
	k.start()
	spinUntil(t, func() bool { return clk.PendingTimers() == 1 }, "gap 定时器注册")
	clk.Advance(5 * time.Second)
	k.waitDone() // 写失败即退出
	if k.fired() != 0 {
		t.Fatalf("写失败不应计数: fired=%d", k.fired())
	}
}

// 观察点三（验收 3）：头已写出后上游长思考不发 ping → 网关按 gap 补发保活帧；
// ping 不重置 idle 看门狗（150s 到点照常中止 stalled）；不进 Events、不触发重试。
func TestKeepaliveEmittedDuringStreamSilence(t *testing.T) {
	started := make(chan struct{})
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, f := range [][]byte{
			winStart,
			sseFrame("content_block_start", `{"index":0,"type":"text"}`),
			sseFrame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"half"}}`),
		} {
			_, _ = w.Write(f)
		}
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		close(started)
		<-r.Context().Done() // 之后长思考静默——正是补发 ping 的形态
	}))
	t.Cleanup(func() { up.Close() })

	clk := testutil.NewFakeClock(time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC))
	var info atomic.Value
	ts := timeoutsProxy(t, up, nil, clk, func(t2 *Timeouts) {
		t2.KeepaliveGap = 60 * time.Second
		t2.StreamIdle = 150 * time.Second // gap 60s < idle 150s：补发先于中止
	}, func(ri RequestInfo) { info.Store(ri) })

	var mu sync.Mutex
	var body []byte
	var postErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		client := &http.Client{Timeout: 30 * time.Second}
		resp, err := client.Post(ts.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
		if err != nil {
			postErr = err
			return
		}
		defer func() { _ = resp.Body.Close() }()
		// 增量读取（ReadAll 要等 EOF 才返回——首字节同步点会永远等不到）。
		buf := make([]byte, 4096)
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				mu.Lock()
				body = append(body, buf[:n]...)
				mu.Unlock()
			}
			if rerr != nil {
				return
			}
		}
	}()
	<-started
	spinUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(body) > 0
	}, "客户端已收到首批内容字节（头已写出）")
	// 注册同步：hard(30m) + ttft 残留(120s) + idle(150s) + keepalive gap(60s) = 4。
	spinUntil(t, func() bool { return clk.PendingTimers() == 4 }, "keepalive 与 idle 定时器注册")
	clk.Advance(60 * time.Second) // ping #1；ka 重挂至 T+120s
	// 每次推进后等 ka goroutine 完成重挂（Advance 单遍派发——重挂跑在推进之后的
	// goroutine 里，不等待则下一发 Advance 扑空）。
	spinUntil(t, func() bool { return clk.PendingTimers() == 4 }, "ping#1 后 ka 重挂")
	clk.Advance(60 * time.Second) // ttft 残留到期（孤儿通道，无害）+ ping #2；ka 重挂至 180s
	spinUntil(t, func() bool { return clk.PendingTimers() == 3 }, "ping#2 后 ka 重挂（ttft 残留已清）")
	clk.Advance(30 * time.Second) // idle 150s 到点中止——单触发（180s 未越过）
	<-done
	if postErr != nil {
		t.Fatalf("请求失败: %v", postErr)
	}
	mu.Lock()
	got := string(body)
	mu.Unlock()
	if n := strings.Count(got, "event: ping"); n != 2 {
		t.Fatalf("补发 ping = %d 次, want 2（重挂后未越过的点不得补发）", n)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("上游被调用 %d 次, want 1（头已写出不重试）", got)
	}
	for i := 0; i < 300; i++ {
		if _, ok := info.Load().(RequestInfo); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	ri, ok := info.Load().(RequestInfo)
	if !ok {
		t.Fatal("请求未收尾")
	}
	if ri.Events != 3 {
		t.Fatalf("Events = %d, want 3（网关生成的 ping 不是上游事件，不计）", ri.Events)
	}
	if !ri.Stalled || ri.Truncated {
		t.Fatalf("补发不重置 idle：150s 到点应 stalled 且非 truncated: stalled=%v trunc=%v", ri.Stalled, ri.Truncated)
	}
	if ri.Err == nil {
		t.Fatal("idle 中止是非正常收尾，Err 应非空")
	}
}

// ADR-0004：窗口打开期（响应头未写出）绝不生成保活字节——上游发来前导帧
// （message_start + ping，无内容证据）后长思考静默，网关窗口保持打开：此间只有
// 看门狗三定时器（hard + ttft 残留 + idle），无 keepalive 定时器；idle 到点窗口内
// 失败走既有决策，客户端收到的是网关错误，不含任何 ping 字节。若违例在前导期
// 启动补发，100s 的 gap 点会在响应头写出之前向客户端写字节（net/http 隐式 200）
// ——本测试的双断言（定时器数 + 零 ping 字节）都咬得住。
func TestKeepaliveNeverDuringPreamble(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(sseFrame("message_start", `{"message":{"id":"msg_pre"}}`))
		_, _ = w.Write([]byte("event: ping\ndata: {\"type\": \"ping\"}\n\n"))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done() // 前导帧后长思考静默——窗口保持打开
	}))
	t.Cleanup(func() { up.Close() })

	clk := testutil.NewFakeClock(time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC))
	ts := timeoutsProxy(t, up, nil, clk, nil, nil) // 默认组合：gap 100s < idle 150s

	done := make(chan struct{})
	var status int
	var body []byte
	go func() {
		defer close(done)
		status, body = windowPost(t, ts.URL)
	}()
	// 双同步点（a 段调试②复用）：看门狗已注册 + 上游已进入静默——否则推进会
	// 取消于拨号途中。挂起的应为 hard(30m) + ttft 残留(120s，首事件已转 idle 线)
	// + idle(150s) = 3 个——**无 keepalive 定时器**（若前导期违例启动则为 4）。
	spinUntil(t, func() bool { return calls.Load() == 1 }, "attempt 已在上游静默挂住")
	spinUntil(t, func() bool { return clk.PendingTimers() == 3 }, "窗口打开期仅看门狗三定时器")
	clk.Advance(150 * time.Second) // 越过 gap 点(100s)与 idle(150s)——正确实现下 100s 无产物
	<-done
	if status != http.StatusBadGateway {
		t.Fatalf("前导期 idle 耗尽（rc nil）应得网关 502, got %d", status)
	}
	if strings.Contains(string(body), "event: ping") {
		t.Fatal("窗口打开期不得生成保活字节（ADR-0004）")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("上游被调用 %d 次, want 1（rc nil 不重试）", got)
	}
}
