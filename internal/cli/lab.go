package cli

import "github.com/spf13/cobra"

// newLabCmd 构造 lab 子命令：场景运行与实验报告。
// 实现落点：internal/lab（T3.10），报告产物进 docs/experiments/。
func newLabCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "lab",
		Short: "运行故障场景并生成实验报告（report.json / report.md）",
		RunE: func(*cobra.Command, []string) error {
			return errNotImplemented("lab", "T3.10")
		},
	}
}
