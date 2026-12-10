package cli

import (
	"path/filepath"
	"testing"
)

// TestMockCmdBadScript mock 子命令在脚本缺失时报错退出（服务端行为由
// internal/mock 的测试覆盖，这里只钉住 CLI 层的参数与加载错误路径）。
func TestMockCmdBadScript(t *testing.T) {
	cmd := newMockCmd()
	cmd.SetArgs([]string{"--script", filepath.Join(t.TempDir(), "absent.yaml")})
	cmd.SetOut(nil)
	cmd.SetErr(nil)
	if err := cmd.Execute(); err == nil {
		t.Fatalf("脚本不存在应报错")
	}
}

// TestMockCmdRequiresScript 未提供 --script 应报错。
func TestMockCmdRequiresScript(t *testing.T) {
	cmd := newMockCmd()
	cmd.SetArgs([]string{})
	cmd.SetOut(nil)
	cmd.SetErr(nil)
	if err := cmd.Execute(); err == nil {
		t.Fatalf("缺少 --script 应报错")
	}
}
