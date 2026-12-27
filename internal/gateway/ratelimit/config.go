package ratelimit

import (
	"fmt"
	"time"
)

// Config 准入与限流参数（01 §6.6）。零值 = 全不启用 = 现状零改动（口径 6：
// 单机个人网关默认不加准入，serve flag 默认全 0）。
type Config struct {
	MaxInflight        int           // 全局并发上限；0 = 该层不启用
	PerSessionInflight int           // 每会话并发上限；0 = 该层不启用
	QueueTimeout       time.Duration // 排队超时（两层等待共享的总额）；0 = 满即拒不排队
	RPM                int           // 每上游×密钥每分钟请求数；0 = 不启用
	TPM                int           // 每上游每分钟 token 数；0 = 不启用
}

// Defaults 生产默认：限额全零（不启用 = 现状零改动），排队超时给建议值——
// 排队语义只有在上限启用后才生效。
func Defaults() Config {
	return Config{QueueTimeout: 10 * time.Second}
}

// Validate 装配期校验：负值一律拒绝；全局层启用时每会话上限不得松于全局上限
// （否则该层形同虚设，属配置错误而非运行时退化，装配期报错优于静默降级）。
func (c Config) Validate() error {
	if c.MaxInflight < 0 {
		return fmt.Errorf("ratelimit: max_inflight = %d, 不能为负", c.MaxInflight)
	}
	if c.PerSessionInflight < 0 {
		return fmt.Errorf("ratelimit: per_session_inflight = %d, 不能为负", c.PerSessionInflight)
	}
	if c.QueueTimeout < 0 {
		return fmt.Errorf("ratelimit: queue_timeout = %v, 不能为负", c.QueueTimeout)
	}
	if c.RPM < 0 {
		return fmt.Errorf("ratelimit: rpm = %d, 不能为负", c.RPM)
	}
	if c.TPM < 0 {
		return fmt.Errorf("ratelimit: tpm = %d, 不能为负", c.TPM)
	}
	if c.MaxInflight > 0 && c.PerSessionInflight > c.MaxInflight {
		return fmt.Errorf("ratelimit: per_session_inflight(%d) > max_inflight(%d), 每会话上限不得松于全局上限",
			c.PerSessionInflight, c.MaxInflight)
	}
	return nil
}
