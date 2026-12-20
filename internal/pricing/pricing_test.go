package pricing

// T2.4b 计价测试（验收 2：输入、输出、缓存读、5 分钟缓存写、1 小时缓存写五类各有
// 用例；另有缺失价格、零 usage、混合、改价重算、坏文件逐类）。金额的期望值全部
// 手算写成字面量（不由实现反推）；价格表的数字都是明显假值。

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// goodJSON 是合法价格表：五类单价互不相同（便于逐类归因），另有一个全 0 的模型。
const goodJSON = `{
  "currency": "CNY",
  "unit": "per_million_tokens",
  "models": {
    "m-five": {"input": 1, "output": 2, "cache_read": 3, "cache_write_5m": 4, "cache_write_1h": 5},
    "m-zero": {"input": 0, "output": 0, "cache_read": 0, "cache_write_5m": 0, "cache_write_1h": 0}
  }
}`

func mustParse(t *testing.T, src string) Table {
	t.Helper()
	tbl, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return tbl
}

// TestEstimate_FiveKinds（验收 2）：每类各一百万 token × 单价 1/2/3/4/5 → 金额恰为单价。
func TestEstimate_FiveKinds(t *testing.T) {
	tbl := mustParse(t, goodJSON)
	for _, tc := range []struct {
		name string
		tok  Tokens
		want float64
	}{
		{"输入", Tokens{Input: 1_000_000}, 1},
		{"输出", Tokens{Output: 1_000_000}, 2},
		{"缓存读", Tokens{CacheRead: 1_000_000}, 3},
		{"缓存写5m", Tokens{CacheWrite5m: 1_000_000}, 4},
		{"缓存写1h", Tokens{CacheWrite1h: 1_000_000}, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tbl.Estimate("m-five", tc.tok)
			if !ok || got != tc.want {
				t.Fatalf("Estimate = %v, %v（期望 %v, true）", got, ok, tc.want)
			}
		})
	}
}

// TestEstimate_Mixed：五类混合线性叠加，不足一百万按比例。
func TestEstimate_Mixed(t *testing.T) {
	tbl := mustParse(t, goodJSON)
	// 1000 输入 + 500 输出 + 200 缓存读 + 100 缓存写5m + 50 缓存写1h（单价 1/2/3/4/5）
	// = 0.001 + 0.001 + 0.0006 + 0.0004 + 0.00025 = 0.00325
	got, ok := tbl.Estimate("m-five", Tokens{Input: 1000, Output: 500, CacheRead: 200, CacheWrite5m: 100, CacheWrite1h: 50})
	if !ok || got != 0.00325 {
		t.Fatalf("混合 usage = %v, %v（期望 0.00325, true）", got, ok)
	}
	// 单价全 0 的模型：任何 usage 都可计价、金额 0（显式写 0 = 免费，不是缺价）
	got, ok = tbl.Estimate("m-zero", Tokens{Input: 9_999_999, Output: 9_999_999, CacheRead: 9_999_999})
	if !ok || got != 0 {
		t.Fatalf("全 0 单价 = %v, %v（期望 0, true）", got, ok)
	}
}

// TestEstimate_ZeroUsage：零 usage 且模型有价 → 0 且可计价（口径 5：按 0 计，不单列）。
func TestEstimate_ZeroUsage(t *testing.T) {
	got, ok := mustParse(t, goodJSON).Estimate("m-five", Tokens{})
	if !ok || got != 0 {
		t.Fatalf("零 usage = %v, %v（期望 0, true）", got, ok)
	}
}

// TestEstimate_MissingModel：模型不在表里 → ok=false、金额 0（无法计价，绝不猜）。
// 模型名精确匹配：大小写、首尾空白都不替用户纠正。
func TestEstimate_MissingModel(t *testing.T) {
	tbl := mustParse(t, goodJSON)
	for _, m := range []string{"m-six", "", "M-Five", "m-five ", "m-five\u200b"} {
		got, ok := tbl.Estimate(m, Tokens{Input: 1_000_000})
		if ok || got != 0 {
			t.Fatalf("模型 %q 不在表里：Estimate = %v, %v（期望 0, false）", m, got, ok)
		}
	}
	// 一个模型查不到不影响别的模型可计价
	if got, ok := tbl.Estimate("m-five", Tokens{Output: 1_000_000}); !ok || got != 2 {
		t.Fatalf("有价模型受牵连：%v, %v", got, ok)
	}
}

// TestEstimate_Rounding：金额四舍五入到 1e-6（0.6 进位、0.4 舍去；避开恰好一半的浮点边界）。
func TestEstimate_Rounding(t *testing.T) {
	tbl := mustParse(t, `{"currency":"USD","unit":"per_million_tokens","models":{"m":{
		"input":0.6,"output":0.4,"cache_read":0,"cache_write_5m":0,"cache_write_1h":0}}}`)
	if got, _ := tbl.Estimate("m", Tokens{Input: 1}); got != 0.000001 {
		t.Fatalf("0.0000006 应进位为 0.000001，实际 %v", got)
	}
	if got, _ := tbl.Estimate("m", Tokens{Output: 1}); got != 0 {
		t.Fatalf("0.0000004 应舍为 0，实际 %v", got)
	}
}

// TestEstimate_NegativeTokens：负 token 数按 0 计（协议层同款口径：负用量是无意义输入），
// 绝不产生负金额。
func TestEstimate_NegativeTokens(t *testing.T) {
	got, ok := mustParse(t, goodJSON).Estimate("m-five", Tokens{Input: -5_000_000, Output: 1_000_000})
	if !ok || got != 2 {
		t.Fatalf("负 token = %v, %v（期望 2, true）", got, ok)
	}
}

// TestEstimate_Reprice：改价后重算——同一份 usage 在改了 output 单价的表下金额随之变化
// （库里只存 token，金额查询时算）。
func TestEstimate_Reprice(t *testing.T) {
	tok := Tokens{Input: 1_000_000, Output: 1_000_000}
	before, _ := mustParse(t, goodJSON).Estimate("m-five", tok)
	after, _ := mustParse(t, strings.Replace(goodJSON, `"output": 2`, `"output": 7`, 1)).Estimate("m-five", tok)
	if before != 3 || after != 8 {
		t.Fatalf("改价重算：改前 %v（期望 3）、改后 %v（期望 8）", before, after)
	}
}

// TestLoad_OK：从文件加载；币种大小写归一为大写；UTF-8 BOM 不碍事（Windows 编辑器常加）。
func TestLoad_OK(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prices.json")
	if err := os.WriteFile(path, []byte(goodJSON), 0o600); err != nil {
		t.Fatalf("写价格表: %v", err)
	}
	tbl, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if tbl.Currency != "CNY" || len(tbl.Models) != 2 ||
		tbl.Models["m-five"] != (Model{Input: 1, Output: 2, CacheRead: 3, CacheWrite5m: 4, CacheWrite1h: 5}) {
		t.Fatalf("加载结果不符: %+v", tbl)
	}
	lower, err := Parse([]byte(strings.Replace(goodJSON, `"CNY"`, `"cny"`, 1)))
	if err != nil || lower.Currency != "CNY" {
		t.Fatalf("小写币种应归一为大写: %+v, %v", lower, err)
	}
	withBOM, err := Parse([]byte("\xef\xbb\xbf" + goodJSON))
	if err != nil || len(withBOM.Models) != 2 {
		t.Fatalf("带 BOM 的价格表应可加载: %v", err)
	}
}

// TestLoad_MissingFile：文件缺失 → 错误含路径，且可用 os.ErrNotExist 判断。
func TestLoad_MissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nope.json")
	_, err := Load(path)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "nope.json") {
		t.Fatalf("缺失文件应报含路径的 ErrNotExist，实际 %v", err)
	}
}

// okModel 是一个合法的模型条目（五类齐全）。
const okModel = `{"input":1,"output":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}`

// doc 拼出一份顶层结构完整的价格表（models 原样嵌入）。
func doc(currency, unit, models string) string {
	return `{"currency":` + currency + `,"unit":` + unit + `,"models":{` + models + `}}`
}

// TestParse_BadFiles：坏文件逐类——每类都报错，且错误指出哪一处（顶层键 / 哪个模型哪个
// 字段）；出错时不返回半份可用的表。
func TestParse_BadFiles(t *testing.T) {
	with := func(m string) string { return doc(`"CNY"`, `"per_million_tokens"`, `"m":`+m) }
	cases := []struct {
		name    string
		src     string
		entry   bool // true：src 是单个模型条目，包进一份合法的顶层
		wantErr string
	}{
		{"不是JSON", `{"currency":`, "unexpected end"},
		{"顶层是数组", `[1,2]`, "cannot unmarshal array"},
		{"顶层值后有多余内容", goodJSON + ` {}`, "多余内容"},
		{"不是JSON", `{"currency":`, false, "unexpected end"},
		{"顶层是数组", `[1,2]`, false, "cannot unmarshal array"},
		{"顶层值后有多余内容", goodJSON + ` {}`, false, "多余内容"},
		{"缺currency", `{"unit":"per_million_tokens","models":{"m":` + okModel + `}}`, false, "currency"},
		{"currency两位", doc(`"CN"`, `"per_million_tokens"`, `"m":`+okModel), false, "currency"},
		{"currency四位", doc(`"CNYX"`, `"per_million_tokens"`, `"m":`+okModel), false, "currency"},
		{"currency含数字", doc(`"12Y"`, `"per_million_tokens"`, `"m":`+okModel), false, "currency"},
		{"缺unit", `{"currency":"CNY","models":{"m":` + okModel + `}}`, false, "unit"},
		{"unit按千", doc(`"CNY"`, `"per_thousand_tokens"`, `"m":`+okModel), false, "unit"},
		{"缺models", `{"currency":"CNY","unit":"per_million_tokens"}`, false, "models"},
		{"models为空", doc(`"CNY"`, `"per_million_tokens"`, ``), false, "models"},
		{"模型名为空", doc(`"CNY"`, `"per_million_tokens"`, `"":`+okModel), false, "模型名为空"},
		{"模型条目不是对象", `[1]`, true, `模型 "m"`},
		{"缺input", `{"output":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}`, true, `缺字段 "input"`},
		{"缺output", `{"input":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}`, true, `缺字段 "output"`},
		{"缺cache_read", `{"input":1,"output":1,"cache_write_5m":1,"cache_write_1h":1}`, true, `缺字段 "cache_read"`},
		{"缺cache_write_5m", `{"input":1,"output":1,"cache_read":1,"cache_write_1h":1}`, true, `缺字段 "cache_write_5m"`},
		{"缺cache_write_1h", `{"input":1,"output":1,"cache_read":1,"cache_write_5m":1}`, true, `缺字段 "cache_write_1h"`},
		{"价格为null视同缺", `{"input":null,"output":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}`, true, `缺字段 "input"`},
		{"input为负", `{"input":-1,"output":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}`, true, `"input"`},
		{"output为负", `{"input":1,"output":-0.5,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}`, true, `"output"`},
		{"cache_read为负", `{"input":1,"output":1,"cache_read":-9,"cache_write_5m":1,"cache_write_1h":1}`, true, `"cache_read"`},
		{"cache_write_5m为负", `{"input":1,"output":1,"cache_read":1,"cache_write_5m":-2,"cache_write_1h":1}`, true, `"cache_write_5m"`},
		{"cache_write_1h为负", `{"input":1,"output":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":-3}`, true, `"cache_write_1h"`},
		{"模型级键拼错", `{"input":1,"output":1,"cach_read":1,"cache_write_5m":1,"cache_write_1h":1}`, true, `模型 "m"`},
		{"模型级键拼错2", `{"input":1,"output":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1,"discount":0.9}`, true, "discount"},
		{"价格是字符串", `{"input":"1","output":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}`, true, "cannot unmarshal string"},
		{"价格是布尔", `{"input":true,"output":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}`, true, "cannot unmarshal bool"},
		{"价格溢出", `{"input":1e400,"output":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}`, true, "cannot unmarshal number"},
		{"价格NaN不是JSON", `{"input":NaN,"output":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}`, true, "invalid character"},
		{"顶层键拼错", `{"currency":"CNY","unit":"per_million_tokens","modles":{"m":` + okModel + `}}`, false, "models"},
		{"顶层多余键", `{"currency":"CNY","unit":"per_million_tokens","models":{"m":` + okModel + `},"note":"x"}`, false, "note"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := tc.src
			if tc.entry {
				src = with(tc.src)
			}
			tbl, err := Parse([]byte(src))
			if err == nil {
				t.Fatalf("坏文件应报错:\n%s", src)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("错误应含 %q，实际 %v", tc.wantErr, err)
			}
			if tbl.Models != nil {
				t.Fatalf("出错时不应返回可用的表，实际 %+v", tbl)
			}
		})
	}
}

// TestKindNamesContract：五类 token 的键名与顺序是 Tokens / Model / 价格表 JSON 三处的
// 共同契约——任一处字段顺序改动而没同步，这里立刻红。
func TestKindNamesContract(t *testing.T) {
	names := kindNames()
	typ := reflect.TypeOf(modelJSON{})
	for i, name := range names {
		if got := typ.Field(i).Tag.Get("json"); got != name {
			t.Errorf("modelJSON 第 %d 个字段的 json 标签 %q ≠ 键名 %q", i, got, name)
		}
	}
	if len(names) != 5 {
		t.Fatalf("五类 token，实际 %d", len(names))
	}
	// values() 的顺序 = 键名顺序：用 1/2/3/4/5 的条目逐位对号
	var mj modelJSON
	if err := json.Unmarshal([]byte(`{"input":1,"output":2,"cache_read":3,"cache_write_5m":4,"cache_write_1h":5}`), &mj); err != nil {
		t.Fatalf("解码模型条目: %v", err)
	}
	for i, p := range mj.values() {
		if p == nil || *p != float64(i+1) {
			t.Fatalf("modelJSON.values()[%d] = %v（期望 %d）", i, p, i+1)
		}
	}
	m := Model{Input: 1, Output: 2, CacheRead: 3, CacheWrite5m: 4, CacheWrite1h: 5}
	for i, v := range m.values() {
		if v != float64(i+1) {
			t.Fatalf("Model.values()[%d] = %v（期望 %d）", i, v, i+1)
		}
	}
	tk := Tokens{Input: 1, Output: 2, CacheRead: 3, CacheWrite5m: 4, CacheWrite1h: 5}
	for i, v := range tk.values() {
		if v != int64(i+1) {
			t.Fatalf("Tokens.values()[%d] = %v（期望 %d）", i, v, i+1)
		}
	}
}

// FuzzParse：解析器类代码的 fuzz 目标（AGENTS 测试节）。任意字节——不 panic；解析成功的
// 表上，任意模型 × 任意 token 数：模型在表里 ⇒ 可计价、金额有限且非负；不在 ⇒ ok=false。
func FuzzParse(f *testing.F) {
	f.Add([]byte(goodJSON), "m-five", int64(1_000_000), int64(0), int64(0), int64(0), int64(0))
	f.Add([]byte(doc(`"cny"`, `"per_million_tokens"`, `"m":{"input":0.1,"output":0,"cache_read":0,"cache_write_5m":0,"cache_write_1h":0}`)),
		"m", int64(-1), int64(1), int64(2), int64(3), int64(4))
	f.Add([]byte(`{"models":{"":{"input":-1}}}`), "", int64(0), int64(0), int64(0), int64(0), int64(0))
	f.Add([]byte("\xff\xfe"), "x", int64(1), int64(1), int64(1), int64(1), int64(1))
	f.Add([]byte{}, "", int64(0), int64(0), int64(0), int64(0), int64(0))
	f.Fuzz(func(t *testing.T, data []byte, model string, a, b, c, d, e int64) {
		tbl, err := Parse(data)
		if err != nil {
			if tbl.Models != nil {
				t.Fatalf("出错时不应返回可用的表: %+v", tbl)
			}
			return
		}
		got, ok := tbl.Estimate(model, Tokens{Input: a, Output: b, CacheRead: c, CacheWrite5m: d, CacheWrite1h: e})
		_, inTable := tbl.Models[model]
		if ok != inTable {
			t.Fatalf("ok=%v 但模型在表里=%v（模型 %q）", ok, inTable, model)
		}
		if inTable && (math.IsNaN(got) || math.IsInf(got, 0) || got < 0) {
			t.Fatalf("金额应为有限非负数，实际 %v", got)
		}
	})
}
