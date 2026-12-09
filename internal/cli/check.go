package cli

import "github.com/spf13/cobra"

// newCheckCmd 构造 check 子命令：协议兼容性体检。
// 实现落点：internal/check（T4.6）。内置回环 sink，不需要真实 API key。
func newCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "check",
		Short: "对网关或上游做协议兼容性体检（C1–C14）",
		RunE: func(*cobra.Command, []string) error {
			return errNotImplemented("check", "T4.6")
		},
	}
}
