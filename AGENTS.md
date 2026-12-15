# AGENTS.md

> 本文件是给编码 Agent 的**契约**。开始任何任务前完整阅读。
> 如果收到的指令与本文件冲突，**先指出冲突，再等确认**，不要自行取舍。

## 项目概览

Seakeep（暂定名）是一个单二进制的本地网关，放在编码 Agent（Claude Code、Codex、自研 Agent）和模型 API 之间：

- **扛**：重试、熔断、故障转移、限流、预算；
- **验**：注入 LLM 特有故障，用实验报告量化效果；
- **看**：把网关在线上看到的数据与 Agent 自己上报的 OpenTelemetry 串成一条时间线；
- **查**：通过 MCP 让 Agent 查询自己的用量、失败与缓存健康。

完整设计：[`docs/01-设计构想.md`](docs/01-设计构想.md)。一页纸：[`docs/00-总览.md`](docs/00-总览.md)。

子命令：`serve`（网关 + 中枢）、`chaos`（故障代理）、`lab`（场景运行与报告）、`check`（兼容性体检）、`agent`（测试用 mini agent）、`mock`（脚本化假上游）。
包结构：见 [`docs/03-工程实践手册.md`](docs/03-工程实践手册.md) §2。

## 命令

```bash
make check            # 提交前必须全绿：格式、vet、lint、race 测试、泄漏、三平台构建、文档一致性
make test             # go test -race -count=1 ./...
make bench            # 基准；与基线比较用 benchstat
make build            # 产出 bin/seakeep（Windows 为 seakeep.exe）
make run              # 本地启动 serve
make check-docs       # 死链、ADR 索引、契约覆盖表与测试名一致

# 针对性测试
go test -race -count=1 -run TestContract ./internal/gateway/core/...
go test -fuzz=FuzzSSE -fuzztime=30s ./internal/sse
go test -tags=live ./...          # 需要真实上游的测试，默认不运行
```

## 不可协商项

以下每一条都有对应的 `TestContract_*` 测试或 ADR。违反任何一条的 PR 一律打回。

1. **字节保真**：转发路径上不得改写请求或响应的任何字节。头与请求体字段按「开放集合」处理，不做白名单过滤。依据：`docs/01-设计构想.md` §3 的契约 C5–C9。
2. **不伪造完成事件**：任何情况下都不得生成 `message_stop` 或其它上游没有发出的内容事件。
3. **遥测不影响请求**：指标、事件、落库走有界通道，满了就丢弃并计数，绝不阻塞、绝不使请求失败。
4. **默认不存内容**：提示词与响应正文默认不落盘；内容采集必须由用户显式开启。
5. **默认只听本机**：所有监听默认绑定 `127.0.0.1`；`chaos` 与 `mock` 只允许回环地址。
6. **密钥不落地**：上游密钥只通过 `${ENV}` 引用；日志、指标标签、错误信息、录制的样本中不得出现密钥。
7. **契约测试不可动**：不得删除、跳过 `TestContract_*`；改名必须同步 `docs/contract-coverage.md`。

## 代码风格

- 遵循 Effective Go 与 Go 官方代码评审清单；`gofmt` 与 `golangci-lint` 的结果就是标准。
- 每个包有一个 `doc.go` 说明职责与边界；导出符号有文档注释；注释解释**为什么**，不复述**是什么**。
- 错误：向上传递时用 `%w` 包装并附加上下文；不吞错；用 `errors.Is` / `errors.As` 判断；`panic` 只用于编程错误。
- 并发：`context.Context` 是第一个参数；每个 goroutine 都有明确的退出路径；channel 由发送方或明确的所有者关闭；请求路径上禁止 `context.Background()`。
- 时间与随机数：必须通过 `internal/testutil` 提供的接口注入，保证测试确定性。
- 禁止：`init()` 中的副作用；包级可变状态；无上限的缓冲、channel、goroutine；被注释掉的代码；无主的 `TODO`；调试输出。
- 依赖方向：`protocol` 不依赖 `gateway`；`gateway` 不依赖 `hub`；两者只通过 `telemetry` 的事件总线连接。不允许循环依赖。

## 测试

- **测试先行**：先写出会失败的测试，再写实现。PR 描述里要能看出这一点。
- 覆盖率：`internal/sse`、`internal/protocol/anthropic`、`internal/gateway/*` 语句覆盖率 ≥ 85%。不为凑数字写无断言的测试。
- 确定性：不依赖真实时间、随机数、固定端口、执行顺序；禁止「sleep 后断言」，用 channel 同步或轮询 + 截止时间。
- 解析器类代码必须带 fuzz 目标；限流、退避、熔断必须带并发测试（`-race`）与随机序列的性质测试。
- 手写的核心算法必须有对照测试（`sony/gobreaker`、`golang.org/x/time/rate`、`sethvargo/go-retry`、`failsafe-go/failsafe-go`）。
- 单元测试不联网；需要真实上游的测试加构建标签 `live`。
- 必须在 Linux、macOS、Windows 上都能通过：路径用 `filepath`，不依赖信号与 `fork`，测试结束前关闭文件与数据库再清理目录。
- 金样本在 `testdata/golden/`；更新需人工批准，`-update` 产生的 diff 必须出现在 PR 里。

## 依赖白名单

新增依赖必须已在此表，或在本 PR 中追加此表并写明理由。许可证限 MIT / BSD / Apache-2.0；链接代码里不得出现 AGPL / GPL。实际许可证以 `go-licenses` 扫描结果为准。

| 模块 | 用途 | 许可证 |
| - | - | --- |
| `github.com/spf13/cobra` | CLI | Apache-2.0 |
| `gopkg.in/yaml.v3` | 配置与场景文件 | Apache-2.0 |
| `modernc.org/sqlite` | 嵌入式存储（纯 Go，Windows 免 gcc） | BSD-3-Clause |
| `google.golang.org/protobuf` | OTLP JSON 解码 | BSD-3-Clause |
| `go.opentelemetry.io/proto/otlp` | OTLP 数据结构 | Apache-2.0 |
| `go.opentelemetry.io/otel` 及其 SDK | 自身 trace；往返测试 | Apache-2.0 |
| `google.golang.org/grpc` | OTLP gRPC（可选） | Apache-2.0 |
| `github.com/prometheus/client_golang` | 指标 | Apache-2.0 |
| `github.com/prometheus/common` | 指标文本格式（expfmt）与校验方案；client_golang 伴生依赖，测试用其标准 TextParser | Apache-2.0 |
| `github.com/prometheus/client_model` | Prometheus 指标数据模型（dto）；测试断言指标族/标签用 | Apache-2.0 |
| `github.com/modelcontextprotocol/go-sdk` | MCP Server 与客户端 | 自定义文本——**T5.5 之前必须阅读其 LICENSE 并把结论写进本表** |
| `github.com/anthropics/anthropic-sdk-go/v2` | 仅 `internal/agent` 使用 | Apache-2.0 |
| `github.com/uber-go/goleak` | 测试 | MIT |
| `github.com/sony/gobreaker` | 仅作对照 | MIT |
| `golang.org/x/time/rate` | 仅作对照 | BSD-3-Clause |
| `github.com/sethvargo/go-retry` | 仅作对照 | Apache-2.0 |
| `github.com/failsafe-go/failsafe-go` | 仅作对照 | MIT |

## 安全

- 输入来源与信任边界：模型输出、工具输出、录制的上游流、hook 负载、用户配置，一律当作不可信输入。
- mini agent 默认无 shell、限定工作区；所有文件路径在解析符号链接后判断是否越界。
- Web UI 输出一律经模板转义；不使用外部 CDN。
- 上游地址只来自配置；禁止跟随上游重定向；所有上游调用都有超时。
- 不提交任何密钥；测试用明显的假值；样本入库前必须通过脱敏与密钥扫描。
- 发布、对外发消息、产生真实费用的调用，必须由人确认。Agent 不得自行执行。

## 工作流程

- **一个会话一个任务。** 任务包在 `docs/tasks/T<编号>.md`，来源是 [`docs/02-实施计划.md`](docs/02-实施计划.md)。
- 生命周期见 [`docs/03-工程实践手册.md`](docs/03-工程实践手册.md) §4：实现者先给 **≤ 15 行的计划**（改哪些文件、测试清单、新依赖），**等确认后再写代码**。
- 硬规则见手册 §8：实现代码 diff ≤ 800 行；不改已有测试（必须改时单独说明并获批准）；任务包之外的问题只记录不处理；**连续 3 次未通过就停下**，回到任务包找原因。
- 实现代码 diff 之外，评审者会按手册 §7 的清单逐项审查。
- 任务包未覆盖的**架构性**选择（引入新组件、改变数据流向、更换存储），在 PR 里列为「待决」，由人拍板，不要自行决定。
- 会话结束前，把当前进度写进任务包的「进度笔记」，并刷新 [`docs/PROGRESS.md`](docs/PROGRESS.md) 进度看板（一句话状态、现在该做什么、状态总表对应行、启动指令里的任务号），供下一个会话接力。

三条元规则：

1. **不确定就查，不要猜。** 给出你依据的链接或命令输出。
2. **做不到就说。** 测试没跑就说没跑。
3. **任务包有问题就停。** 验收标准无法达成、与设计矛盾、依赖缺失——停下来说明，不要扩大范围。

## 文档同步

- 做了影响结构的决定 → 新增 `docs/adr/NNNN-<标题>.md`（背景 / 决定 / 备选 / 后果 / 状态），并更新 `docs/adr/README.md` 索引。
- 核实了一个协议事实 → 写进 `docs/facts.md`，带日期与来源。
- 踩了一个真实的坑 → 追加到 `docs/gotchas.md`（必须是真实遇到的，不许编造）。
- 公共行为变化 → 同步 README 与配置参考；`make check-docs` 必须通过。

## 文档索引

| 文件 | 内容 |
| - | - |
| [`docs/PROGRESS.md`](docs/PROGRESS.md) | 进度看板：现在在哪、下一步做什么（每会话结束更新） |
| [`docs/00-总览.md`](docs/00-总览.md) | 一页纸：定位、路线图、怎么开始 |
| [`docs/01-设计构想.md`](docs/01-设计构想.md) | 完整设计，含兼容性契约 C1–C14 |
| [`docs/02-实施计划.md`](docs/02-实施计划.md) | 里程碑与任务包 |
| [`docs/03-工程实践手册.md`](docs/03-工程实践手册.md) | 流程、门禁、评审清单、学习闭环 |
| [`docs/04-参考资料索引.md`](docs/04-参考资料索引.md) | 参考项目与资料（带核实日期） |
| `docs/adr/` | 架构决策记录 |
| `docs/facts.md` | 已核实的协议事实 |
| `docs/gotchas.md` | 踩坑录 |
| `docs/contract-coverage.md` | 契约 → 测试名 |
| `docs/experiments/` | 实验报告与数据 |
