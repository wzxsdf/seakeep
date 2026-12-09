package cli

import "github.com/spf13/cobra"

// newServeCmd 构造 serve 子命令：网关与遥测中枢的主入口。
// 实现落点：internal/gateway/core（T1.4–T1.5）、internal/hub/*（T2.1–T2.4、T4.1–T4.5）。
func newServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "启动网关与遥测中枢（默认 127.0.0.1:8787）",
		RunE: func(*cobra.Command, []string) error {
			return errNotImplemented("serve", "T1.4")
		},
	}
}
