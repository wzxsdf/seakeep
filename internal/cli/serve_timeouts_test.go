package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// ---- T3.3a：serve 侧超时配置（口径 5/6）----

func TestServeTimeoutFlags(t *testing.T) {
	cmd := newServeCmd()
	if err := cmd.ParseFlags([]string{
		"--ttft-timeout", "60s", "--stream-idle-timeout", "90s",
		"--max-duration", "10m", "--client-watchdog", "240s",
	}); err != nil {
		t.Fatalf("ParseFlags: %v（T3.3 应新增四个超时 flag）", err)
	}
	// DurationVar 的 Value.String() 会规范化（60s → 1m0s）——按解析后的时长断言。
	for flag, want := range map[string]time.Duration{
		"ttft-timeout": 60 * time.Second, "stream-idle-timeout": 90 * time.Second,
		"max-duration": 10 * time.Minute, "client-watchdog": 240 * time.Second,
	} {
		got, err := cmd.Flags().GetDuration(flag)
		if err != nil || got != want {
			t.Fatalf("--%s 解析 = %v (err=%v), want %v", flag, got, err, want)
		}
	}
}

// C11 装配期校验：idle >= 客户端看门狗 → assembleServe 显式失败（错误指名看门狗）。
func TestServeTimeoutValidationRejects(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(func() { up.Close() })
	_, _, err := assembleServe(ServeOptions{
		Listen:            "127.0.0.1:8787",
		Upstream:          up.URL,
		LogOut:            io.Discard,
		StreamIdleTimeout: 300 * time.Second, // == 默认看门狗 300s
	})
	if err == nil {
		t.Fatal("idle 300s >= 看门狗 300s 应装配期拒绝（C11）")
	}
	if !strings.Contains(err.Error(), "看门狗") {
		t.Fatalf("错误信息应指名看门狗: %v", err)
	}
}

// 默认值走通：全零配置装配成功（默认 120/150/30m、看门狗 300s——合法组合）。
func TestServeTimeoutDefaultsAssemble(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(func() { up.Close() })
	h, closer, err := assembleServe(ServeOptions{Listen: "127.0.0.1:8787", Upstream: up.URL, LogOut: io.Discard})
	if err != nil {
		t.Fatalf("默认超时组合应装配成功: %v", err)
	}
	_ = h
	defer func() { _ = closer.Close() }() // 不关会被 goleak 门抓（Bus goroutine 泄漏）
}
