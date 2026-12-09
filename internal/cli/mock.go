package cli

import (
	"fmt"
	"net"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/wzxsdf/seakeep/internal/mock"
)

// newMockCmd 构造 mock 子命令：脚本化假上游（internal/mock）。
// 它是 chaos、lab、check 的公共底座；监听地址只允许回环（脚本校验强制）。
func newMockCmd() *cobra.Command {
	var scriptPath string
	cmd := &cobra.Command{
		Use:   "mock",
		Short: "启动脚本化假上游（可录制请求）",
		RunE: func(c *cobra.Command, _ []string) error {
			script, err := mock.LoadScript(scriptPath)
			if err != nil {
				return err
			}
			srv, err := mock.New(script)
			if err != nil {
				return err
			}
			defer func() { _ = srv.Close() }()
			ln, err := net.Listen("tcp", script.Listen)
			if err != nil {
				return fmt.Errorf("mock: 监听 %s：%w", script.Listen, err)
			}
			_, _ = fmt.Fprintf(c.OutOrStdout(), "mock listening on %s\n", script.Listen)
			// Ctrl-C 由信号默认行为结束进程；mock 是测试工具，不做优雅关闭。
			return http.Serve(ln, srv.Handler())
		},
	}
	cmd.Flags().StringVar(&scriptPath, "script", "", "YAML 脚本路径（必填）")
	_ = cmd.MarkFlagRequired("script")
	return cmd
}
