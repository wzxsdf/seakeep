package telemetry

// T2.5a：Event 的分层身份哈希字段（结构哈希，ADR-0009；序列封顶前 256 项 + Total
// 计数）。零值语义 =「无信息」，绝不解读为「无变化」——消费方 cachehealth 按此判定。

import (
	"testing"
)

func TestEventLayerFields(t *testing.T) {
	e := Event{
		SystemHashes:  []string{"0123456789abcdef"},
		SystemTotal:   1,
		MessageHashes: []string{"aa", "bb"},
		MessageTotal:  2,
	}
	if e.SystemTotal != 1 || len(e.SystemHashes) != 1 {
		t.Fatalf("System 字段不符: %+v", e.SystemHashes)
	}
	if e.ToolsTotal != 0 || e.ToolsHashes != nil {
		t.Fatalf("未填的 Tools 字段应为零值: %+v", e.ToolsHashes)
	}
	if len(e.MessageHashes) != 2 || e.MessageTotal != 2 {
		t.Fatalf("Messages 字段不符: %+v", e.MessageHashes)
	}
	var zero Event
	if zero.SystemHashes != nil || zero.SystemTotal != 0 ||
		zero.ToolsHashes != nil || zero.ToolsTotal != 0 ||
		zero.MessageHashes != nil || zero.MessageTotal != 0 {
		t.Fatalf("零值 Event 的分层字段应全零: %+v", zero)
	}
}
