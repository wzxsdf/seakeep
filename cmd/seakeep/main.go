// Command seakeep 是整个项目的唯一入口。
//
// 职责：把控制权交给 internal/cli，失败时以非零码退出。
// 边界：不解析参数、不读配置、不实现任何业务逻辑——这些都在 internal/cli 与各 internal 包里。
package main

import (
	"os"

	"github.com/wzxsdf/seakeep/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		os.Exit(1)
	}
}
