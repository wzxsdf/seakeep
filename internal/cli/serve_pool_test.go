package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ---- T3.5b：serve 侧多上游（口径 1/6）----

func TestServeUpstreamMultiFlag(t *testing.T) {
	cmd := newServeCmd()
	if err := cmd.ParseFlags([]string{
		"--upstream", "http://127.0.0.1:9001",
		"--upstream", "http://127.0.0.1:9002",
	}); err != nil {
		t.Fatalf("ParseFlags: %v（T3.5b 应支持 --upstream 重复出现）", err)
	}
	got, err := cmd.Flags().GetStringArray("upstream")
	if err != nil || len(got) != 2 {
		t.Fatalf("--upstream 解析 = %v (err=%v), want 2 个（按出现序优先级）", got, err)
	}
}

// 双上游装配走通（校验默认组合合法）；主备只来自配置（AGENTS 安全项不变）。
func TestServePoolAssembles(t *testing.T) {
	up1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(func() { up1.Close() })
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(func() { up2.Close() })
	h, closer, err := assembleServe(ServeOptions{
		Listen:    "127.0.0.1:8787",
		Upstreams: []string{up1.URL, up2.URL},
		LogOut:    io.Discard,
	})
	if err != nil {
		t.Fatalf("双上游应装配成功: %v", err)
	}
	_ = h
	defer func() { _ = closer.Close() }()
}
