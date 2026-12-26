package route

import (
	"github.com/wzxsdf/seakeep/internal/gateway/circuit"
)

// Config 是路由层配置：目前只承载熔断参数（T3.5 口径 6：circuit 参数不进 flag，
// Defaults() 即生产值；配置文件面随配置治理 issue #32）。
type Config struct {
	Circuit circuit.Config
}

// Defaults 返回生产默认（circuit.Defaults 全套）。
func Defaults() Config {
	return Config{Circuit: circuit.Defaults()}
}

// Validate 装配期校验：熔断参数的量纲都在 circuit（T3.4 的 Validate 是为这里的
// 装配点留的），委托即可——零值=默认语义（fill 先行），拒绝「默认化之后仍越界」。
func (c Config) Validate() error {
	return c.Circuit.Validate()
}
