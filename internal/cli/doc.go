// Package cli 定义 seakeep 的命令行界面：根命令、公共旗标与六个子命令。
//
// 职责：参数解析、帮助文本、把执行委托给 internal 下对应的包。
// 边界：不包含业务逻辑；不读配置文件（各子命令自己读）。
//
// 依赖方向：cli 处于最外层，允许 import 所有 internal 包；
// 反过来，任何 internal 包都不得 import cli。
//
// 子命令与实现任务的对应关系见 docs/02-实施计划.md 的任务包。
package cli
