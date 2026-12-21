package cli

import (
	"fmt"
	"os"
	"runtime/debug"

	"github.com/spf13/cobra"
)

// version 由发布流程通过 -ldflags 注入：
//
//	go build -ldflags "-X github.com/wzxsdf/seakeep/internal/cli.version=v0.1.0"
//
// 本地开发构建保持 "dev"，versionString 会回退到 debug.ReadBuildInfo 的模块版本。
var version = "dev"

// NewRoot 构造根命令。每次调用返回全新的命令树，避免 cobra 在包级状态里
// 积累副作用（AGENTS.md：禁止包级可变状态），也让测试互不干扰。
func NewRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "seakeep",
		Short: "编码 Agent 与模型 API 之间的本地网关：扛 · 验 · 看 · 查",
		Long: "Seakeep 是一个单二进制的本地网关，放在编码 Agent（Claude Code、Codex、自研 Agent）" +
			"与模型 API 之间：扛（重试/熔断/故障转移/限流/预算）· 验（LLM 故障注入与实验报告）· " +
			"看（网关真相 × Agent OpenTelemetry 同一时间线）· 查（Agent 经 MCP 查询自己）。\n" +
			"项目处于早期开发阶段，子命令按里程碑逐个启用，见 docs/02-实施计划.md。",
		Version:      versionString(),
		SilenceUsage: true, // 运行期错误不应刷出整屏 help；用法错误由 cobra 自行处理
	}
	root.AddCommand(
		newServeCmd(),
		newUsageCmd(),
		newRequestsCmd(),
		newFailuresCmd(),
		newRequestCmd(),
		newCacheCmd(),
		newChaosCmd(),
		newMockCmd(),
		newLabCmd(),
		newCheckCmd(),
		newAgentCmd(),
	)
	return root
}

// Execute 运行根命令；出错时向 stderr 打印一行错误并原样返回，
// 由 main 决定进程退出码。
func Execute() error {
	if err := NewRoot().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "seakeep:", err)
		return err
	}
	return nil
}

// versionString 优先返回注入的发布版本；否则回退到构建信息里的模块版本。
func versionString() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

// errNotImplemented 是骨架期子命令的统一返回：诚实说明尚未实现，
// 并指向计划任务编号，方便使用者对照 docs/02-实施计划.md。
func errNotImplemented(name, task string) error {
	return fmt.Errorf("%s 尚未实现（计划任务 %s，见 docs/02-实施计划.md）", name, task)
}
