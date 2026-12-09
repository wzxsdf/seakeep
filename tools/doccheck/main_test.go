package main

import "testing"

// TestGithubSlug 锁住锚点计算规则。这些用例直接来自本仓库真实标题，
// 任何一条改坏都会让 docs 里的链接检查开始误报/漏报。
func TestGithubSlug(t *testing.T) {
	cases := []struct{ in, want string }{
		{"任务生命周期", "任务生命周期"},
		{"4. 任务生命周期", "4-任务生命周期"},
		{"8. 裁剪线", "8-裁剪线"},
		{"10. 启动指令", "10-启动指令"},
		{"Go 1.27", "go-127"},
		{"§16 事实基线与待复核清单", "16-事实基线与待复核清单"},
		{"契约（C1–C14）", "契约c1c14"},
		{"Unified Event Model", "unified-event-model"},
	}
	for _, c := range cases {
		if got := githubSlug(c.in); got != c.want {
			t.Errorf("githubSlug(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestHeadingSlugsDedup(t *testing.T) {
	data := []byte("# 背景\n\n## 使用\n\n## 使用\n\n## 使用\n")
	got := headingSlugs(data)
	for _, key := range []string{"背景", "使用", "使用-1", "使用-2"} {
		if got[key] == 0 {
			t.Errorf("缺少锚点 %q，实际集合：%v", key, got)
		}
	}
}

func TestStripInline(t *testing.T) {
	if got := stripInline("读 [`AGENTS.md`](../AGENTS.md) 的 **契约**"); got != "读 AGENTS.md 的 **契约**" {
		t.Errorf("stripInline 结果不符合预期：%q", got)
	}
}
