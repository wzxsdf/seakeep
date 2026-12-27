package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	_ "modernc.org/sqlite"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// serveSentinelBody 是录制验证的请求体：含哨兵字符串（T1.7 验收 1 同款手法）。
const serveSentinelBody = `{"model":"claude-sonnet-4-5","stream":true,"max_tokens":16,
"messages":[{"role":"user","content":"SENTINEL-PROMPT-紫槐-777 <with>&html</with>"}]}`

// sseServeFrame 构造一个 SSE 帧（与 gateway/core 测试同格式）。
func sseServeFrame(event, data string) []byte {
	return []byte("event: " + event + "\ndata: " + data + "\n\n")
}

// readServeRecordDir 读录制目录全部文件内容并拼接（断言目录非空）。
func readServeRecordDir(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读录制目录 %s: %v", dir, err)
	}
	if len(entries) == 0 {
		t.Fatal("录制目录为空：未产生录制文件")
	}
	var sb strings.Builder
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("读录制文件 %s: %v", e.Name(), err)
		}
		sb.Write(b)
	}
	return sb.String()
}

// TestServe_AssembleRejectsNonLoopback：非回环 listen 在装配期显式拒绝（不可协商项 5）。
// 只用 IP 字面量，不做 DNS（单元测试不联网）。
func TestServe_AssembleRejectsNonLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:8787", "192.168.1.5:8787", "example.com:8787"} {
		_, closer, err := assembleServe(ServeOptions{
			Listen: addr, Upstream: "http://127.0.0.1:1"})
		if err == nil {
			if closer != nil {
				_ = closer.Close()
			}
			t.Errorf("listen %s 应被拒绝（默认只听本机）", addr)
		}
	}
	for _, addr := range []string{"127.0.0.1:8787", "[::1]:8787", "localhost:8787"} {
		_, closer, err := assembleServe(ServeOptions{
			Listen: addr, Upstream: "http://127.0.0.1:1"})
		if err != nil {
			t.Errorf("回环地址 %s 不应被拒绝: %v", addr, err)
			continue
		}
		_ = closer.Close()
	}
}

// TestServe_E2EPassthroughBytes：装配的 handler 把请求/响应字节逐字透传（T1.4 口径）。
func TestServe_E2EPassthroughBytes(t *testing.T) {
	const reply = `{"ok":true,"answer":"透传"}`
	var gotBody []byte
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = b
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTeapot) // 状态码也要原样
		_, _ = w.Write([]byte(reply))
	}))
	defer up.Close()

	h, closer, err := assembleServe(ServeOptions{
		Listen: "127.0.0.1:8787", Upstream: up.URL})
	if err != nil {
		t.Fatalf("assembleServe: %v", err)
	}
	ts := httptest.NewServer(h)
	defer func() { _ = closer.Close(); ts.Close() }()

	resp, err := http.Post(ts.URL+"/v1/messages?beta=true", "application/json",
		strings.NewReader(serveSentinelBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusTeapot {
		t.Fatalf("status = %d, want 418（状态码原样）", resp.StatusCode)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != reply {
		t.Fatalf("响应体被改写: %q", got)
	}
	if string(gotBody) != serveSentinelBody {
		t.Fatalf("请求体被改写: %q", gotBody)
	}
}

// TestServe_RecordOffNoSentinel：content:off（默认）——哨兵不落盘、无 content 字段、
// 元数据（model/白名单头）在行。
func TestServe_RecordOffNoSentinel(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"reply":"SENTINEL-RESP-紫槐-888"}`))
	}))
	defer up.Close()
	dir := t.TempDir()

	h, closer, err := assembleServe(ServeOptions{
		Listen: "127.0.0.1:8787", Upstream: up.URL, RecordDir: dir})
	if err != nil {
		t.Fatalf("assembleServe: %v", err)
	}
	ts := httptest.NewServer(h)

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/messages?beta=true",
		strings.NewReader(serveSentinelBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Claude-Code-Session-Id", "sess_0123456789abcdef")
	req.Header.Set("Traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	ts.Close()
	if err := closer.Close(); err != nil {
		t.Fatalf("closer: %v", err)
	}

	raw := readServeRecordDir(t, dir)
	if strings.Contains(raw, "SENTINEL") {
		t.Fatalf("哨兵泄进录制文件（content:off 违约）:\n%s", raw)
	}
	for _, key := range []string{`"content"`, "request_body", "response_body"} {
		if strings.Contains(raw, key) {
			t.Fatalf("content:off 行里出现 %s 字段:\n%s", key, raw)
		}
	}
	for _, want := range []string{
		`"model":"claude-sonnet-4-5"`,
		`"session_id":"sess_0123456789abcdef"`,
		`"path":"/v1/messages"`,
		`"query":"beta=true"`,
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("元数据缺失 %s:\n%s", want, raw)
		}
	}
}

// TestServe_RecordContentOn_Stream：content:on——流式请求/响应体（utf8）落盘可还原。
func TestServe_RecordContentOn_Stream(t *testing.T) {
	frames := [][]byte{
		sseServeFrame("message_start", `{}`),
		[]byte("event: ping\ndata: {}\n\n"),
		sseServeFrame("content_block_delta", `{"delta":{"text":"你好 <with>&html</with>"}}`),
		sseServeFrame("message_stop", `{}`),
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for _, f := range frames {
			_, _ = w.Write(f)
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer up.Close()
	dir := t.TempDir()

	h, closer, err := assembleServe(ServeOptions{
		Listen: "127.0.0.1:8787", Upstream: up.URL, RecordDir: dir, RecordContent: true})
	if err != nil {
		t.Fatalf("assembleServe: %v", err)
	}
	ts := httptest.NewServer(h)

	resp, err := http.Post(ts.URL+"/v1/messages", "application/json",
		strings.NewReader(serveSentinelBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	ts.Close()
	if err := closer.Close(); err != nil {
		t.Fatalf("closer: %v", err)
	}

	raw := readServeRecordDir(t, dir)
	var line struct {
		Content struct {
			RequestBody      string `json:"request_body"`
			RequestEncoding  string `json:"request_encoding"`
			ResponseBody     string `json:"response_body"`
			ResponseEncoding string `json:"response_encoding"`
		} `json:"content"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &line); err != nil {
		t.Fatalf("读回录制行: %v\n%s", err, raw)
	}
	if line.Content.RequestEncoding != "utf8" || line.Content.RequestBody != serveSentinelBody {
		t.Fatalf("请求体未还原: %q (%s)", line.Content.RequestBody, line.Content.RequestEncoding)
	}
	if line.Content.ResponseEncoding != "utf8" || line.Content.ResponseBody != string(got) {
		t.Fatalf("响应体未还原: %q (%s), want %d 字节", line.Content.ResponseBody, line.Content.ResponseEncoding, len(got))
	}
	if !strings.Contains(raw, "<with>&html</with>") || strings.Contains(raw, `\u003c`) {
		t.Error("HTML 被转义（应 SetEscapeHTML(false) 语义贯穿）")
	}
}

// TestServe_RecordContentOn_BinaryBase64：非 UTF-8 响应体走 base64 编码、解码可还原。
func TestServe_RecordContentOn_BinaryBase64(t *testing.T) {
	blob := []byte{0x00, 0xFF, 0xFE, 'b', 'i', 'n', 0x00}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		_, _ = w.Write(blob)
	}))
	defer up.Close()
	dir := t.TempDir()

	h, closer, err := assembleServe(ServeOptions{
		Listen: "127.0.0.1:8787", Upstream: up.URL, RecordDir: dir, RecordContent: true})
	if err != nil {
		t.Fatalf("assembleServe: %v", err)
	}
	ts := httptest.NewServer(h)
	resp, err := http.Post(ts.URL+"/v1/messages", "application/json",
		strings.NewReader(serveSentinelBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	ts.Close()
	if err := closer.Close(); err != nil {
		t.Fatalf("closer: %v", err)
	}

	var line struct {
		Content struct {
			ResponseBody     string `json:"response_body"`
			ResponseEncoding string `json:"response_encoding"`
		} `json:"content"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(readServeRecordDir(t, dir))), &line); err != nil {
		t.Fatalf("读回录制行: %v", err)
	}
	if line.Content.ResponseEncoding != "base64" {
		t.Fatalf("encoding = %q, want base64", line.Content.ResponseEncoding)
	}
	dec, err := base64.StdEncoding.DecodeString(line.Content.ResponseBody)
	if err != nil || !bytes.Equal(dec, blob) {
		t.Fatalf("base64 还原失败: err=%v got=%d want=%d", err, len(dec), len(blob))
	}
}

// TestServe_CommandFlags：serve 子命令的 flag 与默认值（计划口径：默认回环 8787、
// 默认上游官方 API、录制默认关）。
func TestServe_CommandFlags(t *testing.T) {
	root := NewRoot()
	serve, _, err := root.Find([]string{"serve"})
	if err != nil {
		t.Fatalf("找不到 serve 子命令: %v", err)
	}
	for name, want := range map[string]string{
		"listen": "127.0.0.1:8787",
		// T3.5b：--upstream 变为可重复（StringArray）——默认值仍是官方 API，
		// pflag 的数组形态把它渲染成 "[...]"（§8.3 已披露的唯一既有测试改动）。
		"upstream":       "[https://api.anthropic.com]",
		"record-dir":     "",
		"record-content": "false",
	} {
		f := serve.Flags().Lookup(name)
		if f == nil {
			t.Errorf("缺 flag --%s", name)
			continue
		}
		if f.DefValue != want {
			t.Errorf("--%s 默认值 = %q, want %q", name, f.DefValue, want)
		}
	}
}

// TestServe_RecordDirAutoCreated：--record-dir 指向不存在的目录时装配层自动创建
// （人方 T1.8 runbook 首跑实测缺陷：record.New 按 T1.7 语义要求目录已可用，
// 但 serve 的 --record-dir 是用户意图——目录应当被建出来而不是报错）。
func TestServe_RecordDirAutoCreated(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()
	dir := filepath.Join(t.TempDir(), "nested", "records") // 两级都不存在

	h, closer, err := assembleServe(ServeOptions{
		Listen: "127.0.0.1:8787", Upstream: up.URL, RecordDir: dir})
	if err != nil {
		t.Fatalf("不存在的 record-dir 应被自动创建而非报错: %v", err)
	}
	if st, serr := os.Stat(dir); serr != nil || !st.IsDir() {
		t.Fatalf("装配后目录仍未创建: err=%v", serr)
	}
	ts := httptest.NewServer(h)
	resp, err := http.Post(ts.URL+"/v1/messages", "application/json",
		strings.NewReader(serveSentinelBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	ts.Close()
	if err := closer.Close(); err != nil {
		t.Fatalf("closer: %v", err)
	}
	if readServeRecordDir(t, dir) == "" {
		t.Fatal("录制文件为空")
	}
}

// TestServe_RunServeShutdownOnContextCancel：runServe 的优雅关闭语义（T1.7b）。
// 真实 Ctrl-C 是 Windows 控制台事件，进程外无法可靠注入（Git Bash kill -INT 实测
// 无效）——本测试用「预取消的 context」走同一分支（ctx.Done → Shutdown → closer），
// 确定性且跨平台；信号键击的端到端验证归 T1.8 真实终端手动执行。
func TestServe_RunServeShutdownOnContextCancel(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()
	dir := t.TempDir()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 预取消：runServe 装配后立刻走优雅关闭分支
	out := &bytes.Buffer{}
	if err := runServe(ctx, out, ServeOptions{
		Listen:   "127.0.0.1:0", // 端口 0：由内核分配，不依赖固定端口
		Upstream: up.URL, RecordDir: dir,
	}); err != nil {
		t.Fatalf("runServe（预取消 ctx）应干净返回: %v", err)
	}
	// 录制文件创建于 record.New（装配成功即存在）；本断言证明装配链路走通 +
	// runServe 干净返回（关闭分支未卡死）。closer.Close 由 defer 保证执行，
	// 其错误刻意不上抛（审查 nit-1：此处并不直接证明 Close 已成功）。
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("录制文件未创建（closer 未执行或装配失败）: err=%v entries=%d", err, len(entries))
	}
	if !strings.Contains(out.String(), "listening on") {
		t.Fatalf("缺少监听提示行: %q", out.String())
	}
}

// ---- T2.1：遥测接线（/metrics、总线、日志）----

// serveStreamUpstream 起一个发完整 SSE 流（message_start → delta → message_stop）的上游。
func serveStreamUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	frames := [][]byte{
		sseServeFrame("message_start", `{"message":{"id":"msg_t21"}}`),
		sseServeFrame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"hi"}}`),
		sseServeFrame("message_stop", `{}`),
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for _, f := range frames {
			_, _ = w.Write(f)
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// fetchMetrics GET /metrics 并用官方 TextParser 全量解析（验收 2 在装配层的落点）。
func fetchMetrics(t *testing.T, tsURL string) map[string]*dto.MetricFamily {
	t.Helper()
	resp, err := http.Get(tsURL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/metrics 状态码 = %d", resp.StatusCode)
	}
	p := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := p.TextToMetricFamilies(resp.Body)
	if err != nil {
		t.Fatalf("TextParser 解析失败（验收 2）: %v", err)
	}
	return fams
}

// serveWaitUntil 轮询 cond 直至成立或截止（手册 §6.3：轮询 + 截止时间，禁 sleep 断言）。
func serveWaitUntil(cond func() bool) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return cond()
}

// TestServe_MetricsEndpoint：真实流式请求经装配的 serve 后，/metrics 出现
// requests_total{code="200",stream="true"}=1、attempts=1、tokens_total{input_est}>0、
// ttft 直方图 count=1（上游有响应体）。
func TestServe_MetricsEndpoint(t *testing.T) {
	up := serveStreamUpstream(t)
	h, closer, err := assembleServe(ServeOptions{
		Listen: "127.0.0.1:8787", Upstream: up.URL})
	if err != nil {
		t.Fatalf("assembleServe: %v", err)
	}
	ts := httptest.NewServer(h)
	defer func() { ts.Close(); _ = closer.Close() }()

	resp, err := http.Post(ts.URL+"/v1/messages", "application/json",
		strings.NewReader(serveSentinelBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if !serveWaitUntil(func() bool {
		fams := fetchMetrics(t, ts.URL)
		f, ok := fams["seakeep_requests_total"]
		return ok && len(f.Metric) == 1
	}) {
		t.Fatal("请求收尾后 requests_total 未出现（事件未进总线？）")
	}

	fams := fetchMetrics(t, ts.URL)
	req := fams["seakeep_requests_total"]
	var code, stream string
	for _, l := range req.Metric[0].Label {
		switch l.GetName() {
		case "code":
			code = l.GetValue()
		case "stream":
			stream = l.GetValue()
		}
	}
	if code != "200" || stream != "true" {
		t.Fatalf("requests_total 标签 code=%q stream=%q，期望 200/true", code, stream)
	}
	if got := req.Metric[0].Counter.GetValue(); got != 1 {
		t.Fatalf("requests_total = %v, want 1", got)
	}
	if got := fams["seakeep_attempts"].Metric[0].Counter.GetValue(); got != 1 {
		t.Fatalf("attempts = %v, want 1", got)
	}
	tokSum := 0.0
	for _, mm := range fams["seakeep_tokens_total"].Metric {
		tokSum += mm.Counter.GetValue()
	}
	if tokSum <= 0 {
		t.Fatalf("tokens_total(input_est) = %v，应为正（ParseRequest 估算）", tokSum)
	}
	if c := fams["seakeep_ttft_ms"].Metric[0].Histogram.GetSampleCount(); c != 1 {
		t.Fatalf("ttft count = %d, want 1（上游有响应体）", c)
	}
}

// TestServe_MetricsNotForwardedToUpstream：/metrics 由网关本地应答，不透传上游
// （上游收不到该路径的任何请求——Anthropic API 无此路径，占用无冲突）。
func TestServe_MetricsNotForwardedToUpstream(t *testing.T) {
	var upstreamSawMetrics bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			upstreamSawMetrics = true
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()
	h, closer, err := assembleServe(ServeOptions{Listen: "127.0.0.1:8787", Upstream: up.URL})
	if err != nil {
		t.Fatalf("assembleServe: %v", err)
	}
	ts := httptest.NewServer(h)
	defer func() { ts.Close(); _ = closer.Close() }()

	resp, err := http.Get(ts.URL + "/metrics") // 本地应答
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close() // 响应体必须关闭：不关则 persistConn 泄漏（goleak 实测）
	if upstreamSawMetrics {
		t.Fatal("/metrics 被透传到了上游（应网关本地截留）")
	}
}

// TestServe_BlockedConsumerDoesNotStallRequests：验收 1 的装配层落地——注入一个
// 永久阻塞的总线订阅者，5 个请求必须照常完成（请求路径只碰 Publish，永不阻塞）。
// 阻塞比「1 秒」更强：gate 在断言完成前永不放行。
func TestServe_BlockedConsumerDoesNotStallRequests(t *testing.T) {
	up := serveStreamUpstream(t)
	gate := make(chan struct{})
	var seen atomic.Int64
	h, closer, err := assembleServe(ServeOptions{Listen: "127.0.0.1:8787", Upstream: up.URL},
		func(telemetry.Event) {
			seen.Add(1)
			<-gate
		})
	if err != nil {
		t.Fatalf("assembleServe: %v", err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()

	const n = 5
	start := time.Now()
	for i := 0; i < n; i++ {
		resp, err := http.Post(ts.URL+"/v1/messages", "application/json",
			strings.NewReader(serveSentinelBody))
		if err != nil {
			t.Fatalf("Post #%d: %v", i, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("Post #%d status = %d, want 200", i, resp.StatusCode)
		}
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("%d 个请求总耗时 %v——阻塞订阅者影响了请求路径（验收 1 失败）", n, elapsed)
	}
	close(gate) // 放行，让订阅者排空再关总线（goleak 干净）
	if !serveWaitUntil(func() bool { return seen.Load() >= n }) {
		t.Fatalf("放行后订阅者应见到 >=%d 个事件，实际 %d", n, seen.Load())
	}
	_ = closer.Close()
}

// TestServe_RequestDoneLogLine：每请求一行 slog JSON（stderr 注入到 buffer 断言），
// 请求 ID 与关键元数据在行内。
func TestServe_RequestDoneLogLine(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()
	buf := &bytes.Buffer{}
	h, closer, err := assembleServe(ServeOptions{
		Listen: "127.0.0.1:8787", Upstream: up.URL, LogLevel: "info", LogOut: buf})
	if err != nil {
		t.Fatalf("assembleServe: %v", err)
	}
	ts := httptest.NewServer(h)
	resp, err := http.Post(ts.URL+"/v1/messages?beta=true", "application/json",
		strings.NewReader(serveSentinelBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	ts.Close()
	if err := closer.Close(); err != nil {
		t.Fatalf("closer: %v", err)
	}

	line := strings.TrimSpace(buf.String())
	if line == "" {
		t.Fatal("没有日志输出")
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatalf("日志不是合法 JSON: %v\n%s", err, line)
	}
	if rec["msg"] != "request_done" {
		t.Fatalf("msg = %v, want request_done", rec["msg"])
	}
	for _, key := range []string{"req_id", "method", "path", "status", "duration_ms", "ttft_ms", "model"} {
		if _, ok := rec[key]; !ok {
			t.Errorf("日志缺字段 %q: %v", key, rec)
		}
	}
}

// TestServe_LogLevelFlagAndValidation：--log-level flag 存在且默认 info；
// 非法级别装配期显式失败。
func TestServe_LogLevelFlagAndValidation(t *testing.T) {
	root := NewRoot()
	serve, _, err := root.Find([]string{"serve"})
	if err != nil {
		t.Fatalf("找不到 serve 子命令: %v", err)
	}
	f := serve.Flags().Lookup("log-level")
	if f == nil {
		t.Fatal("缺 flag --log-level")
	}
	if f.DefValue != "info" {
		t.Fatalf("--log-level 默认 = %q, want info", f.DefValue)
	}
	if _, _, err := assembleServe(ServeOptions{
		Listen: "127.0.0.1:8787", Upstream: "http://127.0.0.1:1", LogLevel: "loud"}); err == nil {
		t.Fatal("非法 log-level 应装配期报错")
	}
}

// ---- T2.2：--data-dir 存储接线 ----

// TestServe_DataDirWritesRows：装配 --data-dir 后真实请求落库（requests 一行），
// 关闭后数据仍在（Close 排空）。
func TestServe_DataDirWritesRows(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()
	dir := t.TempDir()

	h, closer, err := assembleServe(ServeOptions{
		Listen: "127.0.0.1:8787", Upstream: up.URL, DataDir: dir})
	if err != nil {
		t.Fatalf("assembleServe: %v", err)
	}
	ts := httptest.NewServer(h)
	resp, err := http.Post(ts.URL+"/v1/messages?beta=true", "application/json",
		strings.NewReader(serveSentinelBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	ts.Close()
	if err := closer.Close(); err != nil {
		t.Fatalf("closer: %v", err)
	}

	db, err := sql.Open("sqlite", filepath.Join(dir, "seakeep.db")+"?_pragma=query_only(1)")
	if err != nil {
		t.Fatalf("开库: %v", err)
	}
	defer func() { _ = db.Close() }()
	var n, status int64
	var model string
	if !serveWaitUntil(func() bool {
		return db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(status),0), COALESCE(MAX(model),'') FROM requests`).Scan(&n, &status, &model) == nil && n == 1
	}) {
		t.Fatalf("data-dir 未落请求行：n=%d", n)
	}
	if status != 200 || model != "claude-sonnet-4-5" {
		t.Fatalf("落库字段不符: status=%d model=%q", status, model)
	}
	// 哨兵正文不得入库（ADR-0009：默认只存元数据）
	var raw strings.Builder
	rows, err := db.Query(`SELECT * FROM requests`)
	if err != nil {
		t.Fatalf("SELECT: %v", err)
	}
	cols, _ := rows.Columns()
	vals := make([]any, len(cols))
	for i := range vals {
		vals[i] = new(any)
	}
	for rows.Next() {
		if err := rows.Scan(vals...); err != nil {
			t.Fatalf("Scan: %v", err)
		}
		for i, v := range vals {
			raw.WriteString(cols[i])
			raw.WriteString("=")
			fmt.Fprintf(&raw, "%v", *(v.(*any)))
			raw.WriteString("\n")
		}
	}
	_ = rows.Close()
	if strings.Contains(raw.String(), "SENTINEL") {
		t.Fatalf("哨兵正文泄进库（ADR-0009 违约）:\n%s", raw.String())
	}
}

// TestServe_DataDirFlag：--data-dir flag 存在且默认空（不落库）。
func TestServe_DataDirFlag(t *testing.T) {
	root := NewRoot()
	serve, _, err := root.Find([]string{"serve"})
	if err != nil {
		t.Fatalf("找不到 serve 子命令: %v", err)
	}
	f := serve.Flags().Lookup("data-dir")
	if f == nil {
		t.Fatal("缺 flag --data-dir")
	}
	if f.DefValue != "" {
		t.Fatalf("--data-dir 默认 = %q, want 空（默认不落库）", f.DefValue)
	}
}
