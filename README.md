# Seakeep · 给编码 Agent 的本地网关

> 🚧 **早期开发中**。实时进度与下一步动作：**[docs/PROGRESS.md](docs/PROGRESS.md)** · 蓝图与路线图：[docs/00-总览.md](docs/00-总览.md)

一个单二进制的本地网关，放在编码 Agent（Claude Code、Codex、自研 Agent）与模型 API 之间：

| 能力 | 一句话 |
| - | - |
| **扛** | 429 / 529 / 断流时自动重试、熔断、换上游，并治理「客户端重试 × 网关重试」的叠乘 |
| **验** | 注入 LLM 特有故障（TTFT 抖动、流中截断、畸形 tool_use……），用可复现的实验报告量化「扛」的效果 |
| **看** | 把网关在线上看到的真相与 Agent 自己上报的 OpenTelemetry 串成同一条时间线 |
| **查** | Agent 通过 MCP 查询自己的用量、失败与缓存健康 |

## 状态

实时进度看板：**[docs/PROGRESS.md](docs/PROGRESS.md)**（当前在哪、下一步做什么、可直接粘贴的
启动指令；每个任务会话结束由编码 Agent 刷新）。里程碑路线图见
[docs/02-实施计划.md](docs/02-实施计划.md)。在 v0.1 之前，所有子命令都是
「尚未实现」的占位桩——这是刻意的诚实，不是遗漏。

## 开发

```bash
make check   # 质量门禁：格式、vet、lint、race 测试、三平台构建、文档一致性
make test    # go test -race -count=1 ./...
make build   # 产出 bin/seakeep（版本经 -ldflags 注入）
```

环境要求：Go 1.27+。模块代理与工具链配置见 [docs/tasks/T0.1.md](docs/tasks/T0.1.md)。

## 给编码 Agent（与人类贡献者）

[AGENTS.md](AGENTS.md) 是协作契约：怎么跑、怎么测、什么不能碰、
一个会话一个任务。改动前请完整阅读。

## License

[Apache-2.0](LICENSE)
