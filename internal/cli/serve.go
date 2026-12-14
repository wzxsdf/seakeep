package cli

import (
	"io"
	"net/http"

	"github.com/spf13/cobra"
)

// ServeOptions 是 serve 的装配参数（flag → opts → assembleServe → runServe）。
// 全部有默认值：零值的 ServeOptions 即「默认只听本机 8787、上游官方 API、不录制」。
type ServeOptions struct {
	Listen        string // 默认 127.0.0.1:8787；只允许回环（不可协商项 5）
	Upstream      string // 默认 https://api.anthropic.com；上游地址只来自配置
	RecordDir     string // 空 = 不录制
	RecordContent bool   // 默认 false（不可协商项 4：默认不存内容）
}

// assembleServe 装配 serve 的 HTTP 处理链：Proxy + 录制器 + 头白名单适配层。
// 返回 handler 与资源回收函数（关闭录制器）。listen 在装配期即校验回环，
// 让非法地址在启动期显式失败而不是绑定时才发现。
func assembleServe(opts ServeOptions) (http.Handler, io.Closer, error) {
	return nil, nil, errNotImplemented("serve", "T1.7b")
}

// newServeCmd 构造 serve 子命令：网关与遥测中枢的主入口。
// 实现落点：internal/gateway/core（T1.4–T1.5）、internal/hub/*（T2.1–T2.4、T4.1–T4.5）。
func newServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "启动网关与遥测中枢（默认 127.0.0.1:8787）",
		RunE: func(*cobra.Command, []string) error {
			return errNotImplemented("serve", "T1.7b")
		},
	}
}
