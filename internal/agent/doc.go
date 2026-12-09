// Package agent 是测试用 mini agent：本项目的「Agent 端被测对象」（设计 §11）。
//
// 职责：
//   - 工具调用循环：流式 SDK 调用 → 解析 tool_use → 并行执行（errgroup）→
//     tool_result 回填 → 下一轮；受最大轮数与单轮超时约束；
//   - 内置工具：read_file / write_file / list_dir / grep——默认无 shell；
//   - 工作区限定：所有路径解析符号链接后必须仍落在工作区内
//     （拒绝 ..、绝对路径、symlink 逃逸、Windows 盘符与 UNC）；
//   - 上下文管理：工具结果超长截断（头尾保留）、旧结果替换为占位摘要、
//     独立的 compaction 请求、cache_control 放在稳定前缀末尾；
//   - MCP 客户端：合并远端工具，不可用时降级并提示；
//   - --replay：用 mock 录制的 JSONL 离线回放，不出网、零 token 成本。
//
// 边界：发送 x-client-request-id 以便与网关对账；工具调用之后收到截断的
// 流绝不能盲目重发（可能重复执行工具）——这是本包最重要的正确性约束。
// 全仓库只有本包允许依赖 anthropic-sdk-go/v2（AGENTS.md 依赖白名单）。
//
// 计划任务：T5.1（循环）、T5.2（工具与沙箱）、T5.3（上下文管理）、
// T5.4（MCP 客户端）。裁剪线第 1 项——若被裁，本包只保留文档。
package agent
