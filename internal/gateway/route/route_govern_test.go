package route

// T3.7b 口径 4：「优先换上游」的落点——PickAvoid 跳过指定上游（识别为客户端重试的
// 请求不再撞同一个刚失败的上游）。偏好不是硬约束：避免项不可用或只剩避免项时退化为
// Pick 本体（可用性优先），全开照常 ErrAllOpen。

import (
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/circuit"
	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

func TestPickAvoidSkipsAvailableAvoidedHost(t *testing.T) {
	r, _, _ := newRegistry(t, testutil.NewFakeClock(time.Unix(0, 0)), nil)
	up, reason, err := r.PickAvoid("m1", r.Upstreams()[0].Host)
	if err != nil {
		t.Fatalf("PickAvoid: %v", err)
	}
	if up.Host != r.Upstreams()[1].Host {
		t.Fatalf("PickAvoid 选了 %s, want 备 %s（跳过刚失败的主）", up.Host, r.Upstreams()[1].Host)
	}
	if reason != ReasonFailoverOpen {
		t.Fatalf("reason = %s, want failover_open（主被规避、走备位）", reason)
	}
}

func TestPickAvoidEmptyDelegatesToPick(t *testing.T) {
	r, _, _ := newRegistry(t, testutil.NewFakeClock(time.Unix(0, 0)), nil)
	up1, reason1, err1 := r.Pick("m1")
	up2, reason2, err2 := r.PickAvoid("m1", "")
	if err1 != nil || err2 != nil {
		t.Fatalf("err: %v / %v", err1, err2)
	}
	if up1 != up2 || reason1 != reason2 {
		t.Fatalf("空 avoid 应与 Pick 完全同构: (%v,%v) vs (%v,%v)", up1, reason1, up2, reason2)
	}
}

func TestPickAvoidOnlyOptionFallsBack(t *testing.T) {
	// 偏好不是硬约束：单上游且恰为避免项——退化为 Pick（发给它），而不是硬失败。
	r := NewRegistry([]*url.URL{mustURL(t, "http://127.0.0.1:9001")}, Defaults(),
		testutil.NewFakeClock(time.Unix(0, 0)))
	up, reason, err := r.PickAvoid("m1", r.Upstreams()[0].Host)
	if err != nil {
		t.Fatalf("唯一上游被规避时应退化放行, got err %v", err)
	}
	if up.Host != r.Upstreams()[0].Host || reason != ReasonPrimary {
		t.Fatalf("退化解 = (%s,%s), want (主, primary)", up.Host, reason)
	}
}

func TestPickAvoidAllOpenPassthrough(t *testing.T) {
	// 不推时钟直接记账打开（先例同 route_test 的 tripOpen 但不动时钟）——两个都
	// 处于未到期的 open，PickAvoid 才应落到 ErrAllOpen 而不是退化解。
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	r, primary, backup := newRegistry(t, clk, nil)
	trip := func(b *circuit.Breaker) {
		t.Helper()
		for i := 0; i < 20; i++ {
			if err := b.Allow(); err != nil {
				t.Fatalf("记账第 %d 次被拒: %v", i+1, err)
			}
			b.Record(anthropic.ClassTransient)
		}
	}
	trip(primary)
	trip(backup)
	_, _, err := r.PickAvoid("m1", r.Upstreams()[0].Host)
	var eo *ErrAllOpen
	if !errors.As(err, &eo) {
		t.Fatalf("全开应原样 ErrAllOpen, got %v", err)
	}
}
