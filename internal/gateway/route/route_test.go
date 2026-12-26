package route

import (
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/circuit"
	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// ---- T3.5a：路由选择器与粒度注册表（01 §6.5/§6.7，口径按建议值拍定 2026-12-27）----
// 时间全部注入 FakeClock；选择断言不用真实等待。无粘性：选择器零状态，每次
// 头部扫描（主优先），主恢复即切回（验收 2 的零状态证明）。

var base = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("解析 %q: %v", raw, err)
	}
	return u
}

// newRegistry 构造两上游（主→备）注册表；mut 可调配置（nil 用默认）。
func newRegistry(t *testing.T, clk *testutil.FakeClock, mut func(*Config)) (*Registry, *circuit.Breaker, *circuit.Breaker) {
	t.Helper()
	cfg := Defaults()
	if mut != nil {
		mut(&cfg)
	}
	r := NewRegistry([]*url.URL{
		mustURL(t, "http://127.0.0.1:9001"),
		mustURL(t, "http://127.0.0.1:9002"),
	}, cfg, clk)
	primary := r.Breaker(r.Upstreams()[0], "m1")
	backup := r.Breaker(r.Upstreams()[1], "m1")
	return r, primary, backup
}

// tripOpen 驱动一个 breaker 进入 open（20 次失败，逐次推进 1s）。
func tripOpen(t *testing.T, b *circuit.Breaker, clk *testutil.FakeClock) {
	t.Helper()
	for i := 0; i < 20; i++ {
		if err := b.Allow(); err != nil {
			t.Fatalf("预热第 %d 次被拒: %v", i+1, err)
		}
		b.Record(anthropic.ClassTransient)
		clk.Advance(time.Second)
	}
	if b.State() != circuit.StateOpen {
		t.Fatalf("预热应已打开: %v", b.State())
	}
}

// 验收表驱动：Config.Validate（T3.4 留的装配期校验尾巴）。零值=默认语义
// （fill 先行），因此显式零不拒绝、只拒绝「默认化之后仍越界」的组合。
func TestValidate(t *testing.T) {
	cases := []struct {
		name    string
		mut     func(*Config)
		wantErr bool
	}{
		{"默认合法", func(*Config) {}, false},
		{"ratio 为零（=默认语义）", func(c *Config) { c.Circuit.FailureRatio = 0 }, false},
		{"ratio 越上界", func(c *Config) { c.Circuit.FailureRatio = 1.5 }, true},
		{"ratio 为负（=默认语义）", func(c *Config) { c.Circuit.FailureRatio = -0.1 }, false},
		{"window 超上界", func(c *Config) { c.Circuit.Window = 2 * time.Hour }, true},
		{"window 边界 1h", func(c *Config) { c.Circuit.Window = time.Hour }, false},
		{"min_requests 为零（=默认语义）", func(c *Config) { c.Circuit.MinRequests = 0 }, false},
		{"probes 为零（=默认语义）", func(c *Config) { c.Circuit.Probes = 0 }, false},
		{"open_for 为零（=默认语义）", func(c *Config) { c.Circuit.OpenFor = 0 }, false},
		{"max_open 小于 open_for", func(c *Config) { c.Circuit.MaxOpen = time.Second }, true},
	}
	for _, tc := range cases {
		cfg := Defaults()
		tc.mut(&cfg)
		err := cfg.Validate()
		if tc.wantErr && err == nil {
			t.Fatalf("%s: 应拒绝", tc.name)
		}
		if !tc.wantErr && err != nil {
			t.Fatalf("%s: 应通过, got %v", tc.name, err)
		}
	}
}

// 主可用（closed）→ 恰选主，reason=primary。
func TestPickPrimaryFirst(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	r, _, _ := newRegistry(t, clk, nil)
	up, reason, err := r.Pick("m1")
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	if up != r.Upstreams()[0] {
		t.Fatalf("应选主, got %v", up)
	}
	if reason != ReasonPrimary {
		t.Fatalf("reason = %v, want primary", reason)
	}
}

// 主 open（冷却未到）→ 选备，reason=failover_open（验收 1：超阈值切备）。
func TestPickFailsOverWhenPrimaryOpen(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	r, primary, _ := newRegistry(t, clk, nil)
	tripOpen(t, primary, clk)
	up, reason, err := r.Pick("m1")
	if err != nil {
		t.Fatalf("切备应成功: %v", err)
	}
	if up != r.Upstreams()[1] {
		t.Fatalf("应选备, got %v", up)
	}
	if reason != ReasonFailoverOpen {
		t.Fatalf("reason = %v, want failover_open", reason)
	}
}

// 主 open 未到期 + 处于探测位的备（冷却到期）→ 选备探测，reason=failover_probe
// （本次 attempt 决定备的命运）。同时钉住「主冷却到期优先回主探测」。
func TestPickProbeWhenBackupCooled(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	r, primary, backup := newRegistry(t, clk, nil)
	tripOpen(t, primary, clk) // until T+34，时钟 T+20
	clk.Advance(2 * time.Second)
	tripOpen(t, backup, clk) // until T+56，时钟 T+42
	clk.Advance(3 * time.Second)
	// T+45：主冷却已过（T+34 < T+45）→ 主优先回主探测；备未到期（T+56 > T+45）。
	up, reason, err := r.Pick("m1")
	if err != nil {
		t.Fatalf("主冷却到期应回主探测: %v", err)
	}
	if up != r.Upstreams()[0] || reason != ReasonPrimary {
		t.Fatalf("主冷却到期应优先回主: up=%v reason=%v", up, reason)
	}
	// 主探测失败 → 立即重开（openFor 30s，until T+75）
	if err := primary.Allow(); err != nil {
		t.Fatalf("主探测放行: %v", err)
	}
	primary.Record(anthropic.ClassTransient)
	clk.Advance(12 * time.Second)
	// T+57：主 open 未到期（T+75）、备冷却已到（T+56 < T+57）→ 备探测位
	up, reason, err = r.Pick("m1")
	if err != nil {
		t.Fatalf("备探测应放行: %v", err)
	}
	if up != r.Upstreams()[1] {
		t.Fatalf("应选备探测, got %v", up)
	}
	if reason != ReasonFailoverProbe {
		t.Fatalf("reason = %v, want failover_probe", reason)
	}
}

// 池全开（均未到期）→ ErrAllOpen，RetryAfter = 各上游 hint 的最小值。
// OpenFor 提到 60s：tripOpen 的逐次 1s 推进会让默认 15s 冷却在第二上游 trip 前
// 就到期，两上游无法同时处于未到期 open。
func TestAllOpenReturnsMinRetryAfter(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	r, primary, backup := newRegistry(t, clk, func(c *Config) { c.Circuit.OpenFor = 60 * time.Second })
	tripOpen(t, backup, clk)  // trip 于 T+19，until T+79；时钟 T+20
	tripOpen(t, primary, clk) // trip 于 T+39，until T+99；时钟 T+40
	clk.Advance(time.Second)
	// T+41：主余量 58s、备余量 38s → min = 备余量（先恢复者先值得再试）
	up, reason, err := r.Pick("m1")
	if err == nil {
		t.Fatalf("全开应拒, got %v", up)
	}
	if reason != ReasonAllOpen {
		t.Fatalf("reason = %v, want all_open", reason)
	}
	var eo *ErrAllOpen
	if !errors.As(err, &eo) {
		t.Fatalf("应返回 *ErrAllOpen: %v", err)
	}
	if msg := eo.Error(); !strings.Contains(msg, "熔断打开") {
		t.Fatalf("ErrAllOpen 消息应可读（含「熔断打开」）: %q", msg)
	}
	if eo.RetryAfter != 38*time.Second {
		t.Fatalf("RetryAfter = %v, want 38s（备余量）", eo.RetryAfter)
	}
}

// 验收 2：主恢复后切回——零粘性：主半开 3 探测成功关闭后，下一次 Pick 直接回主。
func TestFailbackAfterPrimaryRecovers(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	r, primary, _ := newRegistry(t, clk, nil)
	tripOpen(t, primary, clk)
	if up, _ := mustPick(t, r, "m1"); up != r.Upstreams()[1] {
		t.Fatalf("主 open 应在备: %v", up)
	}
	clk.Advance(16 * time.Second) // 主冷却到期
	for i := 0; i < 3; i++ {      // 主半开 3 探测全成 → 关闭
		if err := primary.Allow(); err != nil {
			t.Fatalf("主探测 %d: %v", i+1, err)
		}
		primary.Record(anthropic.ClassNone)
	}
	if primary.State() != circuit.StateClosed {
		t.Fatalf("主应恢复 closed: %v", primary.State())
	}
	up, reason, err := r.Pick("m1")
	if err != nil {
		t.Fatalf("切回应成功: %v", err)
	}
	if up != r.Upstreams()[0] || reason != ReasonPrimary {
		t.Fatalf("应回主: up=%v reason=%v", up, reason)
	}
}

// 粒度隔离：模型 A 的主 open 不影响模型 B 的选择。
func TestModelKeyIsolation(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	r, primaryA, _ := newRegistry(t, clk, nil)
	tripOpen(t, primaryA, clk)
	if _, _, err := r.Pick("m2"); err != nil {
		t.Fatalf("m2 不受 m1 熔断影响: %v", err)
	}
	if up, reason, _ := r.Pick("m2"); up != r.Upstreams()[0] || reason != ReasonPrimary {
		t.Fatalf("m2 应走主: up=%v reason=%v", up, reason)
	}
}

// 注册表并发：100 goroutine 取同/异粒度 → -race；同 key 恰一实例；装配 wire
// 回调每个新实例恰一次。
func TestRegistryConcurrentAndWiring(t *testing.T) {
	clk := testutil.NewFakeClock(base)
	var mu sync.Mutex
	wired := map[string]int{}
	r := NewRegistry([]*url.URL{mustURL(t, "http://127.0.0.1:9001")}, Defaults(), clk)
	r.Wire = func(b *circuit.Breaker, up *url.URL, model string) {
		mu.Lock()
		defer mu.Unlock()
		wired[up.Host+"/"+model]++
	}
	const workers = 100
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			model := []string{"m1", "m2", "m3"}[id%3]
			b1 := r.Breaker(r.Upstreams()[0], model)
			b2 := r.Breaker(r.Upstreams()[0], model)
			if b1 != b2 {
				panic("同粒度应返回同一实例")
			}
		}(w)
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(wired) != 3 {
		t.Fatalf("应恰 3 个粒度实例, got %v", wired)
	}
	for k, n := range wired {
		if n != 1 {
			t.Fatalf("%s 的 wire 回调次数 = %d, want 1", k, n)
		}
	}
}

func mustPick(t *testing.T, r *Registry, model string) (*url.URL, string) {
	t.Helper()
	up, reason, err := r.Pick(model)
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	return up, string(reason)
}
