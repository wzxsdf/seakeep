package core

// T4.2 集成面：attempt Span 挂入站 traceparent 之下（验收 1 的 core 形态）。
// 覆盖四类挂接形态（口径 4）：① 两 attempt 级联（首个流内 error 重试——验收 1 的
// attempt 序号/同 trace/父指向）；② 无 traceparent 的请求级 root（口径 3，两 attempt
// 共享同一 root trace）；③ 限流拒 attempt 也成 span（未触上游 status=0）；④ 池全开
// 拒 attempt（upstream 空、reason=all_open）。零 hook 路径（OnRequestDone nil）下
// TTFTMS=0 如实——不设守卫只走既有包装纪律。

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/ratelimit"
	"github.com/wzxsdf/seakeep/internal/gateway/retry"
	"github.com/wzxsdf/seakeep/internal/gateway/route"
	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// spanPost 发带自定义头的 /v1/messages 请求并返回状态码与完整响应体。
func spanPost(t *testing.T, target string, header http.Header) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target+"/v1/messages?beta=true", strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读响应体: %v", err)
	}
	return resp.StatusCode, body
}

// spanSink 收集器：带锁收集 AttemptSpan（测试用 stub——SpanSink 契约面的记录实现）。
type spanSink struct {
	mu    sync.Mutex
	spans []AttemptSpan
}

func (s *spanSink) add(sp AttemptSpan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.spans = append(s.spans, sp)
}

func (s *spanSink) all() []AttemptSpan {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]AttemptSpan(nil), s.spans...)
}

// ① 两 attempt 级联（验收 1 的 core 形态）：attempt 序号 1/2、同 trace、父指向入站
// span id、每 attempt 新 span id、失败 attempt 的状态与分类如实。
func TestAttemptSpanLineageTwoAttempts(t *testing.T) {
	up, _ := scriptedStreamUpstream(t, func(n int) [][]byte {
		if n == 1 {
			return [][]byte{winStart, winErrEvent}
		}
		return winFull
	})
	r := &observRetrier{ds: []retry.Decision{{Retry: true}}}
	sink := &spanSink{}
	p := NewProxy(mustURL(t, up.URL))
	p.RetryFactory = func() RetryController { return r }
	p.SpanSink = sink.add
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })

	hdr := http.Header{}
	hdr.Set("Traceparent", "00-"+tpValidTraceID+"-"+tpValidSpanID+"-01")
	status, body := spanPost(t, ts.URL, hdr)
	if status != 200 || !bytes.Equal(body, bytes.Join(winFull, nil)) {
		t.Fatalf("重试交付异常: status=%d len=%d", status, len(body))
	}

	spans := sink.all()
	if len(spans) != 2 {
		t.Fatalf("span 数 = %d, want 2（每 attempt 恰一）", len(spans))
	}
	for i, want := range []int{1, 2} {
		if spans[i].Attempt != want {
			t.Fatalf("spans[%d].Attempt = %d, want %d", i, spans[i].Attempt, want)
		}
		if spans[i].TraceID != tpValidTraceID {
			t.Fatalf("spans[%d].TraceID = %q, want %q（挂入站 trace——验收 1）", i, spans[i].TraceID, tpValidTraceID)
		}
		if spans[i].ParentSpanID != tpValidSpanID {
			t.Fatalf("spans[%d].ParentSpanID = %q, want %q（父=入站 span id——验收 1）", i, spans[i].ParentSpanID, tpValidSpanID)
		}
		if !hexOK(spans[i].SpanID, 16) {
			t.Fatalf("spans[%d].SpanID = %q, want 16 位小写 hex", i, spans[i].SpanID)
		}
	}
	if spans[0].SpanID == spans[1].SpanID {
		t.Fatalf("两个 attempt 的 span id 相同 (%s)——应每 attempt 新生成", spans[0].SpanID)
	}
	// 失败 attempt：上游回了 200 SSE 头但流内 error——状态如实 200、分类 capacity
	//（overloaded_error → capacity，529 同族）；成功 attempt 分类 none。
	if spans[0].HTTPStatus != 200 {
		t.Fatalf("spans[0].HTTPStatus = %d, want 200（上游头状态如实）", spans[0].HTTPStatus)
	}
	if spans[0].Class != string(anthropic.ClassCapacity) {
		t.Fatalf("spans[0].Class = %q, want %q（流内 overloaded_error 分类）", spans[0].Class, anthropic.ClassCapacity)
	}
	if spans[1].Class != string(anthropic.ClassNone) {
		t.Fatalf("spans[1].Class = %q, want %q（干净交付）", spans[1].Class, anthropic.ClassNone)
	}
}

// ② 无 traceparent：请求级 root——两 attempt 共享同一自生成 trace、parent 恒空（口径 3）。
func TestAttemptSpanRootWithoutTraceparent(t *testing.T) {
	up, _ := scriptedStreamUpstream(t, func(n int) [][]byte {
		if n == 1 {
			return [][]byte{winStart, winErrEvent}
		}
		return winFull
	})
	r := &observRetrier{ds: []retry.Decision{{Retry: true}}}
	sink := &spanSink{}
	p := NewProxy(mustURL(t, up.URL))
	p.RetryFactory = func() RetryController { return r }
	p.SpanSink = sink.add
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })

	status, body := spanPost(t, ts.URL, nil)
	if status != 200 {
		t.Fatalf("status = %d, want 200", status)
	}
	_ = body

	spans := sink.all()
	if len(spans) != 2 {
		t.Fatalf("span 数 = %d, want 2", len(spans))
	}
	root := spans[0].TraceID
	if !hexOK(root, 32) {
		t.Fatalf("root trace id = %q, want 32 位小写 hex", root)
	}
	for i, sp := range spans {
		if sp.TraceID != root {
			t.Fatalf("spans[%d].TraceID = %q, want 与同请求共享 root %q", i, sp.TraceID, root)
		}
		if sp.ParentSpanID != "" {
			t.Fatalf("spans[%d].ParentSpanID = %q, want 空（root 形态——口径 3）", i, sp.ParentSpanID)
		}
	}
}

// ③ 限流拒 attempt 也成 span（口径 4：未达上游 status=0、class=rate_limit）。
func TestAttemptSpanRateLimitReject(t *testing.T) {
	up, _ := scriptedStreamUpstream(t, func(int) [][]byte { return winFull })
	sink := &spanSink{}
	p := NewProxy(mustURL(t, up.URL))
	p.RPMLimiter = ratelimit.NewRPMLimiter(1, testutil.NewFakeClock(time.Unix(0, 0)))
	p.SpanSink = sink.add
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })

	if st, _ := spanPost(t, ts.URL, nil); st != 200 {
		t.Fatalf("第一个请求应 200, got %d", st)
	}
	st, _ := spanPost(t, ts.URL, nil)
	if st != http.StatusTooManyRequests {
		t.Fatalf("第二个请求应 429, got %d", st)
	}

	spans := sink.all()
	if len(spans) != 2 {
		t.Fatalf("span 数 = %d, want 2（拒也成 span——口径 4）", len(spans))
	}
	rej := spans[1]
	if rej.HTTPStatus != 0 {
		t.Fatalf("拒绝 attempt HTTPStatus = %d, want 0（未触上游）", rej.HTTPStatus)
	}
	if rej.Class != "rate_limit" {
		t.Fatalf("拒绝 attempt Class = %q, want rate_limit", rej.Class)
	}
	if rej.Attempt != 1 {
		t.Fatalf("拒绝 attempt 序号 = %d, want 1", rej.Attempt)
	}
}

// ④ 池全开拒 attempt（口径 4：upstream 空、reason=all_open、status=0）。
func TestAttemptSpanAllOpenReject(t *testing.T) {
	var primaryHealth, backupHealth atomic.Bool
	primaryUp := httptest.NewServer(poolStreamHandler(&primaryHealth))
	t.Cleanup(func() { primaryUp.Close() })
	backupUp := httptest.NewServer(poolStreamHandler(&backupHealth))
	t.Cleanup(func() { backupUp.Close() })

	sink := &spanSink{}
	clk := testutil.NewFakeClock(time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC))
	p := NewProxy(mustURL(t, backupUp.URL))
	p.Upstreams = []*url.URL{mustURL(t, primaryUp.URL), mustURL(t, backupUp.URL)}
	p.Clock = clk
	cfg := route.Defaults()
	cfg.Circuit.MinRequests = 4
	cfg.Circuit.OpenFor = 2 * time.Second
	p.Circuit = cfg
	p.SpanSink = sink.add
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })

	for i := 0; i < 4; i++ {
		_, _ = spanPost(t, ts.URL, nil) // 主累计失败 → 开
	}
	for i := 0; i < 4; i++ {
		_, _ = spanPost(t, ts.URL, nil) // 备学习期 → 开
	}
	if st, _, _ := poolPost(t, ts.URL); st != http.StatusServiceUnavailable {
		t.Fatalf("全开应 503, got %d", st)
	}

	spans := sink.all()
	last := spans[len(spans)-1]
	if last.Reason != "all_open" {
		t.Fatalf("最后 span reason = %q, want all_open", last.Reason)
	}
	if last.Upstream != "" {
		t.Fatalf("全开 span upstream = %q, want 空（未选上游）", last.Upstream)
	}
	if last.HTTPStatus != 0 {
		t.Fatalf("全开 span HTTPStatus = %d, want 0（未触上游）", last.HTTPStatus)
	}
}

// 零改动面：SpanSink 为 nil（默认）时请求行为与现状一致（编译级 nil 守卫 + 既有
// 全套测试都在 nil 形态跑——这里只固定一个冒烟断言防误挂）。
func TestAttemptSpanNilSinkNoop(t *testing.T) {
	up, _ := scriptedStreamUpstream(t, func(int) [][]byte { return winFull })
	p := NewProxy(mustURL(t, up.URL))
	if p.SpanSink != nil {
		t.Fatal("默认 SpanSink 应为 nil（零改动面）")
	}
	ts := httptest.NewServer(p)
	t.Cleanup(func() { ts.Close() })
	st, body := spanPost(t, ts.URL, nil)
	if st != 200 || !bytes.Contains(body, []byte("message_stop")) {
		t.Fatalf("nil sink 下交付异常: status=%d", st)
	}
}
