package cli

import "github.com/spf13/cobra"

// newChaosCmd 构造 chaos 子命令：故障注入代理。
// 实现落点：internal/chaos（T3.9）。只允许绑定回环地址（AGENTS.md 不可协商项 5）。
func newChaosCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "chaos",
		Short: "启动故障注入代理（只绑回环地址）",
		RunE: func(*cobra.Command, []string) error {
			return errNotImplemented("chaos", "T3.9")
		},
	}
}
