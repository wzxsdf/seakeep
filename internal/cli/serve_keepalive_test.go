package cli

import (
	"testing"
	"time"
)

// ---- T3.3b：serve 侧保活配置（口径 6）----

func TestServeKeepaliveFlag(t *testing.T) {
	cmd := newServeCmd()
	if err := cmd.ParseFlags([]string{"--keepalive-gap", "50s"}); err != nil {
		t.Fatalf("ParseFlags: %v（T3.3b 应新增 --keepalive-gap）", err)
	}
	got, err := cmd.Flags().GetDuration("keepalive-gap")
	if err != nil || got != 50*time.Second {
		t.Fatalf("--keepalive-gap 解析 = %v (err=%v), want 50s", got, err)
	}
}
