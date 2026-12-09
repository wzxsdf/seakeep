// Package lab 是实验运行器（设计 §7.3、§7.4）。
//
// 职责：读取场景 YAML（脚本 + 故障序列 + 被测目标），拉起 mock / chaos /
// 被测 gateway 进程，按矩阵执行对照组与实验组，产出 report.json 与
// report.md（成功率、TTFT 分布、attempt 数、截断率，附可复现命令）。
// 进程组清理在 Windows 上用 Job Object 或显式 kill，杜绝残留进程。
//
// 边界：只编排，不实现故障与上游（那是 chaos / mock 的事）；
// 报告必须有「局限」一节——任何时候都不砍（02 §8）。
//
// 计划任务：T3.10；实验报告 E1–E4（T3.11）、E6（T5.6）。
package lab
