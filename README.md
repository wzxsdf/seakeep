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
[docs/02-实施计划.md](docs/02-实施计划.md)。当前真实可用的子命令：`serve`（透明代理）与
`mock`（脚本化假上游），以及查询五命令 `usage` / `requests` / `failures` / `request` /
`cache`（M2）；`chaos` / `lab` / `check` / `agent` 仍是占位桩——这是刻意的诚实，不是遗漏。

## 30 秒试用（M1：透明管道）

```bash
go build -o seakeep ./cmd/seakeep
./seakeep serve                       # 默认只听 127.0.0.1:8787，上游官方 API
# 另开终端，把 Claude Code 指过来（不改全局配置）：
ANTHROPIC_BASE_URL=http://127.0.0.1:8787 claude -p "三句话总结 docs/00-总览.md" \
  --settings '{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8787"}}'
```

- 网关逐字节透传（契约 C1–C14，见 `docs/contract-coverage.md`）；鉴权由客户端自带，
  网关不解析不落盘。
- `curl 127.0.0.1:8787/metrics`：Prometheus 文本格式的请求/时长/TTFT/token 指标
  （标签只有有限集合：状态码 × 是否流式——模型名等高基数字段不进标签）。
- 可选：`--record-dir <dir>` 按日滚动写 JSONL 元数据（默认关；`--record-content`
  开启正文并经脱敏）；`--data-dir <dir>` 事件元数据入 SQLite（默认关；正文永不入，
  双 serve 同目录会被拒绝）；`--log-level <debug|info|warn|error>` JSON 日志到 stderr。

## 查询本地数据（M2）

serve 以 `--data-dir <dir>` 运行后，同一目录可随时查询——serve 不必停（WAL 并发读）：

```bash
./seakeep usage --data-dir <dir>                        # 今日用量：请求数/失败数/tokens/时延 p50/p95/max
./seakeep usage --data-dir <dir> --days 7 --json        # 回看 7 天（本地自然日，含今日；JSON 带时区偏移）
./seakeep usage --data-dir <dir> --prices prices.json   # 另出估算金额（价格表格式见下）
./seakeep requests --data-dir <dir> --limit 20          # 最近请求（id 是跨进程稳定的行号）
./seakeep failures --data-dir <dir>                     # 失败请求：status>=400 或未达上游
./seakeep request 42 --data-dir <dir>                   # 单条详情（未找到则明确报错、非零退出）
./seakeep cache --data-dir <dir>                        # 缓存健康：窗口命中率与按会话拆分
./seakeep cache --data-dir <dir> --session <id>         # 逐轮时间线（每轮标注相邻请求的变化层）
```

`request <id>` 同时显示这条请求的关联键（会话 / Agent / 提示 / 客户端请求 / trace，及上游
`request-id`）、上游给的真实 tokens（输入 / 输出 / 缓存读 / 缓存写 5m / 1h）与工具调用关系
（它产出的 tool_use → 哪条请求携带了 tool_result）。会话键按「请求头 → 请求体
`metadata.session_id` → `metadata.user_id` 的 `_session_<uuid>` 段」依次回退，`--json` 里的
`session_source` 标明每条键的来源。

`usage` 同时给出窗口内真实 tokens 的合计与按模型拆分（`--json`：五个 `*_tokens` 键与
`by_model`）。带 `--prices <文件>` 时另出**估算金额**——库里只存 token，金额在查询时按价格表算，
改价后重跑即重算；模型不在价格表里的请求单列为「未计价」，不按 0 计。价格表是用户自己维护的
JSON（UTF-8），二进制不内置任何厂商价格：

```json
{
  "currency": "CNY",
  "unit": "per_million_tokens",
  "models": {
    "glm-5.3": { "input": 1, "output": 2, "cache_read": 0.5, "cache_write_5m": 1.25, "cache_write_1h": 2 }
  }
}
```

（数字是假值。）`currency` 是 ISO 4217 形状的三字母码，只作标注、不换算；`unit` 只认
`per_million_tokens`；五类单价必填，不适用写 `0`。缺项、负数、键名拼错、未知键都在加载时报错
并指出哪个模型哪个字段（命令非零退出）。`--json` 追加的 `cost` 键：`currency` /
`estimated_total` / `priced_requests` / `unpriced_requests` / `by_model`（不在价格表里的模型其
`estimated_amount` 为 `null`）；不带 `--prices` 时 `cost` 为 `null`。

`cache` 回答「缓存怎样」：窗口命中率 = 缓存读 ÷（未缓存输入 + 缓存读 + 缓存写 5m/1h），
只统计拿到上游 usage 的请求（`--json` 的 `hit_rate` 在无可计请求时为 `null` 不是 0）；
按会话拆分与 `--session` 逐轮时间线里，每轮标注相邻两次请求的**变化层**（system / tools 变化、
对话仅追加 / 前缀变化）——依据是网关对请求体算的分层**结构哈希**：只存 16 位截短 SHA-256、
不存内容也不可反推（ADR-0009）；哈希序列每层最多 256 项（保留前缀），超长对话尾部未比对时
逐轮结果如实标注 `tail_unverified`。纯追加但距上一轮超过其缓存 TTL（5m/1h，取上一轮写入类型）的
轮次会给出**「疑似过期」提示**——间隔按收尾时刻计，是「真过期」的充分不必要条件（不误报、可能
漏报），见 [E5 报告](docs/experiments/E5-cache-miss-attribution.md) 的局限节。

每命令缺省为人读表格，`--json` 为机器可读单行 JSON。只存元数据不存内容（ADR-0009）。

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
