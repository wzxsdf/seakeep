package cli

import "github.com/spf13/cobra"

// newAgentCmd 构造 agent 子命令：测试用 mini agent。
// 实现落点：internal/agent（T5.1–T5.4）。--replay 可完全离线回放录制样本。
func newAgentCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "agent",
		Short: "运行测试用 mini agent（--replay 离线回放）",
		RunE: func(*cobra.Command, []string) error {
			return errNotImplemented("agent", "T5.1")
		},
	}
}
