package pricing

// 价格表的加载、校验与估算（T2.4b）。口径（任务包待拍板五项，人已确认）：
//   - 价格 JSON 由用户编辑，二进制不内置任何厂商价格；
//   - 单位只认「每百万 token」，五类单价必填（不适用显式写 0），未知键拒绝；
//   - 金额在查询时算（库里只存 token，改价后重跑即重算），四舍五入到 1e-6；
//   - 模型不在表里 = 无法计价（ok=false），绝不猜一个数。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
)

// unitPerMillion 是价格表 unit 字段的唯一合法值——单位写进文件、只认一种：防「按千
// token 报的价」被静默放大一千倍。
const unitPerMillion = "per_million_tokens"

// tokensPerUnit 是单价的计量单位：每百万 token。
const tokensPerUnit = 1_000_000

// Tokens 是一组真实 usage（五类 token 的条数；与 requests 表的 usage 列同名）。
type Tokens struct {
	Input        int64 // 未命中缓存的输入
	Output       int64
	CacheRead    int64
	CacheWrite5m int64 // 5 分钟 TTL 的缓存写
	CacheWrite1h int64 // 1 小时 TTL 的缓存写
}

// Model 是一个模型的五类单价（每百万 token；币种见 Table.Currency）。
type Model struct {
	Input        float64
	Output       float64
	CacheRead    float64
	CacheWrite5m float64
	CacheWrite1h float64
}

// Table 是一份加载好的价格表——只能经 Load / Parse 得到，五类齐全、单价非负由那里保证。
type Table struct {
	Currency string           // ISO 4217 形状的三字母码（大写归一；不查表、不换算）
	Models   map[string]Model // 键是模型名，精确匹配（大小写、空白都不替用户纠正）
}

// kindNames 是五类 token 在价格表里的键名（下标即 Tokens / Model 的字段顺序；
// TestKindNamesContract 钉住三处同序）。
func kindNames() [5]string {
	return [5]string{"input", "output", "cache_read", "cache_write_5m", "cache_write_1h"}
}

func (t Tokens) values() [5]int64 {
	return [5]int64{t.Input, t.Output, t.CacheRead, t.CacheWrite5m, t.CacheWrite1h}
}

func (m Model) values() [5]float64 {
	return [5]float64{m.Input, m.Output, m.CacheRead, m.CacheWrite5m, m.CacheWrite1h}
}

func modelFromValues(v [5]float64) Model {
	return Model{Input: v[0], Output: v[1], CacheRead: v[2], CacheWrite5m: v[3], CacheWrite1h: v[4]}
}

// Estimate 按价格表估算一组 token 的金额（四舍五入到 1e-6）。model 不在表里 → ok=false、
// 金额 0：无法计价，由调用方如实报告，不按 0 计、不找相近的模型名。负 token 数按 0 计
// （协议层同款口径：负用量是无意义输入）。
func (t Table) Estimate(model string, tok Tokens) (amount float64, ok bool) {
	p, ok := t.Models[model]
	if !ok {
		return 0, false
	}
	prices, counts := p.values(), tok.values()
	var raw float64
	for i, n := range counts {
		raw += float64(max(n, 0)) * prices[i]
	}
	return math.Round(raw/tokensPerUnit*1e6) / 1e6, true
}

// Load 读取并解析 path 处的价格表（UTF-8，可带 BOM）。文件缺失的错误包 os.ErrNotExist。
func Load(path string) (Table, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Table{}, fmt.Errorf("pricing: 读价格表 %s: %w", path, err)
	}
	tbl, err := parse(data)
	if err != nil {
		return Table{}, fmt.Errorf("pricing: 价格表 %s: %w", path, err)
	}
	return tbl, nil
}

// Parse 解析并严格校验一份价格表（格式见包文档）。任何一处不对都报错并指出在哪
// （顶层键 / 哪个模型哪个字段），且不返回半份可用的表。
func Parse(data []byte) (Table, error) {
	tbl, err := parse(data)
	if err != nil {
		return Table{}, fmt.Errorf("pricing: %w", err)
	}
	return tbl, nil
}

func parse(data []byte) (Table, error) {
	// UTF-8 BOM：Windows 编辑器常在文件头加，不是内容
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var doc struct {
		Currency string                     `json:"currency"`
		Unit     string                     `json:"unit"`
		Models   map[string]json.RawMessage `json:"models"` // 逐个模型单独解码：错误能报出模型名
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // 拼错的顶层键不能被静默忽略
	if err := dec.Decode(&doc); err != nil {
		return Table{}, fmt.Errorf("顶层: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Table{}, errors.New("顶层值之后还有多余内容")
	}
	// currency：ISO 4217 的形状校验（三位 ASCII 字母），不查表、不换算
	cur := strings.ToUpper(doc.Currency)
	valid := len(cur) == 3
	for _, c := range cur {
		if c < 'A' || c > 'Z' {
			valid = false
		}
	}
	if !valid {
		return Table{}, fmt.Errorf("currency 须为三位字母（ISO 4217 形状，如 CNY），实际 %q", doc.Currency)
	}
	if doc.Unit != unitPerMillion {
		return Table{}, fmt.Errorf("unit 只认 %q，实际 %q", unitPerMillion, doc.Unit)
	}
	if len(doc.Models) == 0 {
		return Table{}, errors.New(`缺 "models" 或其内没有任何模型`)
	}
	models := make(map[string]Model, len(doc.Models))
	for name, raw := range doc.Models {
		m, err := parseModel(name, raw)
		if err != nil {
			return Table{}, err
		}
		models[name] = m
	}
	return Table{Currency: cur, Models: models}, nil
}

// modelJSON 是价格表里一个模型条目的解码形状：指针字段区分「缺键 / null」与「显式 0」——
// 五类必填，缺项不能被当成免费。
type modelJSON struct {
	Input        *float64 `json:"input"`
	Output       *float64 `json:"output"`
	CacheRead    *float64 `json:"cache_read"`
	CacheWrite5m *float64 `json:"cache_write_5m"`
	CacheWrite1h *float64 `json:"cache_write_1h"`
}

func (mj modelJSON) values() [5]*float64 {
	return [5]*float64{mj.Input, mj.Output, mj.CacheRead, mj.CacheWrite5m, mj.CacheWrite1h}
}

// parseModel 解码并校验一个模型条目：五类齐全、非负。NaN / Inf / 溢出的数字 encoding/json
// 自己就拒绝（UnmarshalTypeError），这里不必再查。
func parseModel(name string, raw json.RawMessage) (Model, error) {
	if name == "" {
		return Model{}, errors.New("有模型名为空的条目")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // 拼错的键（cach_read）不能被静默按 0 计价
	var mj modelJSON
	if err := dec.Decode(&mj); err != nil {
		return Model{}, fmt.Errorf("模型 %q: %w", name, err)
	}
	var vals [5]float64
	names, fields := kindNames(), mj.values()
	for i, p := range fields {
		switch {
		case p == nil:
			return Model{}, fmt.Errorf("模型 %q: 缺字段 %q（不适用请显式写 0）", name, names[i])
		case *p < 0:
			return Model{}, fmt.Errorf("模型 %q: 字段 %q 须为非负数，实际 %v", name, names[i], *p)
		}
		vals[i] = *p
	}
	return modelFromValues(vals), nil
}
