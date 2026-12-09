package cli

import "github.com/spf13/cobra"

// newMockCmd 构造 mock 子命令：脚本化假上游。
// 实现落点：internal/mock（T1.3）。它是 chaos、lab、check 的公共底座，排在 M1。
func newMockCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mock",
		Short: "启动脚本化假上游（可录制请求）",
		RunE: func(*cobra.Command, []string) error {
			return errNotImplemented("mock", "T1.3")
		},
	}
}
