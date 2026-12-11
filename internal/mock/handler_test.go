package mock

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// newTestServer 起 httptest（回环随机端口，符合「不依赖固定端口」）。
func newTestServer(t *testing.T, yamlText string) (*httptest.Server, *Server) {
	t.Helper()
	s, err := LoadScript(writeScript(t, yamlText))
	if err != nil {
		t.Fatalf("LoadScript：%v", err)
	}
	srv, err := New(s)
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close() // httptest.Server.Close 无返回值（阻塞至请求排空）
		_ = srv.Close()
	})
	return ts, srv
}

const routesScript = `
seed: 7
routes:
  - match: {model: claude-stream}
    respond:
      kind: stream
      text: {chunks: 2, chunk_chars: 5}
      ping_every: 1
  - match: {path: /v1/messages/count_tokens}
    respond: {kind: count_tokens, input_tokens: 55}
  - match: {model: claude-429}
    respond:
      kind: error
      status: 429
      headers: {retry-after: "2", anthropic-ratelimit-unified-5h-remaining-tokens: "0"}
      error: {type: rate_limit_error, message: "Number of requests too high."}
default:
  kind: message
  text: {chunks: 1, chunk_chars: 4}
`

func post(t *testing.T, ts *httptest.Server, path, body string, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	return resp
}

// TestHandler_Routes 按模型/路径路由：流式、非流式、count_tokens、未匹配 default、
// 非 POST 404。
func TestHandler_Routes(t *testing.T) {
	ts, _ := newTestServer(t, routesScript)

	resp := post(t, ts, "/v1/messages", `{"model":"claude-stream","max_tokens":1}`, nil)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("流式路由不符：%d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("读流失败：%v", err)
	}
	if !strings.HasPrefix(buf.String(), "event: message_start") {
		t.Fatalf("流应以 message_start 开头：%q", buf.String()[:40])
	}

	resp2 := post(t, ts, "/v1/messages", `{"model":"other","max_tokens":1}`, nil)
	defer func() { _ = resp2.Body.Close() }()
	if resp2.StatusCode != 200 || !strings.HasPrefix(resp2.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("default 路由应为 JSON：%d %s", resp2.StatusCode, resp2.Header.Get("Content-Type"))
	}

	resp3 := post(t, ts, "/v1/messages/count_tokens", `{"model":"m"}`, nil)
	defer func() { _ = resp3.Body.Close() }()
	var ct struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := json.NewDecoder(resp3.Body).Decode(&ct); err != nil {
		t.Fatalf("count_tokens 解析失败：%v", err)
	}
	if ct.InputTokens != 55 {
		t.Fatalf("count_tokens=%d，want 55", ct.InputTokens)
	}

	resp4, err := ts.Client().Get(ts.URL + "/v1/messages")
	if err != nil {
		t.Fatalf("GET 失败：%v", err)
	}
	defer func() { _ = resp4.Body.Close() }()
	if resp4.StatusCode != http.StatusNotFound {
		t.Fatalf("非 POST 应 404：%d", resp4.StatusCode)
	}
}

// TestHandler_ErrorRoute 错误路由：状态码、附加头（retry-after 与 unified 额度头）、体。
func TestHandler_ErrorRoute(t *testing.T) {
	ts, _ := newTestServer(t, routesScript)
	resp := post(t, ts, "/v1/messages", `{"model":"claude-429","max_tokens":1}`, nil)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 429 {
		t.Fatalf("status=%d，want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") != "2" ||
		resp.Header.Get("Anthropic-Ratelimit-Unified-5h-Remaining-Tokens") != "0" {
		t.Fatalf("错误路由附加头不符：%v", resp.Header)
	}
	var v struct {
		Error struct{ Type string } `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatalf("错误体解析失败：%v", err)
	}
	if v.Error.Type != "rate_limit_error" {
		t.Fatalf("error.type=%q", v.Error.Type)
	}
}

// TestHandler_RecordsAndRedacts 录制落 JSONL 且敏感头不落盘（验收 3 相关）。
func TestHandler_RecordsAndRedacts(t *testing.T) {
	out := filepath.Join(t.TempDir(), "rec.jsonl")
	script := strings.Replace(routesScript, `seed: 7`, `seed: 7
record:
  out: `+strconvQuote(out), 1)
	ts, srv := newTestServer(t, script)
	post(t, ts, "/v1/messages", `{"model":"claude-stream","max_tokens":1}`,
		map[string]string{"X-Api-Key": "sk-ant-secret-123", "Authorization": "Bearer tok", "User-Agent": "test-agent"})
	post(t, ts, "/v1/messages", `{"model":"other"}`, nil)
	_ = srv.Close()

	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("录制文件未产生：%v", err)
	}
	lower := strings.ToLower(string(raw))
	if strings.Contains(lower, "sk-ant") || strings.Contains(lower, "authorization") || strings.Contains(lower, "x-api-key") {
		t.Fatalf("录制泄漏敏感头：%s", raw)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("应录得 2 行，got %d", len(lines))
	}
	var rec struct {
		Method  string            `json:"method"`
		Path    string            `json:"path"`
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("首行不是合法 JSON：%v", err)
	}
	if rec.Method != "POST" || rec.Path != "/v1/messages" ||
		rec.Headers["user_agent"] != "test-agent" || !strings.Contains(rec.Body, "claude-stream") {
		t.Fatalf("首行内容不符：%s", lines[0])
	}
}

// strconvQuote 供脚本内嵌路径的 YAML 引号转义。
func strconvQuote(s string) string { return `"` + strings.ReplaceAll(s, `\`, `\\`) + `"` }

// TestHandler_ConcurrentRequestsNoRace 审计 major-1（T1.3 事后审计，PR #7 评论）：
// Handler 是标准 http.Handler，net/http 并发请求不可避免——T3.9 chaos / T3.10 lab
// 都会并行压 mock。生成器的共享 rng/seq 必须被串行化，本探针在 -race 下必须干净；
// 逐帧 Flush 的流式响应同时钉住「每条响应仍是完整合法的流」。
func TestHandler_ConcurrentRequestsNoRace(t *testing.T) {
	ts, _ := newTestServer(t, routesScript)
	const n = 8
	bodies := make([][]byte, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp, err := ts.Client().Post(ts.URL+"/v1/messages", "application/json",
				strings.NewReader(`{"model":"claude-stream","max_tokens":1}`))
			if err != nil {
				t.Errorf("并发请求 %d 失败：%v", i, err)
				return
			}
			defer func() { _ = resp.Body.Close() }()
			b, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Errorf("读响应 %d 失败：%v", i, err)
				return
			}
			bodies[i] = b
		}(i)
	}
	wg.Wait()
	for i, b := range bodies {
		if len(b) == 0 {
			t.Fatalf("请求 %d 响应为空", i)
		}
		if !bytes.HasPrefix(b, []byte("event: message_start\n")) {
			t.Fatalf("请求 %d 响应不是从 message_start 开始的完整流：%q...", i, b[:min(40, len(b))])
		}
		if !bytes.Contains(b, []byte("event: message_stop\n")) {
			t.Fatalf("请求 %d 响应缺 message_stop（流被截断）：%q...", i, b[max(0, len(b)-40):])
		}
	}
}
