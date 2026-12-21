package cachehealth

// T2.5b 红阶段：官方参数配置表（拍板口径 3：Go 数据表而非硬编码散数；02 验收 3：
// 复核并记录各家断点上限与价格倍率）。数值逐项对齐官方文档当日取证值——改值必
// 先复核官方文档并同步 facts.md 与本测试。

import (
	"strings"
	"testing"
	"time"
)

func TestOfficial(t *testing.T) {
	p := Official()
	if p.Name == "" || !strings.Contains(p.Source, "2026-12-21") {
		t.Fatalf("来源与核实日期必须注明: %+v", p)
	}
	if p.MaxBreakpoints != 4 {
		t.Fatalf("断点上限 = %d, want 4（显式与自动缓存共享额度）", p.MaxBreakpoints)
	}
	if p.TTL5m != 5*time.Minute || p.TTL1h != time.Hour {
		t.Fatalf("TTL 选项不符: 5m=%v 1h=%v", p.TTL5m, p.TTL1h)
	}
	if p.WritePrice5m != 1.25 || p.WritePrice1h != 2.0 || p.ReadPrice != 0.1 {
		t.Fatalf("价格倍率不符: 写5m=%v 写1h=%v 读=%v", p.WritePrice5m, p.WritePrice1h, p.ReadPrice)
	}
	if p.MinCacheablePrefix == "" {
		t.Fatalf("最小可缓存长度必须注明逐模型口径（官方表 512–4096，非单一值）")
	}
	if p.ReadPriceExceptions == "" {
		t.Fatalf("读价逐模型例外必须注明（官方脚注：0.05× / 0.025×）")
	}
}
