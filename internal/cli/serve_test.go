package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		"listen":         "127.0.0.1:8787",
		"upstream":       "https://api.anthropic.com",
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
