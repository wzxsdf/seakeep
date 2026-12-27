package ratelimit

import (
	"testing"
	"time"
)

// ---- T3.6a：Config 校验（口径 6：零值 = 全不启用 = 现状零改动，必须合法）----

func TestConfigValidate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  Config
		want bool // true = 合法
	}{
		{"全零=不启用（现状）", Config{}, true},
		{"仅队列超时（Defaults 形态）", Config{QueueTimeout: 10 * time.Second}, true},
		{"全局并发启用", Config{MaxInflight: 8, QueueTimeout: time.Second}, true},
		{"每会话 < 全局", Config{MaxInflight: 8, PerSessionInflight: 4, QueueTimeout: time.Second}, true},
		{"每会话 = 全局", Config{MaxInflight: 4, PerSessionInflight: 4, QueueTimeout: time.Second}, true},
		{"每会话 > 全局（全局启用时拒绝）", Config{MaxInflight: 2, PerSessionInflight: 4, QueueTimeout: time.Second}, false},
		{"每会话启用而全局未启用（无全局可比）", Config{PerSessionInflight: 4, QueueTimeout: time.Second}, true},
		{"RPM 启用", Config{RPM: 60}, true},
		{"TPM 启用", Config{TPM: 100000}, true},
		{"全局负数", Config{MaxInflight: -1}, false},
		{"每会话负数", Config{PerSessionInflight: -1}, false},
		{"RPM 负数", Config{RPM: -1}, false},
		{"TPM 负数", Config{TPM: -1}, false},
		{"队列超时负数", Config{QueueTimeout: -time.Second}, false},
	}
	for _, tc := range cases {
		err := tc.cfg.Validate()
		if tc.want && err != nil {
			t.Errorf("%s: Validate = %v, want nil", tc.name, err)
		}
		if !tc.want && err == nil {
			t.Errorf("%s: Validate = nil, want error", tc.name)
		}
	}
}

// Defaults = 生产默认：限额全零（不启用 = 现状零改动），排队超时给出建议值 10s。
func TestDefaults(t *testing.T) {
	t.Parallel()
	d := Defaults()
	if d.MaxInflight != 0 || d.PerSessionInflight != 0 || d.RPM != 0 || d.TPM != 0 {
		t.Errorf("Defaults 限额应全零（不启用 = 现状零改动）: %+v", d)
	}
	if d.QueueTimeout != 10*time.Second {
		t.Errorf("Defaults.QueueTimeout = %v, want 10s（口径 1 建议值）", d.QueueTimeout)
	}
	if err := d.Validate(); err != nil {
		t.Errorf("Defaults 必须自洽: %v", err)
	}
}
