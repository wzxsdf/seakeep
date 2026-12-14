package cli

import (
	"bytes"
	"strings"
	"testing"

	"go.uber.org/goleak"
)

// TestMain 挂上 goleak：从骨架期就保证测试不留 goroutine，
// 后续所有包的 TestMain 都沿用这个模式（AGENTS.md：每个 goroutine 有明确退出路径）。
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func TestVersionStringNonEmpty(t *testing.T) {
	if versionString() == "" {
		t.Fatal("versionString() 不应为空")
	}
}

// TestNotImplementedSubcommands 锁住骨架期的诚实性：未实现的子命令必须显式报
// 「尚未实现」并指向计划任务，而不是静默成功。（mock 已于 T1.3 实现、serve 已于
// T1.7b 实现，先后移出本名单；历次修改因实现进度使测试前提失效，均在 PR 描述
// 单独披露。）
func TestNotImplementedSubcommands(t *testing.T) {
	for _, name := range []string{"chaos", "lab", "check", "agent"} {
		t.Run(name, func(t *testing.T) {
			root := NewRoot()
			root.SetOut(&bytes.Buffer{})
			root.SetErr(&bytes.Buffer{})
			root.SetArgs([]string{name})
			err := root.Execute()
			if err == nil {
				t.Fatalf("%s 尚未实现，应当返回错误", name)
			}
			if !strings.Contains(err.Error(), "尚未实现") {
				t.Fatalf("错误信息应说明尚未实现，得到：%v", err)
			}
		})
	}
}

func TestVersionFlag(t *testing.T) {
	root := NewRoot()
	out := &bytes.Buffer{}
	root.SetOut(out)
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"--version"})
	if err := root.Execute(); err != nil {
		t.Fatalf("--version 不应报错：%v", err)
	}
	if !strings.Contains(out.String(), "seakeep version") {
		t.Fatalf("--version 输出应包含版本信息，得到：%q", out.String())
	}
}
