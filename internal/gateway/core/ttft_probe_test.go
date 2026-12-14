package core

// T1.8 验收 1 的取证探针：回环下网关新增 TTFT 开销（p99 < 5 ms）。
//
// 运行方式（默认跳过，不进 CI 门禁——时序测量不适合作为常驻断言）：
//
//	SEAKEEP_TTFT=1 go test -count=1 -run TestProbeTTFTOverhead -v ./internal/gateway/core
//
// 方法：同一个流式 mock 上游，两条路径交替采样消除时钟漂移——
//  A 直连上游；B 经 Proxy（httptest 装载，即 serve 无录制装配的等价形态）。
//  TTFT = 客户端发出请求到读到响应首字节的时长；开销 = B − A 逐对求差。
// 局限见 docs/tasks/T1.8.md（回环、无 TLS、同进程上游、Windows 调度）。

import (
	"bufio"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

func ttftFirstByte(t *testing.T, client *http.Client, target string) time.Duration {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target+"/v1/messages?beta=true",
		strings.NewReader(matrixBody))
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	start := time.Now() // TTFT 起点：请求发出（含建连/发头/等响应头/等首个体字节）
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("请求 %s: %v", target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	br := bufio.NewReader(resp.Body)
	if _, err := br.ReadByte(); err != nil {
		t.Fatalf("读首字节: %v", err)
	}
	return time.Since(start)
}

func TestProbeTTFTOverhead(t *testing.T) {
	if os.Getenv("SEAKEEP_TTFT") == "" {
		t.Skip("取证探针：SEAKEEP_TTFT=1 时运行（docs/tasks/T1.8.md 方法节）")
	}
	up, _, done := newEventStreamUpstream(t, [][]byte{
		sseFrame("message_start", `{"message":{"id":"msg_ttft"}}`),
		sseFrame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"x"}}`),
		sseFrame("message_stop", `{}`),
	}, 0)
	proxyTS, _ := startProxy(t, mustURL(t, up.URL))
	defer func() { <-done }()

	client := &http.Client{Timeout: 10 * time.Second}
	const (
		warmup = 20
		n      = 200
	)
	// 预热：连接池、HTTP/2 协商、编译器热身
	for i := 0; i < warmup; i++ {
		_ = ttftFirstByte(t, client, up.URL)
		_ = ttftFirstByte(t, client, proxyTS.URL)
	}
	direct := make([]time.Duration, 0, n)
	via := make([]time.Duration, 0, n)
	for i := 0; i < n; i++ {
		direct = append(direct, ttftFirstByte(t, client, up.URL)) // A
		via = append(via, ttftFirstByte(t, client, proxyTS.URL))  // B（交替消除漂移）
	}
	deltas := make([]time.Duration, 0, n)
	for i := range via {
		deltas = append(deltas, via[i]-direct[i])
	}
	pct := func(xs []time.Duration, p float64) time.Duration {
		s := append([]time.Duration(nil), xs...)
		sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
		return s[int(float64(len(s)-1)*p)]
	}
	mean := time.Duration(0)
	for _, d := range deltas {
		mean += d
	}
	mean /= time.Duration(len(deltas))
	neg := 0
	for _, d := range deltas {
		if d < 0 {
			neg++
		}
	}
	t.Logf("样本 n=%d（交替 A/B 各 %d）", n, n)
	t.Logf("TTFT 直连  p50=%v p95=%v p99=%v", pct(direct, 0.5), pct(direct, 0.95), pct(direct, 0.99))
	t.Logf("TTFT 经代理 p50=%v p95=%v p99=%v", pct(via, 0.5), pct(via, 0.95), pct(via, 0.99))
	t.Logf("新增开销   mean=%v p50=%v p95=%v p99=%v（验收 < 5 ms）", mean, pct(deltas, 0.5), pct(deltas, 0.95), pct(deltas, 0.99))
	t.Logf("开销为负的样本（两条路径同为回环噪声）：%d/%d", neg, n)
	if p99 := pct(deltas, 0.99); p99 >= 5*time.Millisecond {
		t.Errorf("回环新增 TTFT 开销 p99 = %v ≥ 5 ms（T1.8 验收 1 未达标）", p99)
	}
}
