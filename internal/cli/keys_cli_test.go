package cli

// T2.4a 的装配层测试（验收 1/2/3/5 的 serve 落点）：经真实 assembleServe（--data-dir）
// 灌请求 → 关停排空 → 读侧断言。覆盖会话键三级回退链与来源标注、七个头逐列相等、
// 上游 request-id、流式/非流式真实 usage、tool_use 两侧记录与回链、装配层封顶，
// 以及 request <id> 对新字段的显示。

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/hub/store"
	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// uuidA 是回退链第三级用例里的会话 UUID（metadata.user_id 内嵌）。
const uuidA = "550e8400-e29b-41d4-a716-446655440000"

// keysBody 构造带 metadata 的请求体（metadata 是对象内容的 JSON 片段；空串 = 无 metadata）。
func keysBody(metadata string) string {
	if metadata != "" {
		metadata = `,"metadata":{` + metadata + `}`
	}
	return `{"model":"claude-sonnet-4-5","max_tokens":16,"stream":true,` +
		`"messages":[{"role":"user","content":"hi"}]` + metadata + `}`
}

// toolResultBody 是携带 tool_result 的后续请求体（第二轮）。
func toolResultBody(toolUseID string) string {
	return `{"model":"claude-sonnet-4-5","max_tokens":16,"stream":true,"messages":[{"role":"user","content":[` +
		`{"type":"tool_result","tool_use_id":"` + toolUseID + `","content":"file content"}]}]}`
}

// toolUseStream 是金样本同款形态的流（去正文）：首事件 usage 全 0、一个 tool_use 块、
// 尾事件给真实用量。
func toolUseStream(toolUseID string) [][]byte {
	return [][]byte{
		sseServeFrame("message_start", `{"message":{"id":"msg_1","usage":{"input_tokens":0,"output_tokens":0}}}`),
		sseServeFrame("content_block_start", `{"index":0,"content_block":{"type":"tool_use","id":"`+toolUseID+`","name":"Read","input":{}}}`),
		sseServeFrame("content_block_delta", `{"index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`),
		sseServeFrame("content_block_stop", `{"index":0}`),
		sseServeFrame("message_delta", `{"delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":18850,"output_tokens":32,`+
			`"cache_read_input_tokens":64,"service_tier":"standard"}}`),
		sseServeFrame("message_stop", `{"type":"message_stop"}`),
	}
}

// plainStream 是不带 tool_use 的完整流。
func plainStream() [][]byte {
	return [][]byte{
		sseServeFrame("message_start", `{"message":{"id":"msg_2","usage":{"input_tokens":0,"output_tokens":0}}}`),
		sseServeFrame("content_block_start", `{"index":0,"content_block":{"type":"text","text":""}}`),
		sseServeFrame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"done"}}`),
		sseServeFrame("content_block_stop", `{"index":0}`),
		sseServeFrame("message_delta", `{"delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":19000,"output_tokens":4}}`),
		sseServeFrame("message_stop", `{"type":"message_stop"}`),
	}
}

// writeStream 以 SSE 回若干帧（逐帧 Flush）。
func writeStream(w http.ResponseWriter, frames [][]byte) {
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	for _, f := range frames {
		_, _ = w.Write(f)
		if fl != nil {
			fl.Flush()
		}
	}
}

// keysUpstream 起一个带 request-id 响应头的上游，响应由 respond 产生。
func keysUpstream(t *testing.T, respond func(w http.ResponseWriter)) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Request-Id", "req_upstream_1")
		respond(w)
	}))
	t.Cleanup(ts.Close)
	return ts
}

type serveReq struct {
	body    string
	headers map[string]string
}

// serveDataDir 装配带 --data-dir 的 serve，经它依次发请求，关停排空（Close 零丢失）
// 后只读开库返回——落库内容经读侧 API 断言。
func serveDataDir(t *testing.T, upURL string, reqs ...serveReq) *sql.DB {
	t.Helper()
	dir := t.TempDir()
	h, closer, err := assembleServe(ServeOptions{
		Listen: "127.0.0.1:8787", Upstream: upURL, DataDir: dir, LogOut: io.Discard})
	if err != nil {
		t.Fatalf("assembleServe: %v", err)
	}
	ts := httptest.NewServer(h)
	for _, r := range reqs {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/messages", strings.NewReader(r.body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range r.headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("Post: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	ts.Close()
	if err := closer.Close(); err != nil {
		t.Fatalf("closer: %v", err)
	}
	db, err := store.OpenReadOnly(dir)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func mustRow(t *testing.T, db *sql.DB, id int64) store.RequestRow {
	t.Helper()
	r, err := store.QueryByID(db, id)
	if err != nil {
		t.Fatalf("QueryByID(%d): %v", id, err)
	}
	return r
}

func assertUsage(t *testing.T, r store.RequestRow, in, out, cacheRead, cache5m, cache1h int64) {
	t.Helper()
	if r.InputTokens != in || r.OutputTokens != out || r.CacheReadTokens != cacheRead ||
		r.CacheWrite5mTokens != cache5m || r.CacheWrite1hTokens != cache1h {
		t.Fatalf("usage 不符: %d/%d/%d/%d/%d, want %d/%d/%d/%d/%d（输入/输出/缓存读/缓存写5m/缓存写1h）",
			r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWrite5mTokens, r.CacheWrite1hTokens,
			in, out, cacheRead, cache5m, cache1h)
	}
}

// TestServe_SessionFallbackChain（验收 1，拍板 ③）：会话键三级回退——请求头 →
// metadata.session_id → metadata.user_id 的 `_session_<uuid>`；来源如实标注。
func TestServe_SessionFallbackChain(t *testing.T) {
	cases := []struct {
		name        string
		headers     map[string]string
		metadata    string
		wantSession string
		wantSource  string
	}{
		{"请求头优先于metadata",
			map[string]string{"X-Claude-Code-Session-Id": "hdr-session"},
			`"user_id":"user_x_account__session_` + uuidA + `","session_id":"mid-session"`,
			"hdr-session", "header"},
		{"回退metadata.session_id",
			nil,
			`"user_id":"user_x_account__session_` + uuidA + `","session_id":"mid-session"`,
			"mid-session", "metadata_session_id"},
		{"回退metadata.user_id",
			nil,
			`"user_id":"user_x_account__session_` + uuidA + `"`,
			uuidA, "metadata_user_id"},
		{"metadata.user_id不含session段",
			nil,
			`"user_id":"plain-user"`,
			"", ""},
		{"请求体无metadata",
			nil,
			``,
			"", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := keysUpstream(t, func(w http.ResponseWriter) { writeStream(w, plainStream()) })
			db := serveDataDir(t, up.URL, serveReq{body: keysBody(tc.metadata), headers: tc.headers})
			r := mustRow(t, db, 1)
			if r.SessionID != tc.wantSession || r.SessionSource != tc.wantSource {
				t.Fatalf("会话键/来源 = %q/%q, want %q/%q",
					r.SessionID, r.SessionSource, tc.wantSession, tc.wantSource)
			}
		})
	}
}

// TestServe_AllKeysStored（验收 1）：七个头逐列相等、上游 request-id 入库、
// session_source = header。
func TestServe_AllKeysStored(t *testing.T) {
	const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	up := keysUpstream(t, func(w http.ResponseWriter) { writeStream(w, plainStream()) })
	headers := map[string]string{
		"X-Claude-Code-Session-Id":      "sess-hdr",
		"X-Claude-Code-Agent-Id":        "agent-1",
		"X-Claude-Code-Parent-Agent-Id": "parent-1",
		"X-Claude-Code-Prompt-Id":       "prompt-1",
		"X-Claude-Code-Request-Class":   "class-1",
		"X-Client-Request-Id":           "creq-1",
		"Traceparent":                   tp,
	}
	db := serveDataDir(t, up.URL, serveReq{
		body:    keysBody(`"user_id":"u","session_id":"mid-session"`),
		headers: headers,
	})
	r := mustRow(t, db, 1)
	got := []string{r.UpstreamRequestID, r.ClientRequestID, r.SessionID, r.SessionSource,
		r.AgentID, r.ParentAgentID, r.PromptID, r.RequestClass, r.Traceparent}
	want := []string{"req_upstream_1", "creq-1", "sess-hdr", "header",
		"agent-1", "parent-1", "prompt-1", "class-1", tp}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("关联键不符:\n got  %q\nwant %q", got, want)
	}
}

// TestServe_UsageStored（验收 2）：流式（金样本同款形态）与非流式各一，五列逐字段相等；
// 流在 usage 事件前截断 → 已拿到的部分如实入库（truncated 已标记该行）。
func TestServe_UsageStored(t *testing.T) {
	t.Run("流式_金样本形态", func(t *testing.T) {
		up := keysUpstream(t, func(w http.ResponseWriter) { writeStream(w, toolUseStream("toolu_1")) })
		db := serveDataDir(t, up.URL, serveReq{body: keysBody("")})
		assertUsage(t, mustRow(t, db, 1), 18850, 32, 64, 0, 0)
	})
	t.Run("非流式", func(t *testing.T) {
		up := keysUpstream(t, func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"hi"}],` +
				`"usage":{"input_tokens":25,"output_tokens":18,"cache_read_input_tokens":7,` +
				`"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":1}}}`))
		})
		db := serveDataDir(t, up.URL, serveReq{body: keysBody("")})
		assertUsage(t, mustRow(t, db, 1), 25, 18, 7, 3, 1)
	})
	t.Run("流在usage事件前截断", func(t *testing.T) {
		up := keysUpstream(t, func(w http.ResponseWriter) { writeStream(w, toolUseStream("toolu_1")[:4]) })
		db := serveDataDir(t, up.URL, serveReq{body: keysBody("")})
		r := mustRow(t, db, 1)
		if !r.Truncated {
			t.Fatal("截断流应标记 truncated")
		}
		assertUsage(t, r, 0, 0, 0, 0, 0)
	})
}

// TestServe_ToolUseBackLink（验收 3）：tool_use_id 两侧都记——产出它的请求（tool_uses
// 行）与携带 tool_result 的请求（回链）；无关请求查不到。
func TestServe_ToolUseBackLink(t *testing.T) {
	var n atomic.Int64
	up := keysUpstream(t, func(w http.ResponseWriter) {
		if n.Add(1) == 1 {
			writeStream(w, toolUseStream("toolu_1"))
			return
		}
		writeStream(w, plainStream())
	})
	db := serveDataDir(t, up.URL,
		serveReq{body: keysBody("")},
		serveReq{body: toolResultBody("toolu_1")},
		serveReq{body: keysBody("")},
	)

	produced, err := store.QueryToolUsesByRequest(db, 1)
	if err != nil || len(produced) != 1 {
		t.Fatalf("产出侧应恰 1 行: %+v err=%v", produced, err)
	}
	tu := produced[0]
	if tu.RequestID != 1 || tu.BlockIndex != 0 || tu.ToolUseID != "toolu_1" ||
		tu.ToolName != "Read" || tu.ResultRequestID != 2 {
		t.Fatalf("tool_uses 行/回链不符: %+v", tu)
	}
	consumed, err := store.QueryToolUsesByRequest(db, 2)
	if err != nil || len(consumed) != 1 || consumed[0].ToolUseID != "toolu_1" || consumed[0].RequestID != 1 {
		t.Fatalf("消费侧应查到产自请求 1 的 tool_use: %+v err=%v", consumed, err)
	}
	others, err := store.QueryToolUsesByRequest(db, 3)
	if err != nil || len(others) != 0 {
		t.Fatalf("无关联请求应查不到: %+v err=%v", others, err)
	}
}

// TestServe_CapsApplied（验收 5）：键与工具列表在装配层封顶——超上限的部分丢弃，
// 不报错、请求照常完成。
func TestServe_CapsApplied(t *testing.T) {
	frames := [][]byte{
		sseServeFrame("message_start", `{"message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
	}
	for i := 0; i < 300; i++ {
		frames = append(frames, sseServeFrame("content_block_start",
			`{"index":`+strconv.Itoa(i)+`,"content_block":{"type":"tool_use","id":"toolu_`+strconv.Itoa(i)+`","name":"n"}}`))
	}
	frames = append(frames, sseServeFrame("message_stop", `{"type":"message_stop"}`))
	up := keysUpstream(t, func(w http.ResponseWriter) { writeStream(w, frames) })

	db := serveDataDir(t, up.URL, serveReq{
		body:    keysBody(""),
		headers: map[string]string{"X-Claude-Code-Session-Id": strings.Repeat("s", 300)},
	})
	r := mustRow(t, db, 1)
	if len(r.SessionID) != 256 {
		t.Fatalf("键应封顶 256 字节，实际 %d", len(r.SessionID))
	}
	tools, err := store.QueryToolUsesByRequest(db, 1)
	if err != nil || len(tools) != 256 {
		t.Fatalf("工具列表应封顶 256 项: n=%d err=%v", len(tools), err)
	}
}

// TestRequestCmd_ShowsKeysUsageTools：request <id> 表格显示关联键、来源、真实 tokens、
// 工具调用与回链；JSON 在既有顶层键之外追加 tool_uses（不破坏 T2.3 的形状）。
func TestRequestCmd_ShowsKeysUsageTools(t *testing.T) {
	dir := t.TempDir()
	a := cliEvAt(1, 200, cliNow.Add(-2*time.Hour))
	a.UpstreamRequestID, a.ClientRequestID = "req_up_a", "creq_a"
	a.SessionID, a.SessionSource = "sess_a", telemetry.SessionSourceHeader
	a.InputTokens, a.OutputTokens, a.CacheReadTokens = 18850, 32, 64
	a.ToolUses = []telemetry.ToolUse{{Index: 0, ToolUseID: "toolu_a", ToolName: "Read"}}
	b := cliEvAt(2, 200, cliNow.Add(-1*time.Hour))
	b.ToolResultIDs = []string{"toolu_a"}
	seedCLIStore(t, dir, []telemetry.Event{a, b})

	var tbl bytes.Buffer
	if err := runRequest(&tbl, queryOpts{dataDir: dir}, "1"); err != nil {
		t.Fatalf("runRequest 表格: %v", err)
	}
	for _, want := range []string{"上游请求ID", "req_up_a", "会话ID", "sess_a", "来源", "header",
		"输入", "18850", "32", "64", "工具调用", "toolu_a", "Read", "结果见请求 2"} {
		if !strings.Contains(tbl.String(), want) {
			t.Errorf("表格输出缺 %q:\n%s", want, tbl.String())
		}
	}

	var out bytes.Buffer
	if err := runRequest(&out, queryOpts{dataDir: dir, jsonOut: true}, "1"); err != nil {
		t.Fatalf("runRequest --json: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		t.Fatalf("JSON 解析: %v\nraw=%s", err, out.String())
	}
	for key, want := range map[string]string{
		"upstream_request_id": `"req_up_a"`,
		"session_id":          `"sess_a"`,
		"session_source":      `"header"`,
		"input_tokens":        "18850",
		"est_input_tokens":    "10", // T2.3 既有顶层键原样保留
	} {
		if string(m[key]) != want {
			t.Errorf("JSON 键 %s = %s, want %s", key, m[key], want)
		}
	}
	var tools []store.ToolUseRow
	if err := json.Unmarshal(m["tool_uses"], &tools); err != nil || len(tools) != 1 ||
		tools[0].ToolUseID != "toolu_a" || tools[0].ResultRequestID != 2 {
		t.Fatalf("JSON tool_uses 不符: %s err=%v", m["tool_uses"], err)
	}

	// 消费侧：第二行显示它携带的 tool_result 产自哪个请求
	var tbl2 bytes.Buffer
	if err := runRequest(&tbl2, queryOpts{dataDir: dir}, "2"); err != nil {
		t.Fatalf("runRequest 表格（请求 2）: %v", err)
	}
	for _, want := range []string{"工具结果", "toolu_a", "产自请求 1"} {
		if !strings.Contains(tbl2.String(), want) {
			t.Errorf("请求 2 表格输出缺 %q:\n%s", want, tbl2.String())
		}
	}
}
