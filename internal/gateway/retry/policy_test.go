package retry

import (
	"net/http"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

func ptr(b bool) *bool { return &b }

// 固定时刻：HTTP 日期形态的 retry-after 需要 now 才能换算成时长（01 §6.4）。
var factsNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func headerOf(kv map[string]string) http.Header {
	if kv == nil {
		return nil
	}
	h := make(http.Header, len(kv))
	for k, v := range kv {
		h.Set(k, v)
	}
	return h
}

// §6.4 分类表逐行经 FactsFromResponse——实现委托 anthropic.ClassifyResponse（T1.2a 已合并），
// 本测试钉住「委托」这一事实源选择，防止 retry 里长出第二套分类逻辑。
func TestFactsFromResponseClassRows(t *testing.T) {
	betaBody := `{"type":"error","error":{"type":"invalid_request_error","message":"beta feature not enabled for this model"}}`
	overrunBody := `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 250000 tokens > 200000"}}`
	cases := []struct {
		name      string
		status    int
		header    map[string]string
		body      string
		wantClass anthropic.Class
	}{
		{"传输失败（建连/首事件超时/重置）", 0, nil, "", anthropic.ClassTransient},
		{"408", 408, nil, "", anthropic.ClassTransient},
		{"500", 500, nil, "", anthropic.ClassTransient},
		{"501（表外 5xx 保守归 Transient）", 501, nil, "", anthropic.ClassTransient},
		{"502", 502, nil, "", anthropic.ClassTransient},
		{"503", 503, nil, "", anthropic.ClassTransient},
		{"504", 504, nil, "", anthropic.ClassTransient},
		{"429 无额度头 → Throttle", 429, nil, "", anthropic.ClassThrottle},
		{"429 带 unified 额度头 → Quota", 429, map[string]string{"Anthropic-Ratelimit-Unified-Remaining": "0"}, "", anthropic.ClassQuota},
		{"529 overloaded → Capacity", 529, nil, "", anthropic.ClassCapacity},
		{"400 指名 beta → Capability", 400, nil, betaBody, anthropic.ClassCapability},
		{"400 上下文超限 → Fatal", 400, nil, overrunBody, anthropic.ClassFatal},
		{"401", 401, nil, "", anthropic.ClassAuth},
		{"403", 403, nil, "", anthropic.ClassAuth},
		{"404", 404, nil, "", anthropic.ClassFatal},
		{"413", 413, nil, "", anthropic.ClassFatal},
		{"409（表外 4xx 保守归 Fatal）", 409, nil, "", anthropic.ClassFatal},
	}
	for _, c := range cases {
		f := FactsFromResponse(c.status, headerOf(c.header), []byte(c.body), factsNow)
		if f.Class != c.wantClass {
			t.Fatalf("%s: Class = %q, want %q", c.name, f.Class, c.wantClass)
		}
	}
}

// Retry-After-Ms（Anthropic 自有头）/ Retry-After（秒数、HTTP 日期）都要解析（01 §5 facts）；
// now 注入，日期已过期视为零等待——与 anthropic.RetryAfter 同一套实现。
func TestFactsFromResponseRetryAfter(t *testing.T) {
	cases := []struct {
		name   string
		header map[string]string
		want   time.Duration
	}{
		{"Retry-After-Ms 毫秒优先", map[string]string{"Retry-After-Ms": "1500", "Retry-After": "99"}, 1500 * time.Millisecond},
		{"Retry-After 秒数", map[string]string{"Retry-After": "3"}, 3 * time.Second},
		{"Retry-After HTTP 日期", map[string]string{"Retry-After": factsNow.Add(10 * time.Second).Format(http.TimeFormat)}, 10 * time.Second},
		{"日期已过期 → 0", map[string]string{"Retry-After": factsNow.Add(-10 * time.Second).Format(http.TimeFormat)}, 0},
		{"负毫秒（畸形）→ 0", map[string]string{"Retry-After-Ms": "-5"}, 0},
		{"非合法值 → 0", map[string]string{"Retry-After": "soon"}, 0},
		{"无头 → 0", nil, 0},
	}
	for _, c := range cases {
		f := FactsFromResponse(429, headerOf(c.header), nil, factsNow)
		if f.RetryAfter != c.want {
			t.Fatalf("%s: RetryAfter = %v, want %v", c.name, f.RetryAfter, c.want)
		}
	}
}

// x-should-retry 三态：true/false 显式覆盖；缺失或非法值 = nil（交给类别默认规则，不猜）。
func TestFactsFromResponseShouldRetryTriState(t *testing.T) {
	h := headerOf(map[string]string{"X-Should-Retry": "true"})
	if f := FactsFromResponse(429, h, nil, factsNow); f.ShouldRetry == nil || !*f.ShouldRetry {
		t.Fatalf("x-should-retry: true 应得显式 true, got %v", f.ShouldRetry)
	}
	h = headerOf(map[string]string{"X-Should-Retry": "false"})
	if f := FactsFromResponse(429, h, nil, factsNow); f.ShouldRetry == nil || *f.ShouldRetry {
		t.Fatalf("x-should-retry: false 应得显式 false, got %v", f.ShouldRetry)
	}
	h = headerOf(map[string]string{"X-Should-Retry": "TRUE"})
	if f := FactsFromResponse(429, h, nil, factsNow); f.ShouldRetry == nil || !*f.ShouldRetry {
		t.Fatalf("ParseBool 接受大写 TRUE, got %v", f.ShouldRetry)
	}
	if f := FactsFromResponse(429, nil, nil, factsNow); f.ShouldRetry != nil {
		t.Fatalf("头缺失应得 nil（三态）, got %v", *f.ShouldRetry)
	}
	h = headerOf(map[string]string{"X-Should-Retry": "yes"})
	if f := FactsFromResponse(429, h, nil, factsNow); f.ShouldRetry != nil {
		t.Fatalf("非法值不应猜测, got %v", *f.ShouldRetry)
	}
}

// newPolicy：默认参数 + 假时钟 + 恒 0 随机源（Wait = max(0, RetryAfter) 的确定性剧本）。
func newPolicy(t *testing.T, mutate func(*Config)) *Policy {
	t.Helper()
	cfg := Defaults()
	cfg.Clock = testutil.NewFakeClock(factsNow)
	cfg.Rand = testutil.NewSeqRand(0)
	if mutate != nil {
		mutate(&cfg)
	}
	p, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p
}

// §6.4 的「类别 → 网关动作」列：可重试集合 {Transient, Throttle, Capacity}；
// Quota 不空等但提示换上游；其余原样透传。SwitchUpstream 只对 Transient/Quota 置位（拍板口径 5）。
func TestDecideClassActions(t *testing.T) {
	cases := []struct {
		name       string
		class      anthropic.Class
		wantRetry  bool
		wantSwitch bool
		wantStop   StopReason
	}{
		{"Transient 重试且提示换上游", anthropic.ClassTransient, true, true, ""},
		{"Throttle 退避后重试", anthropic.ClassThrottle, true, false, ""},
		{"Capacity 退避后重试", anthropic.ClassCapacity, true, false, ""},
		{"Quota 不空等、提示换上游", anthropic.ClassQuota, false, true, StopClassFinal},
		{"Capability 原样透传", anthropic.ClassCapability, false, false, StopClassFinal},
		{"Auth 不重试", anthropic.ClassAuth, false, false, StopClassFinal},
		{"Fatal 原样透传", anthropic.ClassFatal, false, false, StopClassFinal},
		{"ClassNone 防御性不重试", anthropic.ClassNone, false, false, StopClassFinal},
	}
	for _, c := range cases {
		p := newPolicy(t, nil)
		d := p.Decide(Facts{Class: c.class})
		if d.Retry != c.wantRetry || d.SwitchUpstream != c.wantSwitch || d.Stop != c.wantStop {
			t.Fatalf("%s: got {Retry:%v Switch:%v Stop:%q}, want {Retry:%v Switch:%v Stop:%q}",
				c.name, d.Retry, d.SwitchUpstream, d.Stop, c.wantRetry, c.wantSwitch, c.wantStop)
		}
		if d.Class != c.class {
			t.Fatalf("%s: Decision.Class = %q, want %q", c.name, d.Class, c.class)
		}
		if d.Attempt != 0 {
			t.Fatalf("%s: 首个决策的 Attempt = %d, want 0", c.name, d.Attempt)
		}
	}
}

// x-should-retry 头覆盖类别：false 一票否决（连 Transient 也不重试）；
// true 一票可重试（连 Fatal/Quota 也救活）。覆盖语义而非加权（01 §6.4）。
func TestDecideHeaderOverride(t *testing.T) {
	p := newPolicy(t, nil)
	d := p.Decide(Facts{Class: anthropic.ClassTransient, ShouldRetry: ptr(false)})
	if d.Retry || d.Stop != StopShouldRetryVeto {
		t.Fatalf("Transient 被头否决后: {Retry:%v Stop:%q}, want {false veto}", d.Retry, d.Stop)
	}
	d = p.Decide(Facts{Class: anthropic.ClassFatal, ShouldRetry: ptr(true)})
	if !d.Retry || d.SwitchUpstream {
		t.Fatalf("Fatal 被头救活后: {Retry:%v Switch:%v}, want 重试且不提示换上游", d.Retry, d.SwitchUpstream)
	}
	// Quota + true：救活重试；换上游提示位按类别保留（Quota 本就含换上游动作）
	d = p.Decide(Facts{Class: anthropic.ClassQuota, ShouldRetry: ptr(true)})
	if !d.Retry || !d.SwitchUpstream {
		t.Fatalf("Quota 被头救活后: {Retry:%v Switch:%v}, want 重试且保留换上游提示", d.Retry, d.SwitchUpstream)
	}
	if p.Attempts() != 3 {
		t.Fatalf("Attempts = %d, want 3", p.Attempts())
	}
}

// 验收 2：实际等待不小于 retry-after（下界合并）。
func TestDecideRetryAfterLowerBound(t *testing.T) {
	// 采样恒 0、retry-after 2s → Wait = 2s（下界生效）
	p := newPolicy(t, nil)
	d := p.Decide(Facts{Class: anthropic.ClassTransient, RetryAfter: 2 * time.Second})
	if !d.Retry || d.Wait != 2*time.Second {
		t.Fatalf("got {Retry:%v Wait:%v}, want {true 2s}", d.Retry, d.Wait)
	}
	// 采样大于 retry-after → 取采样（10s）
	p2 := newPolicy(t, func(c *Config) { c.Rand = testutil.NewSeqRand(int64(10 * time.Second)) })
	if d := p2.Decide(Facts{Class: anthropic.ClassTransient, RetryAfter: 2 * time.Second}); d.Wait != 10*time.Second {
		t.Fatalf("采样 10s 应胜出下界 2s, got %v", d.Wait)
	}
	// 无 retry-after → 纯采样
	if d := p2.Decide(Facts{Class: anthropic.ClassCapacity}); d.Wait != 10*time.Second {
		t.Fatalf("无下界时纯采样, got %v", d.Wait)
	}
	// retry-after 为 0（头给 0 是合法值）→ 退化为纯采样（恒 0）
	if d := newPolicy(t, nil).Decide(Facts{Class: anthropic.ClassThrottle, RetryAfter: 0}); d.Wait != 0 {
		t.Fatalf("采样 0 + 下界 0 → Wait 0, got %v", d.Wait)
	}
}

// attempt 上限（口径 2：max_attempts = 4 指总尝试数，含首次）：3 次重试后第 4 次决策停。
func TestDecideAttemptCap(t *testing.T) {
	p := newPolicy(t, nil)
	for i := 0; i < 3; i++ {
		d := p.Decide(Facts{Class: anthropic.ClassTransient})
		if !d.Retry || d.Attempt != i {
			t.Fatalf("第 %d 次决策应重试（Attempt=%d），总尝试 4 次之内", i+1, d.Attempt)
		}
	}
	d := p.Decide(Facts{Class: anthropic.ClassTransient})
	if d.Retry || d.Stop != StopAttemptsExhausted {
		t.Fatalf("第 4 次重试决策应被 attempt 上限拦下, got {Retry:%v Stop:%q}", d.Retry, d.Stop)
	}
	if p.Attempts() != 4 {
		t.Fatalf("Attempts = %d, want 4", p.Attempts())
	}
}

// 验收 3：预算耗尽即停（总时长预算，与 attempt 上限相互独立）。
func TestDecideBudgetExhausted(t *testing.T) {
	var clk *testutil.FakeClock
	p := newPolicy(t, func(c *Config) {
		c.TotalBudget = 10 * time.Second
		c.MaxAttempts = 10 // 本用例只考察预算维度，排除 attempt 上限（4 次）先行拦截
		c.Rand = testutil.NewSeqRand(int64(3 * time.Second))
		clk = c.Clock.(*testutil.FakeClock)
	})
	for i := 0; i < 3; i++ {
		d := p.Decide(Facts{Class: anthropic.ClassTransient})
		if !d.Retry {
			t.Fatalf("第 %d 次决策应重试（累计等待 %v ≤ 预算 10s）", i+1, time.Duration(i)*3*time.Second)
		}
		clk.Advance(d.Wait) // 模拟真实等待消耗
	}
	// 已耗 9s，再等 3s = 12s > 10s → 停
	d := p.Decide(Facts{Class: anthropic.ClassTransient})
	if d.Retry || d.Stop != StopBudgetExhausted {
		t.Fatalf("elapsed 9s + wait 3s > 预算 10s 应判预算耗尽, got {Retry:%v Stop:%q}", d.Retry, d.Stop)
	}
	// 拍板口径 3：retry-after 超过剩余预算 → 判预算耗尽停（如实透传上游响应，不假装会等）
	p2 := newPolicy(t, nil) // 采样恒 0，预算默认 120s
	d2 := p2.Decide(Facts{Class: anthropic.ClassTransient, RetryAfter: 3600 * time.Second})
	if d2.Retry || d2.Stop != StopBudgetExhausted || d2.Wait != 0 {
		t.Fatalf("retry-after 3600s > 剩余预算应立即停, got {Retry:%v Wait:%v Stop:%q}", d2.Retry, d2.Wait, d2.Stop)
	}
}

// 口径 2：默认参数 4 次 / 120s / 500ms / 32s 全部显式可查、可配。
func TestDefaultsPinned(t *testing.T) {
	d := Defaults()
	if d.MaxAttempts != DefaultMaxAttempts || DefaultMaxAttempts != 4 {
		t.Fatalf("MaxAttempts = %d, want 4", d.MaxAttempts)
	}
	if d.TotalBudget != DefaultTotalBudget || DefaultTotalBudget != 120*time.Second {
		t.Fatalf("TotalBudget = %v, want 120s", d.TotalBudget)
	}
	if d.Base != DefaultBase || DefaultBase != 500*time.Millisecond {
		t.Fatalf("Base = %v, want 500ms", d.Base)
	}
	if d.Cap != DefaultCap || DefaultCap != 32*time.Second {
		t.Fatalf("Cap = %v, want 32s", d.Cap)
	}
}

// 装配期拒绝（T2.2 nit-2 先例）：数值参数不合法就报错，不静默回退默认值。
func TestNewRejectsInvalidConfig(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"MaxAttempts 0", func(c *Config) { c.MaxAttempts = 0 }},
		{"MaxAttempts 负数", func(c *Config) { c.MaxAttempts = -1 }},
		{"零预算", func(c *Config) { c.TotalBudget = 0 }},
		{"负预算", func(c *Config) { c.TotalBudget = -time.Second }},
		{"零 base", func(c *Config) { c.Base = 0 }},
		{"负 base", func(c *Config) { c.Base = -time.Second }},
		{"cap < base", func(c *Config) { c.Cap = time.Millisecond }},
	}
	for _, c := range cases {
		cfg := Defaults()
		cfg.Clock = testutil.NewFakeClock(factsNow)
		cfg.Rand = testutil.NewSeqRand(0)
		c.mutate(&cfg)
		if _, err := New(cfg); err == nil {
			t.Fatalf("%s: New 应拒绝非法配置", c.name)
		}
	}
}

// 决策不变量的模糊测试：Retry ⇒ Wait ≥ retry-after 且 等待后仍在预算内；停 ⇒ 必须给出原因；
// 换上游提示只出现在 Transient/Quota。解析/决策入口对任意输入不 panic。
func FuzzDecide(f *testing.F) {
	f.Add(uint8(0), int8(0), int64(2000), int64(500), int(4), int64(120000))
	f.Add(uint8(3), int8(1), int64(3600000), int64(0), int(1), int64(1))
	f.Fuzz(func(t *testing.T, classByte uint8, srByte int8, retryAfterMS, jitterMS int64, maxAttempts int, budgetMS int64) {
		classes := []anthropic.Class{
			anthropic.ClassTransient, anthropic.ClassThrottle, anthropic.ClassQuota,
			anthropic.ClassCapacity, anthropic.ClassCapability, anthropic.ClassAuth,
			anthropic.ClassFatal, anthropic.ClassNone,
		}
		class := classes[int(classByte)%len(classes)]

		var tri *bool
		switch srByte % 3 {
		case 0:
			v := false
			tri = &v
		case 1:
			v := true
			tri = &v
		}
		if retryAfterMS < 0 {
			retryAfterMS = 0
		}
		if retryAfterMS > 1<<40 {
			retryAfterMS = 1 << 40
		}
		if jitterMS < 0 {
			jitterMS = 0
		}

		cfg := Defaults()
		cfg.MaxAttempts = maxAttempts%10 + 1
		cfg.TotalBudget = time.Duration(budgetMS%600000) * time.Millisecond
		if cfg.TotalBudget <= 0 {
			return
		}
		cfg.Clock = testutil.NewFakeClock(factsNow)
		cfg.Rand = testutil.NewSeqRand(jitterMS)
		p, err := New(cfg)
		if err != nil {
			return
		}

		d := p.Decide(Facts{Class: class, ShouldRetry: tri, RetryAfter: time.Duration(retryAfterMS) * time.Millisecond})
		if d.Wait < 0 {
			t.Fatalf("Wait 为负: %v", d.Wait)
		}
		if d.Retry {
			if d.Wait < time.Duration(retryAfterMS)*time.Millisecond {
				t.Fatalf("Retry 时 Wait %v < retry-after %v（下界被破坏）", d.Wait, time.Duration(retryAfterMS)*time.Millisecond)
			}
			if p.Elapsed()+d.Wait > cfg.TotalBudget {
				t.Fatalf("Retry 时等待超预算: elapsed %v + wait %v > %v", p.Elapsed(), d.Wait, cfg.TotalBudget)
			}
		} else if d.Stop == "" {
			t.Fatalf("不重试的决策必须给出原因, got Stop=%q", d.Stop)
		}
		if d.SwitchUpstream && class != anthropic.ClassTransient && class != anthropic.ClassQuota {
			t.Fatalf("SwitchUpstream 只应出现在 Transient/Quota, got class %q", class)
		}
	})
}
