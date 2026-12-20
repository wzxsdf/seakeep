package cli

// T2.4b：usage 的计价测试——有/无价格表、已计价/未计价混合、零 usage 的有价模型、改价重算、
// 坏文件报错且不输出半份结果、--prices 经 cobra 接线。价格与 usage 都是明显假值；金额的
// 期望值手算写成字面量。

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/hub/store"
	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// pricesJSON 是假价格表（CNY / 每百万 token）：只有 glm-5.3 有价。
const pricesJSON = `{"currency":"CNY","unit":"per_million_tokens","models":{"glm-5.3":{"input":2,"output":8,"cache_read":0.4,"cache_write_5m":2.5,"cache_write_1h":4}}}`

// cliUsageEv 构造带真实 usage 的事件（cliNow 往前 minutes 分钟，落在本日内）。
func cliUsageEv(reqID uint64, model string, status, minutes int, in, out, cr, cw5, cw1 int64) telemetry.Event {
	return telemetry.Event{
		Kind: telemetry.KindRequestDone, Time: cliNow.Add(-time.Duration(minutes) * time.Minute),
		ReqID: reqID, Method: "POST", Path: "/v1/messages", Model: model, Status: status,
		InputTokens: in, OutputTokens: out, CacheReadTokens: cr, CacheWrite5mTokens: cw5, CacheWrite1hTokens: cw1,
	}
}

// mixedFixture 是「已计价 / 未计价混合」样本（4 个请求，都在今日）：
//   - glm-5.3 ×2 有 usage：1M 输入 + 250k 输出 + 2.5M 缓存读 = 2 + 2 + 1 = 5；500k 输入 = 1
//   - other-model ×1：不在价格表 → 未计价
//   - glm-5.3 ×1 上游 5xx、无 usage：模型有价 → 按 0 计、计入已计价（口径 5）
func mixedFixture() []telemetry.Event {
	return []telemetry.Event{
		cliUsageEv(1, "glm-5.3", 200, 40, 1_000_000, 250_000, 2_500_000, 0, 0),
		cliUsageEv(2, "glm-5.3", 200, 30, 500_000, 0, 0, 0, 0),
		cliUsageEv(3, "other-model", 200, 20, 123, 0, 0, 0, 0),
		cliUsageEv(4, "glm-5.3", 500, 10, 0, 0, 0, 0, 0),
	}
}

// writePrices 把 body 写进临时目录的价格表文件，返回路径。
func writePrices(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "prices.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("写价格表: %v", err)
	}
	return path
}

// costJSON / modelCostJSON 镜像 --json 里追加的 cost 键（测试侧独立声明，钉住对外形状）。
type costJSON struct {
	Currency         string          `json:"currency"`
	EstimatedTotal   float64         `json:"estimated_total"`
	PricedRequests   int64           `json:"priced_requests"`
	UnpricedRequests int64           `json:"unpriced_requests"`
	ByModel          []modelCostJSON `json:"by_model"`
}

type modelCostJSON struct {
	Model           string   `json:"model"`
	EstimatedAmount *float64 `json:"estimated_amount"` // null = 模型不在价格表
	Priced          bool     `json:"priced"`
}

// runUsageJSON 以 --json 形态跑 usage 并解析：返回 T2.3/2.4b 的聚合键与 cost（无价格表为 nil）。
func runUsageJSON(t *testing.T, opts queryOpts) (store.Usage, *costJSON, string) {
	t.Helper()
	var out bytes.Buffer
	if err := runUsage(&out, opts, cliNow); err != nil {
		t.Fatalf("runUsage --json: %v", err)
	}
	var got struct {
		store.Usage
		Cost *costJSON `json:"cost"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("JSON 解析: %v\nraw=%s", err, out.String())
	}
	return got.Usage, got.Cost, out.String()
}

// TestUsageCmd_Prices_JSON：带价格表——T2.3 的键原样，追加五个 token 合计、by_model、cost。
func TestUsageCmd_Prices_JSON(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, mixedFixture())
	u, cost, _ := runUsageJSON(t, queryOpts{dataDir: dir, jsonOut: true, days: 1, prices: writePrices(t, pricesJSON)})

	// T2.3 的键不变
	if u.Requests != 4 || u.Failures != 1 {
		t.Fatalf("聚合不符: %+v", u)
	}
	// 追加：真实 token 合计（两行有 usage 的 glm-5.3 + other-model 的 123）
	if u.InputTokens != 1_500_123 || u.OutputTokens != 250_000 || u.CacheReadTokens != 2_500_000 ||
		u.CacheWrite5mTokens != 0 || u.CacheWrite1hTokens != 0 {
		t.Fatalf("真实 token 合计不符: %+v", u)
	}
	wantByModel := []store.UsageByModel{
		{Model: "glm-5.3", Requests: 3, InputTokens: 1_500_000, OutputTokens: 250_000, CacheReadTokens: 2_500_000},
		{Model: "other-model", Requests: 1, InputTokens: 123},
	}
	if !reflect.DeepEqual(u.ByModel, wantByModel) {
		t.Fatalf("by_model 不符:\n got %+v\nwant %+v", u.ByModel, wantByModel)
	}
	// 追加：cost——已计价 3（含零 usage 的失败请求）、未计价 1；不在表里的模型金额是 null 而非 0
	if cost == nil {
		t.Fatal("带价格表时 cost 不应为 null")
	}
	six := 6.0
	wantCost := costJSON{Currency: "CNY", EstimatedTotal: 6, PricedRequests: 3, UnpricedRequests: 1,
		ByModel: []modelCostJSON{
			{Model: "glm-5.3", EstimatedAmount: &six, Priced: true},
			{Model: "other-model", Priced: false},
		}}
	if !reflect.DeepEqual(*cost, wantCost) {
		t.Fatalf("cost 不符:\n got %+v\nwant %+v", *cost, wantCost)
	}
}

// TestUsageCmd_Prices_Table：表格追加「真实 tokens / 按模型 / 估算金额」，金额带币种，
// 未计价请求数与模型单列。
func TestUsageCmd_Prices_Table(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, mixedFixture())
	var out bytes.Buffer
	if err := runUsage(&out, queryOpts{dataDir: dir, days: 1, prices: writePrices(t, pricesJSON)}, cliNow); err != nil {
		t.Fatalf("runUsage 表格: %v", err)
	}
	s := out.String()
	for _, want := range []string{
		"真实 tokens", "1500123", "2500000",
		"按模型", "glm-5.3：3 请求", "other-model：1 请求",
		"估算金额", "6 CNY", "已计价 3 请求", "未计价 1 请求：other-model",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("表格输出缺 %q:\n%s", want, s)
		}
	}
}

// TestUsageCmd_NoPrices：不带 --prices → 只出真实 token；金额一行写明无法计价；
// --json 的 cost 为 null，token 合计与 by_model 照常给出。
func TestUsageCmd_NoPrices(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, mixedFixture())
	var out bytes.Buffer
	if err := runUsage(&out, queryOpts{dataDir: dir, days: 1}, cliNow); err != nil {
		t.Fatalf("runUsage 表格: %v", err)
	}
	s := out.String()
	for _, want := range []string{"真实 tokens", "按模型", "未提供价格表，无法计价", "--prices"} {
		if !strings.Contains(s, want) {
			t.Errorf("表格输出缺 %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "CNY") {
		t.Errorf("没有价格表时不应出现金额:\n%s", s)
	}

	var outJ bytes.Buffer
	if err := runUsage(&outJ, queryOpts{dataDir: dir, jsonOut: true, days: 1}, cliNow); err != nil {
		t.Fatalf("runUsage --json: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(outJ.Bytes(), &m); err != nil {
		t.Fatalf("JSON 解析: %v\nraw=%s", err, outJ.String())
	}
	if string(m["cost"]) != "null" {
		t.Fatalf("无价格表时 cost 应为 null，实际 %s", m["cost"])
	}
	for _, want := range []string{`"input_tokens":1500123`, `"cache_read_tokens":2500000`, `"by_model":[`} {
		if !strings.Contains(outJ.String(), want) {
			t.Errorf("--json 缺 %q:\n%s", want, outJ.String())
		}
	}
}

// TestUsageCmd_Reprice：改价后重跑即重算（库里只存 token，金额查询时算）。
func TestUsageCmd_Reprice(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, mixedFixture())
	path := writePrices(t, pricesJSON)
	_, cost, _ := runUsageJSON(t, queryOpts{dataDir: dir, jsonOut: true, days: 1, prices: path})
	if cost == nil || cost.EstimatedTotal != 6 {
		t.Fatalf("改价前应为 6，实际 %+v", cost)
	}
	// output 单价 8 → 16：250k 输出从 2 变 4，合计 6 → 8
	repriced := strings.Replace(pricesJSON, `"output":8`, `"output":16`, 1)
	if err := os.WriteFile(path, []byte(repriced), 0o600); err != nil {
		t.Fatalf("改价重写: %v", err)
	}
	_, cost, _ = runUsageJSON(t, queryOpts{dataDir: dir, jsonOut: true, days: 1, prices: path})
	if cost == nil || cost.EstimatedTotal != 8 {
		t.Fatalf("改价后应为 8，实际 %+v", cost)
	}
}

// TestUsageCmd_BadPricesFile：带 --prices 但文件缺失 / 非法 → 报错指出哪一处，且不输出
// 半份结果（主流程据此非零退出）。
func TestUsageCmd_BadPricesFile(t *testing.T) {
	dir := t.TempDir()
	seedCLIStore(t, dir, mixedFixture())
	okModel := `{"input":1,"output":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}`
	head := `{"currency":"CNY","unit":"per_million_tokens","models":{"glm-5.3":`
	for _, tc := range []struct{ name, body, wantErr string }{
		{"不是JSON", `{"currency":`, "价格表"},
		{"缺字段", head + strings.Replace(okModel, `"output":1,`, ``, 1) + `}}`, `模型 "glm-5.3"`},
		{"键拼错", head + strings.Replace(okModel, `"cache_read":1`, `"cach_read":1`, 1) + `}}`, "cach_read"},
		{"负价", head + strings.Replace(okModel, `"output":1`, `"output":-8`, 1) + `}}`, `"output"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := runUsage(&out, queryOpts{dataDir: dir, days: 1, prices: writePrices(t, tc.body)}, cliNow)
			if err == nil {
				t.Fatal("坏价格表应报错")
			}
			if !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "prices.json") {
				t.Fatalf("错误应含 %q 与文件名，实际 %v", tc.wantErr, err)
			}
			if out.Len() != 0 {
				t.Fatalf("报错时不应有输出:\n%s", out.String())
			}
		})
	}

	// 文件缺失：错误含路径、可按 os.ErrNotExist 判断
	missing := filepath.Join(t.TempDir(), "nope.json")
	var out bytes.Buffer
	err := runUsage(&out, queryOpts{dataDir: dir, days: 1, prices: missing}, cliNow)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "nope.json") {
		t.Fatalf("缺失文件应报含路径的 ErrNotExist，实际 %v", err)
	}
	// 经 cobra 执行同样返回错误（RunE 不吞）
	var outC bytes.Buffer
	if err := execSub(t, newUsageCmd(), &outC, "--data-dir", dir, "--prices", missing); err == nil {
		t.Fatal("经 cobra 执行：缺失的价格表应报错")
	}
}

// TestUsageCmd_PricesFlag：--prices 经 cobra 接线（flag 注册、StringVar 绑定、缺省为空）。
func TestUsageCmd_PricesFlag(t *testing.T) {
	if newUsageCmd().Flags().Lookup("prices") == nil {
		t.Fatal("--prices 未注册")
	}
	dir := t.TempDir()
	seedCLIStore(t, dir, mixedFixture())
	var out bytes.Buffer
	// 经 cobra 时窗口取真实「今天」，样本行未必在窗内——这里只验接线：价格表被加载、金额行出现
	if err := execSub(t, newUsageCmd(), &out, "--data-dir", dir, "--prices", writePrices(t, pricesJSON)); err != nil {
		t.Fatalf("usage --prices: %v", err)
	}
	if !strings.Contains(out.String(), "CNY") || !strings.Contains(out.String(), "估算金额") {
		t.Fatalf("带 --prices 的表格应含金额行:\n%s", out.String())
	}
}
