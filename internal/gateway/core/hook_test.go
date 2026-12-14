package core

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// hookCollect 装配 OnRequestDone 收集器（并发安全），返回取走全部结果的函数。
func hookCollect(t *testing.T, p *Proxy) func() []RequestInfo {
	t.Helper()
	var mu sync.Mutex
	var infos []RequestInfo
	p.OnRequestDone = func(i RequestInfo) {
		mu.Lock()
		infos = append(infos, i)
		mu.Unlock()
	}
	return func() []RequestInfo {
		mu.Lock()
		defer mu.Unlock()
		return append([]RequestInfo(nil), infos...)
	}
}

// readAllBody 读完整响应体。
func readAllBody(resp *http.Response) []byte {
	buf := &bytes.Buffer{}
	_, _ = buf.ReadFrom(resp.Body)
	return buf.Bytes()
}

// TestHook_RequestDone_NonStream：非流式路径收尾恰一次，字段与快照一致。
func TestHook_RequestDone_NonStream(t *testing.T) {
	up, _ := newCaptureUpstream(t)
	proxyTS, p := startProxy(t, mustURL(t, up.URL))
	get := hookCollect(t, p)
	p.CaptureResponse = true

	resp, err := http.Post(proxyTS.URL+"/v1/messages?beta=true", "application/json",
		strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	respBody := readAllBody(resp)
	_ = resp.Body.Close()

	infos := get()
	if len(infos) != 1 {
		t.Fatalf("OnRequestDone 次数 = %d, want 1（每请求恰一次）", len(infos))
	}
	i := infos[0]
	if i.Method != http.MethodPost || i.Path != "/v1/messages" || i.RawQuery != "beta=true" {
		t.Errorf("请求行不符: %s %s?%s", i.Method, i.Path, i.RawQuery)
	}
	if i.Meta.Model != "claude-sonnet-4-5" || !i.Meta.Stream {
		t.Errorf("Meta 不符: %+v", i.Meta)
	}
	if !bytes.Equal(i.RequestBody, []byte(matrixBody)) {
		t.Errorf("RequestBody 快照不符: %d 字节", len(i.RequestBody))
	}
	if i.Status != http.StatusOK {
		t.Errorf("Status = %d, want 200", i.Status)
	}
	if i.RespBytes != int64(len(respBody)) {
		t.Errorf("RespBytes = %d, want %d", i.RespBytes, len(respBody))
	}
	if !bytes.Equal(i.ResponseBody, respBody) {
		t.Errorf("ResponseBody 与客户端收到的不一致: %d vs %d 字节", len(i.ResponseBody), len(respBody))
	}
	if i.DurationMS < 0 {
		t.Errorf("DurationMS = %d, 不应为负", i.DurationMS)
	}
	if i.Err != nil || i.Truncated {
		t.Errorf("成功路径 Err/Truncated 应为零值: %v/%v", i.Err, i.Truncated)
	}
}

// TestHook_RequestDone_Stream：流式路径收尾恰一次，元数据来自 PumpResult，
// ResponseBody 等于上游产出的原始字节（含截断形态）。
func TestHook_RequestDone_Stream(t *testing.T) {
	cases := []struct {
		name      string
		frames    [][]byte
		truncated bool
		events    int
	}{
		{"完整流", [][]byte{
			sseFrame("message_start", `{}`),
			sseFrame("content_block_delta", `{"index":0}`),
			sseFrame("message_stop", `{}`),
		}, false, 3},
		{"截断流", [][]byte{
			sseFrame("message_start", `{}`),
			sseFrame("content_block_delta", `{"index":0}`),
		}, true, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up, _, done := newEventStreamUpstream(t, tc.frames, 0)
			proxyTS, p, _, _ := startPumpProxy(t, mustURL(t, up.URL))
			get := hookCollect(t, p)
			p.CaptureResponse = true

			got := readAllViaProxy(t, proxyTS.URL)
			<-done

			infos := get()
			if len(infos) != 1 {
				t.Fatalf("OnRequestDone 次数 = %d, want 1", len(infos))
			}
			i := infos[0]
			if i.Status != http.StatusOK || i.RespContentType != "text/event-stream" {
				t.Errorf("status/content-type = %d/%q", i.Status, i.RespContentType)
			}
			if i.Events != tc.events || i.ParseErrs != 0 || i.Truncated != tc.truncated {
				t.Errorf("PumpResult 元数据不符: events=%d errs=%d truncated=%v",
					i.Events, i.ParseErrs, i.Truncated)
			}
			if !bytes.Equal(i.ResponseBody, got) || !bytes.Equal(i.ResponseBody, bytes.Join(tc.frames, nil)) {
				t.Errorf("ResponseBody 不等于上游产出: %d 字节", len(i.ResponseBody))
			}
		})
	}
}

// TestHook_RequestDone_UpstreamUnreachable：网关 502 路径也收尾恰一次，
// Status=0（未到上游）、Err 非空、请求体快照保留。
func TestHook_RequestDone_UpstreamUnreachable(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close() // 先起再关：确定不可用的回环端口
	proxyTS, p := startProxy(t, mustURL(t, deadURL))
	get := hookCollect(t, p)
	p.CaptureResponse = true

	resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json",
		strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	_ = resp.Body.Close()

	infos := get()
	if len(infos) != 1 {
		t.Fatalf("OnRequestDone 次数 = %d, want 1", len(infos))
	}
	i := infos[0]
	if i.Status != 0 {
		t.Errorf("Status = %d, want 0（未到上游）", i.Status)
	}
	if i.Err == nil {
		t.Error("上游不可达时 Err 应非空")
	}
	if !bytes.Equal(i.RequestBody, []byte(matrixBody)) {
		t.Errorf("RequestBody 快照丢失: %d 字节", len(i.RequestBody))
	}
	if len(i.ResponseBody) != 0 {
		t.Errorf("未到上游不应有 ResponseBody, got %d 字节", len(i.ResponseBody))
	}
}

// TestHook_RequestDone_BodyTooLarge：413 路径收尾恰一次，请求体不保留（防大缓冲）。
func TestHook_RequestDone_BodyTooLarge(t *testing.T) {
	up, _ := newCaptureUpstream(t)
	proxyTS, p := startProxy(t, mustURL(t, up.URL))
	get := hookCollect(t, p)
	p.Limit = 64

	resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json",
		strings.NewReader(strings.Repeat("x", 100)))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", resp.StatusCode)
	}
	_ = resp.Body.Close()

	infos := get()
	if len(infos) != 1 {
		t.Fatalf("OnRequestDone 次数 = %d, want 1", len(infos))
	}
	i := infos[0]
	if i.Status != 0 {
		t.Errorf("Status = %d, want 0（未到上游）", i.Status)
	}
	if i.RequestBody != nil {
		t.Errorf("超限请求不应保留 RequestBody, got %d 字节", len(i.RequestBody))
	}
}

// TestHook_CaptureResponseDisabled：不捕获响应时 ResponseBody 为 nil（省内存）。
func TestHook_CaptureResponseDisabled(t *testing.T) {
	up, _ := newCaptureUpstream(t)
	proxyTS, p := startProxy(t, mustURL(t, up.URL))
	get := hookCollect(t, p)
	// CaptureResponse 保持 false

	resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json",
		strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	_ = resp.Body.Close()

	infos := get()
	if len(infos) != 1 {
		t.Fatalf("OnRequestDone 次数 = %d, want 1", len(infos))
	}
	if infos[0].ResponseBody != nil {
		t.Errorf("未开捕获不应有 ResponseBody, got %d 字节", len(infos[0].ResponseBody))
	}
}

// TestHook_CaptureResponseLimit：捕获上限截断并置标记（默认 32 MiB，测试注入小值）。
func TestHook_CaptureResponseLimit(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bytes.Repeat([]byte("y"), 100))
	}))
	defer up.Close()
	proxyTS, p := startProxy(t, mustURL(t, up.URL))
	get := hookCollect(t, p)
	p.CaptureResponse = true
	p.CaptureResponseLimit = 10

	resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json",
		strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	_ = resp.Body.Close()

	infos := get()
	if len(infos) != 1 {
		t.Fatalf("OnRequestDone 次数 = %d, want 1", len(infos))
	}
	i := infos[0]
	if !bytes.Equal(i.ResponseBody, bytes.Repeat([]byte("y"), 10)) {
		t.Errorf("捕获应为前 10 字节, got %d 字节", len(i.ResponseBody))
	}
	if !i.RespBodyTruncated {
		t.Error("达到捕获上限必须置 RespBodyTruncated")
	}
}

// ---- T2.1：FirstByte（上游首响应体字节时延）----

// TestHook_FirstByte_StreamDelayed：上游在首字节前延迟 80ms——FirstByte 必须反映
// 这段等待（量级断言取 60ms 下界，机器慢不至于误报），且不大于收尾总时长。
func TestHook_FirstByte_StreamDelayed(t *testing.T) {
	done := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		defer close(done)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		time.Sleep(80 * time.Millisecond) // 首字节前的真实等待：FirstByte 的测量对象
		fl, _ := w.(http.Flusher)
		_, _ = w.Write(sseFrame("message_start", `{}`))
		fl.Flush()
		_, _ = w.Write(sseFrame("message_stop", `{}`))
		fl.Flush()
	}))
	defer up.Close()
	proxyTS, p, _, _ := startPumpProxy(t, mustURL(t, up.URL))
	get := hookCollect(t, p)

	_ = readAllViaProxy(t, proxyTS.URL)
	<-done

	infos := get()
	if len(infos) != 1 {
		t.Fatalf("OnRequestDone 次数 = %d, want 1", len(infos))
	}
	i := infos[0]
	if i.FirstByte <= 0 {
		t.Fatalf("流式响应 FirstByte = %v，必须 > 0（有响应体字节）", i.FirstByte)
	}
	if i.FirstByte < 60*time.Millisecond {
		t.Errorf("FirstByte = %v，应反映首字节前 ~80ms 延迟（下界 60ms）", i.FirstByte)
	}
	// +1ms：DurationMS 是 Milliseconds() 向下截断（81.4796ms→81），FirstByte 是
	// 未截断的 Duration——同一时钟两次取样，截断余量必须留给比较（-count=10 实测flake）
	if i.FirstByte > time.Duration(i.DurationMS+1)*time.Millisecond {
		t.Errorf("FirstByte(%v) 不得大于总时长(%dms+截断余量)", i.FirstByte, i.DurationMS)
	}
}

// TestHook_FirstByte_ZeroCases：无响应体字节的三种形态 FirstByte 必须为 0——
// 上游不可达、200 空体（T1.8 实测 BigModel HEAD /api/hello 的形态）、非流式有体为对照 >0。
func TestHook_FirstByte_ZeroCases(t *testing.T) {
	t.Run("上游不可达", func(t *testing.T) {
		dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		deadURL := dead.URL
		dead.Close()
		proxyTS, p := startProxy(t, mustURL(t, deadURL))
		get := hookCollect(t, p)
		resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json",
			strings.NewReader(matrixBody))
		if err != nil {
			t.Fatalf("Post: %v", err)
		}
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", resp.StatusCode)
		}
		_ = resp.Body.Close()
		if i := get()[0]; i.FirstByte != 0 {
			t.Errorf("不可达 FirstByte = %v, want 0", i.FirstByte)
		}
	})
	t.Run("200空体", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK) // 只有头，无体
		}))
		defer up.Close()
		proxyTS, p := startProxy(t, mustURL(t, up.URL))
		get := hookCollect(t, p)
		resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json",
			strings.NewReader(matrixBody))
		if err != nil {
			t.Fatalf("Post: %v", err)
		}
		_ = resp.Body.Close()
		if i := get()[0]; i.FirstByte != 0 {
			t.Errorf("空体 FirstByte = %v, want 0", i.FirstByte)
		}
	})
	t.Run("非流式有体对照", func(t *testing.T) {
		up, _ := newCaptureUpstream(t)
		proxyTS, p := startProxy(t, mustURL(t, up.URL))
		get := hookCollect(t, p)
		resp, err := http.Post(proxyTS.URL+"/v1/messages", "application/json",
			strings.NewReader(matrixBody))
		if err != nil {
			t.Fatalf("Post: %v", err)
		}
		_ = resp.Body.Close()
		if i := get()[0]; i.FirstByte <= 0 {
			t.Errorf("有体非流式 FirstByte = %v, want > 0", i.FirstByte)
		}
	})
}
