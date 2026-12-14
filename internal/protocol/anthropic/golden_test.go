package anthropic

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wzxsdf/seakeep/internal/sse"
)

// TestGoldenSamplesParse 是 T1.8 验收 2：testdata/golden/ 下的每条 .sse 金样本
// （真实上游产出）经 sse.Decoder → NormalizeEvent → StreamAssembler 全量装配，
// 必须见到 message_stop 且零装配异常、usage 非零——金样本是解析器的回归基线，
// 解析器任何行为回归都必须在这里变红。目录无样本时跳过（T1.8 前的骨架状态）。
func TestGoldenSamplesParse(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "testdata", "golden", "*.sse"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) == 0 {
		t.Skip("testdata/golden 暂无 .sse 样本（T1.8 取证后入库）")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatalf("读样本: %v", err)
			}
			dec := sse.NewDecoder()
			a := NewStreamAssembler()
			feed := func(evs []sse.Event) {
				for _, ev := range evs {
					se, nerr := NormalizeEvent(ev)
					if nerr != nil {
						t.Errorf("NormalizeEvent(%q): %v", ev.Type, nerr)
						continue
					}
					a.Observe(se)
				}
			}
			evs, ferr := dec.Feed(raw)
			if ferr != nil {
				t.Fatalf("SSE 解析失败: %v", ferr)
			}
			feed(evs)
			rest, ferr := dec.Flush()
			if ferr != nil {
				t.Fatalf("Flush: %v", ferr)
			}
			feed(rest)

			sum := a.Finish()
			if sum.StopReason == "" {
				t.Error("stop_reason 为空——message_delta 未被装配")
			}
			if len(sum.Anomalies) != 0 {
				t.Errorf("装配异常（金样本必须是干净流）: %v", sum.Anomalies)
			}
			if sum.Usage.InputTokens == 0 || sum.Usage.OutputTokens == 0 {
				t.Errorf("usage 非零值缺失: %+v——事件未进入装配器", sum.Usage)
			}
			if len(sum.Blocks) == 0 {
				t.Error("无内容块——content_block 事件未装配")
			}
		})
	}
}
