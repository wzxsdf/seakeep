package cli

// T2.5b：逐轮输出的归因提示——表格「提示」列与 --json turns[].hint（无提示为
// null，不出误导性的空串）。固定时钟 + 临时库（cache_cli_test 同款）。

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// hintTimelineJSON 是带提示的逐轮输出镜像（hint 键只在此测试断言）。
type hintTimelineJSON struct {
	Session string         `json:"session"`
	Turns   []hintTurnJSON `json:"turns"`
}

type hintTurnJSON struct {
	ID     int64       `json:"id"`
	Status int64       `json:"status"`
	Diff   diffJSON    `json:"diff"`
	Hint   *hintMirror `json:"hint"`
}

// hintMirror 是 hint 键的镜像（与实现的 hintBody 区名——测试自己解析）。
type hintMirror struct {
	Expired bool   `json:"expired"`
	TTL     string `json:"ttl"`
}

func hintFixture() []telemetry.Event {
	s1 := []string{"sys1"}
	t1 := []string{"tool-a"}
	m1 := []string{"m1", "m2"}
	m2 := []string{"m1", "m2", "m3"}
	base := cliNow.Add(-4 * time.Hour)
	return []telemetry.Event{
		// t1：写 5m 缓存（基线轮）
		cliTurnEv(1, "sess-hint", base, 200, 500, 10, 0, 500, 0, s1, t1, m1),
		// t2：纯追加，距 t1 十分钟（> 5m TTL，t1 写过 5m）→ 疑似过期
		cliTurnEv(2, "sess-hint", base.Add(10*time.Minute), 200, 500, 10, 500, 500, 0, s1, t1, m2),
		// t3：纯追加，距 t2 一分钟，t2 写过（5m）但未超 TTL → 不提示
		cliTurnEv(3, "sess-hint", base.Add(11*time.Minute), 200, 100, 5, 400, 0, 0, s1, t1, []string{"m1", "m2", "m3", "m4"}),
	}
}

func TestCacheCmd_SessionHintJSON(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, hintFixture())
	var buf bytes.Buffer
	opts := queryOpts{dataDir: dir, days: 1, jsonOut: true, session: "sess-hint"}
	if err := runCache(&buf, opts, cliNow); err != nil {
		t.Fatalf("runCache: %v", err)
	}
	var out hintTimelineJSON
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("解析逐轮 JSON: %v\n原始输出: %s", err, buf.String())
	}
	if len(out.Turns) != 3 {
		t.Fatalf("应 3 轮: %d", len(out.Turns))
	}
	if out.Turns[0].Hint != nil {
		t.Fatalf("首轮不应有提示: %+v", out.Turns[0].Hint)
	}
	if out.Turns[1].Hint == nil || !out.Turns[1].Hint.Expired || out.Turns[1].Hint.TTL != "5m" {
		t.Fatalf("t2 应疑似过期（TTL 5m）: %+v", out.Turns[1].Hint)
	}
	if out.Turns[2].Hint != nil {
		t.Fatalf("t3 间隔未超 TTL 不应提示: %+v", out.Turns[2].Hint)
	}
}

func TestCacheCmd_SessionHintTable(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, hintFixture())
	var buf bytes.Buffer
	opts := queryOpts{dataDir: dir, days: 1, session: "sess-hint"}
	if err := runCache(&buf, opts, cliNow); err != nil {
		t.Fatalf("runCache: %v", err)
	}
	for _, want := range []string{"提示", "疑似过期", "5 分钟"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("逐轮表格缺 %q:\n%s", want, buf.String())
		}
	}
}
