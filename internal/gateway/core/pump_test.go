package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/sse"
)

// sseFrame 构造一个 SSE 帧（\n\n 分帧）。
func sseFrame(event, data string) []byte {
	return []byte("event: " + event + "\ndata: " + data + "\n\n")
}

// newEventStreamUpstream 起一个按 frames 顺序吐 SSE 帧的上游：帧间隔 gap，
// 记录每帧发出时刻（写前取时），handler 退出时关闭 done。
func newEventStreamUpstream(t *testing.T, frames [][]byte, gap time.Duration) (*httptest.Server, func() []time.Time, <-chan struct{}) {
	t.Helper()
	var mu sync.Mutex
	var times []time.Time
	done := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 带真实长度的 Content-Length：流式路径必须剥掉（§6.1 dropCL，审查 minor-3
		// 的回归陷阱——若代理漏剥，readAllViaProxy 的断言会抓到）
		total := 0
		for _, f := range frames {
			total += len(f)
		}
		w.Header().Set("Content-Length", strconv.Itoa(total))
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		for i, f := range frames {
			mu.Lock()
			times = append(times, time.Now())
			mu.Unlock()
			if _, err := w.Write(f); err != nil {
				break
			}
			if fl != nil {
				fl.Flush()
			}
			if gap > 0 && i < len(frames)-1 {
				time.Sleep(gap)
			}
		}
		close(done)
	}))
	t.Cleanup(ts.Close)
	return ts, func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Time(nil), times...)
	}, done
}

// startPumpProxy 起挂在 Proxy 上的测试代理，收集泵收尾结果与解析出的事件。
func startPumpProxy(t *testing.T, upstream *url.URL) (*httptest.Server, *Proxy, func() []PumpResult, func() []sse.Event) {
	t.Helper()
	p := NewProxy(upstream)
	var mu sync.Mutex
	var results []PumpResult
	var events []sse.Event
	p.OnPumpDone = func(r PumpResult) {
		mu.Lock()
		results = append(results, r)
		mu.Unlock()
	}
	p.OnStreamEvent = func(ev sse.Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}
	ts := httptest.NewServer(p)
	t.Cleanup(func() {
		p.Client.CloseIdleConnections()
		ts.Close()
	})
	return ts, p, func() []PumpResult {
			mu.Lock()
			defer mu.Unlock()
			return append([]PumpResult(nil), results...)
		}, func() []sse.Event {
			mu.Lock()
			defer mu.Unlock()
			return append([]sse.Event(nil), events...)
		}
}

// readAllViaProxy 经代理发一个标准 POST 并读到 EOF，返回收到的全部字节。
func readAllViaProxy(t *testing.T, target string) []byte {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(target+"/v1/messages?beta=true", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post %s: %v", target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	// minor-3 回归：SSE 响应不得携带 Content-Length（§6.1 流式无定长，代理必须剥掉；
	// 上游 newEventStreamUpstream 特意带了真实 CL）
	if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, "text/event-stream") {
		if cl := resp.Header.Get("Content-Length"); cl != "" {
			t.Errorf("流式响应带 Content-Length %q（dropCL 未生效）", cl)
		}
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读响应流: %v", err)
	}
	return body
}

// readFrameArrivals 逐帧读 SSE 流，返回每帧（空行）到达时刻。
func readFrameArrivals(t *testing.T, target string, n int) []time.Time {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(target+"/v1/messages?beta=true", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	br := bufio.NewReader(resp.Body)
	var ats []time.Time
	for len(ats) < n {
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("读第 %d 帧时失败: %v", len(ats), err)
		}
		if len(bytes.TrimSpace(line)) == 0 { // 空行 = 帧尾：此刻记「到达」
			ats = append(ats, time.Now())
		}
	}
	return ats
}

// waitForPumpResults 轮询等待泵收尾结果达到 n 个（轮询+截止时间，不 sleep 断言）。
func waitForPumpResults(t *testing.T, get func() []PumpResult, n int, timeout time.Duration) []PumpResult {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rs := get()
		if len(rs) >= n {
			return rs
		}
		if time.Now().After(deadline) {
			t.Fatalf("泵收尾结果 %d/%d 未在 %v 内上报", len(rs), n, timeout)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestPump_ForwardsEachEventImmediately 是验收 1：上游每 50 ms 产出一帧，
// 客户端必须在每帧产出后 5 ms 内收到——证明代理不攒批、不缓冲（C2）。
func TestPump_ForwardsEachEventImmediately(t *testing.T) {
	const n = 6
	frames := make([][]byte, n)
	for i := range frames {
		frames[i] = sseFrame(fmt.Sprintf("ev_%d", i), fmt.Sprintf("chunk-%d", i))
	}
	up, produced, done := newEventStreamUpstream(t, frames, 50*time.Millisecond)
	proxyTS, _, _, _ := startPumpProxy(t, mustURL(t, up.URL))

	arrived := readFrameArrivals(t, proxyTS.URL, n)
	<-done
	producedAt := produced()

	if len(arrived) != n || len(producedAt) != n {
		t.Fatalf("帧计数不符: 客户端 %d / 上游 %d, want %d", len(arrived), len(producedAt), n)
	}
	for i := 0; i < n; i++ {
		if lag := arrived[i].Sub(producedAt[i]); lag > 5*time.Millisecond {
			t.Fatalf("帧 %d 到达滞后 %v（> 5 ms，疑似缓冲，C2）", i, lag)
		}
	}
}

// TestPump_PingVerbatim 是验收 2（C4）：ping 帧原样到达；整条流逐字节零改写。
func TestPump_PingVerbatim(t *testing.T) {
	ping := []byte("event: ping\ndata: {\"type\":\"ping\"}\n\n")
	frames := [][]byte{
		sseFrame("message_start", "{}"),
		ping,
		sseFrame("content_block_start", "{\"index\":0,\"type\":\"text\"}"),
		ping,
		sseFrame("content_block_delta", "{\"index\":0}"),
		sseFrame("content_block_stop", "{\"index\":0}"),
		sseFrame("message_delta", "{}"),
		sseFrame("message_stop", "{}"),
	}
	up, _, done := newEventStreamUpstream(t, frames, 0)
	proxyTS, _, _, getE := startPumpProxy(t, mustURL(t, up.URL))

	got := readAllViaProxy(t, proxyTS.URL)
	<-done

	if want := bytes.Join(frames, nil); !bytes.Equal(got, want) {
		t.Fatalf("客户端流被改写：客户端 %d 字节 / 上游产出 %d 字节（C2/C4 零改写）", len(got), len(want))
	}
	pings := 0
	for _, ev := range getE() {
		if ev.Type == "ping" {
			pings++
		}
	}
	if pings != 2 {
		t.Fatalf("解析出 %d 个 ping 事件, want 2（ping 不得过滤）", pings)
	}
}

// TestPump_ClientAbortClosesUpstream 是验收 3：客户端中途断开 → 上游连接快速关闭，
// 不留悬挂的泵 goroutine（goleak 由 TestMain 兜底）。
func TestPump_ClientAbortClosesUpstream(t *testing.T) {
	upstreamDone := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		for {
			if _, err := w.Write(sseFrame("tick", "x")); err != nil {
				break
			}
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(10 * time.Millisecond)
		}
		close(upstreamDone)
	}))
	defer up.Close()
	proxyTS, _, getR, _ := startPumpProxy(t, mustURL(t, up.URL))

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(proxyTS.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	br := bufio.NewReader(resp.Body)
	for i := 0; i < 3; i++ { // 读完第一帧（3 行）
		if _, err := br.ReadBytes('\n'); err != nil {
			t.Fatalf("读首帧: %v", err)
		}
	}
	_ = resp.Body.Close() // 客户端断开

	// 验收 3 的「1 秒内」：给 2 s 截止（含调度余量），超时即失败。
	select {
	case <-upstreamDone:
	case <-time.After(2 * time.Second):
		t.Fatal("客户端断开 2 s 后上游仍未关闭（验收 3：1 s 内）")
	}
	rs := waitForPumpResults(t, getR, 1, 2*time.Second)
	if rs[0].Err == nil {
		t.Fatal("客户端断开必须以错误收尾（写入失败），而非静默成功")
	}
}

// TestPump_UpstreamTruncationNoFabrication 是验收 4：上游中途断开 → 客户端收到
// 精确前缀 + 干净 EOF，绝不伪造 message_stop 或任何事件；结果标记 Truncated。
func TestPump_UpstreamTruncationNoFabrication(t *testing.T) {
	frames := [][]byte{
		sseFrame("message_start", "{}"),
		sseFrame("content_block_start", "{\"index\":0,\"type\":\"text\"}"),
	} // 没有 message_stop：截断形态
	up, _, _ := newEventStreamUpstream(t, frames, 0)
	proxyTS, _, getR, getE := startPumpProxy(t, mustURL(t, up.URL))

	got := readAllViaProxy(t, proxyTS.URL)
	want := bytes.Join(frames, nil)
	if !bytes.Equal(got, want) {
		t.Fatalf("截断流被追加/改写：客户端 %d 字节 / 上游产出 %d 字节（绝不伪造事件）", len(got), len(want))
	}
	rs := waitForPumpResults(t, getR, 1, 2*time.Second)
	if !rs[0].Truncated {
		t.Fatal("EOF 未见 message_stop 必须标记 Truncated")
	}
	if rs[0].Events != 2 || rs[0].Err != nil {
		t.Fatalf("泵结果不符: %+v", rs[0])
	}
	evs := getE()
	if len(evs) != 2 || evs[0].Type != "message_start" || evs[1].Type != "content_block_start" {
		t.Fatalf("解析事件不符: %v", evs)
	}
}

// TestPump_ParityWithReverseProxy 是验收 5（对拍，ADR-0002）：同一请求分别经本代理
// 与 httputil.ReverseProxy，上游收到的请求体与客户端收到的响应流逐字节一致。
// 头集合不在对拍范围：两条代理有各自的授权注入（X-Forwarded-For / Accept-Encoding）。
func TestPump_ParityWithReverseProxy(t *testing.T) {
	frames := [][]byte{
		sseFrame("message_start", "{}"),
		[]byte("event: ping\ndata: {}\n\n"),
		sseFrame("content_block_start", "{\"index\":0,\"type\":\"text\"}"),
		sseFrame("content_block_delta", "{\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"对拍\"}}"),
		sseFrame("content_block_stop", "{\"index\":0}"),
		sseFrame("message_delta", "{}"),
		sseFrame("message_stop", "{}"),
	}
	var mu sync.Mutex
	var bodies [][]byte
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		for _, f := range frames {
			_, _ = w.Write(f)
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	t.Cleanup(up.Close)

	via := func(h http.Handler, cleanup func()) []byte {
		ts := httptest.NewServer(h)
		t.Cleanup(func() { cleanup(); ts.Close() })
		return readAllViaProxy(t, ts.URL)
	}

	ours := via(NewProxy(mustURL(t, up.URL)), func() {})

	tr := &http.Transport{DisableCompression: true}
	target := mustURL(t, up.URL) // 只在测试 goroutine 解析一次；Rewrite 跑在代理 goroutine
	rev := &httputil.ReverseProxy{
		// Rewrite（Director 已弃用，staticcheck SA1019）：只换目标，其余保持
		// ReverseProxy 的默认行为，这正是对拍基准的本意。
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = target.Host
		},
		FlushInterval: -1, // 立即 Flush，排除其缓冲对时序/分块的影响
		Transport:     tr,
	}
	theirs := via(rev, tr.CloseIdleConnections)

	if want := bytes.Join(frames, nil); !bytes.Equal(ours, want) || !bytes.Equal(theirs, want) {
		t.Fatalf("客户端侧不一致: 本代理 %d 字节 / ReverseProxy %d 字节 / 上游产出 %d 字节",
			len(ours), len(theirs), len(want))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 || !bytes.Equal(bodies[0], bodies[1]) {
		t.Fatalf("上游侧请求体不一致: %d 次, 首次 %d 字节", len(bodies), len(matrixBody))
	}
	if !bytes.Equal(bodies[0], []byte(matrixBody)) {
		t.Fatalf("上游侧请求体被改写: %d 字节, want %d 字节", len(bodies[0]), len(matrixBody))
	}
}

// TestPump_NonStreamBuffered：非流式响应限长缓冲后转发——头/体逐字保留；
// 超过缓冲上限 → 502 + Anthropic 形状 + x-should-retry: false（口径见任务包）。
func TestPump_NonStreamBuffered(t *testing.T) {
	const payload = `{"ok":true,"n":123,"text":"缓冲透传"}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream-Custom", "keep-me")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(up.Close)
	proxyTS, _, getR, _ := startPumpProxy(t, mustURL(t, up.URL))

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(proxyTS.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	for key, want := range map[string]string{
		"Content-Type":      "application/json",
		"X-Upstream-Custom": "keep-me",
	} {
		if got := resp.Header.Get(key); got != want {
			t.Errorf("头 %s = %q, want %q（非流式同样原样透传）", key, got, want)
		}
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != payload {
		t.Fatalf("响应体被改写: %q", body)
	}
	if rs := getR(); len(rs) != 0 {
		t.Fatalf("非流式不应走泵: %v", rs)
	}

	// 超缓冲上限：502 + Anthropic 形状（头未发出阶段，可以安全报错）。
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bytes.Repeat([]byte("x"), 100))
	}))
	t.Cleanup(up2.Close)
	proxyTS2, p2, _, _ := startPumpProxy(t, mustURL(t, up2.URL))
	p2.NonStreamLimit = 64

	resp2, err := client.Post(proxyTS2.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	if resp2.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp2.StatusCode)
	}
	if v := resp2.Header.Get("X-Should-Retry"); v != "false" {
		t.Fatalf("X-Should-Retry = %q, want false（上游异常非瞬时态）", v)
	}
	b2, _ := io.ReadAll(resp2.Body)
	var shape struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b2, &shape); err != nil || shape.Type != "error" || shape.Error.Type != "api_error" {
		t.Fatalf("错误体不是 Anthropic 形状: (%v, %q)", err, b2)
	}
}

// TestPump_ResponseHeaderTimeout 是 issue #11 的行为面：慢响应头的上游在
// ResponseHeaderTimeout 内被掐断 → 502 + 可重试语义（Transport 对非流式同样生效，
// 本用例用非流式响应验证覆盖面）。
func TestPump_ResponseHeaderTimeout(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1500 * time.Millisecond) // 远超注入的响应头超时
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(up.Close)
	proxyTS, p := startProxy(t, mustURL(t, up.URL))
	p.Client = newClient(NewTransport(TransportConfig{ResponseHeaderTimeout: 80 * time.Millisecond}))

	start := time.Now()
	resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json", strings.NewReader(matrixBody))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	if v := resp.Header.Get("X-Should-Retry"); v != "true" {
		t.Fatalf("X-Should-Retry = %q, want true（响应头超时属 Transient，§6.4）", v)
	}
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "api_error") {
		t.Fatalf("错误体缺 api_error: %q", b)
	}
	if elapsed > time.Second {
		t.Fatalf("响应头超时未生效：耗时 %v（issue #11，注入 80 ms）", elapsed)
	}
}

// synthWriter 是平台无关的合成 ResponseWriter：Write 可阻塞到写截止，用于直测
// pumpStream 的写超时语义——不依赖真实 TCP 缓冲的大小（审查 critical-1：
// Linux 回环自动调优能把 1 MiB 全吞下，旧测试在 ubuntu 必然失真）。
type synthWriter struct {
	header    http.Header
	status    int
	deadline  time.Time // 最近一次 SetWriteDeadline 的值（含清零）
	deadlineN int       // SetWriteDeadline 调用次数
	blocking  bool      // Write 是否模拟「客户端停止读取」
	release   chan struct{}
	flushErr  error // FlushError 返回值
}

func (s *synthWriter) Header() http.Header  { return s.header }
func (s *synthWriter) WriteHeader(code int) { s.status = code }
func (s *synthWriter) Write(p []byte) (int, error) {
	if s.blocking {
		// 模拟卡死的客户端：等到写截止（超一点点余量）才返回错误——
		// 与真 socket 上 Write 越过 deadline 的行为同形
		if d := time.Until(s.deadline); d > 0 {
			select {
			case <-s.release:
			case <-time.After(d + 5*time.Millisecond):
			}
		}
		return 0, errors.New("synthetic: write deadline exceeded")
	}
	return len(p), nil
}
func (s *synthWriter) SetWriteDeadline(t time.Time) error {
	s.deadline, s.deadlineN = t, s.deadlineN+1
	return nil
}
func (s *synthWriter) Flush()            {}
func (s *synthWriter) FlushError() error { return s.flushErr }

// TestPump_WriteTimeoutFires：写截止必须在「写+冲」窗口内触发并上报（critical-1 的
// 平台无关回归——旧版靠灌满 TCP 缓冲，Linux 上永不触发）。
func TestPump_WriteTimeoutFires(t *testing.T) {
	w := &synthWriter{header: http.Header{}, release: make(chan struct{}), blocking: true}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("x"), 4096))),
	}
	res := pumpStream(context.Background(), w, resp, 50*time.Millisecond, nil)
	if res.Err == nil {
		t.Fatal("写卡死必须在写截止处失败（critical-1）")
	}
	if w.deadlineN == 0 {
		t.Fatal("SetWriteDeadline 从未被调用")
	}
}

// TestPump_WriteDeadlineDoesNotCoverReadGaps 是 major-1a 的回归：写截止只覆盖
// 「写+冲」，上游帧间隔（Read 阻塞段）不计入——帧间隔 > 写超时的健康流必须完整送达
// （长 thinking 间隙靠 ping 保活的正是这种形态）。旧实现会在第 2 帧误杀。
func TestPump_WriteDeadlineDoesNotCoverReadGaps(t *testing.T) {
	frames := [][]byte{
		sseFrame("message_start", "{}"),
		sseFrame("ping", "{}"),
		sseFrame("message_stop", "{}"),
	}
	up, _, done := newEventStreamUpstream(t, frames, 150*time.Millisecond) // 间隔 ≫ 50ms 写超时
	proxyTS, p, getR, _ := startPumpProxy(t, mustURL(t, up.URL))
	p.WriteTimeout = 50 * time.Millisecond

	got := readAllViaProxy(t, proxyTS.URL)
	<-done
	if want := bytes.Join(frames, nil); !bytes.Equal(got, want) {
		t.Fatalf("健康流被写超时误杀：客户端 %d 字节 / 上游产出 %d 字节（major-1a）", len(got), len(want))
	}
	rs := waitForPumpResults(t, getR, 1, 2*time.Second)
	if rs[0].Err != nil || rs[0].Truncated {
		t.Fatalf("健康流必须干净收尾: %+v", rs[0])
	}
}

// TestPump_FlushErrorSurfaces 是 major-1b 的回归：net/http 的 response.Flush
// 丢弃错误（Go 源码 Flush() { FlushError() }），泵必须用 FlushError 取真实写错误，
// 否则写超时/断连会被误记成干净截断。
func TestPump_FlushErrorSurfaces(t *testing.T) {
	w := &synthWriter{
		header:   http.Header{},
		release:  make(chan struct{}),
		flushErr: errors.New("synthetic: client gone"),
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(bytes.NewReader(sseFrame("message_start", "{}"))),
	}
	res := pumpStream(context.Background(), w, resp, time.Second, nil)
	if res.Err == nil {
		t.Fatal("FlushError 的真实写错误必须进 PumpResult.Err（major-1b）")
	}
}
