# PROGRESS · 进度看板

> 你只需要看这一个文件，就知道「现在在哪、下一步做什么」。
> 逐任务的明细与证据的权威在 [docs/tasks/README.md](tasks/README.md)。
>
> **维护规则**（AGENTS.md 工作流程）：每个任务会话结束前，由实现者刷新本文件的
> 「一句话状态」「现在该做什么」和「状态总表」对应行；里程碑收尾由人复核。
> 更新「启动指令」时必须同步其中的任务号与分支名。`make check-docs` 保证链接不死。
>
> 最后更新：2026-12-16（**T2.3 审查中（PR #19）**——查询四命令 + 读侧 queries；合并后 M2 3/5）

## 一句话状态

**M2 进行中（2/5）**：T2.1 遥测底座 ✅ done（2026-12-15，PR #17 → `4f22fae`）；**T2.2 存储 ✅ done（2026-12-16，PR #18 → `f6b1a6a`；一轮 Request changes 处置后合并：critical-1 生产驱动注册 + 冒烟固定节、minor-1 样本有界、nit×3）**——SQLite schema v1 + 迁移器（占位 v2 升级验证）、单写者批量（500 行/200ms）、claim.db 独占哨兵（双 serve 清晰报错）、WAL 强杀恢复、保留期 14 天、10 万条基准 1352 行/秒（p99 批时延 413ms，瓶颈=modernc 纯 Go INSERT 本身）；serve `--data-dir`（默认关）；**红阶段测试独立成提交**（nit-1 流程先例首兑现）。**T2.3 查询与 CLI 审查中（PR #19，2026-12-16）**：store 读侧 `queries.go`（OpenReadOnly 只读连接——os.Stat 先判存在防静默建空库；四查询具名 SQL 常量，EXPLAIN 走线断言引用同源常量防漂移；失败口径集中一处 status>=400 或 =0）+ cli 四子命令 `usage`/`requests`/`failures`/`request`（本地自然日窗口含今日并标注时区偏移、表格/`--json` 双形态、WAL 并发读 serve 不必停、request 未找到明确错误 exit=1）；failures 经 `INDEXED BY` 钉走 `idx_requests_status`（优化器自由选择倾向 ts 索引，探针实证）；实现 +493 −2、红提交独立（`fc88108`）、真实冒烟固定节全对。下一步：审查 PR #19 → 人合并 → T2.4 关联键与计价。——有界总线（永不阻塞/丢弃精确）、7 指标 + `/metrics`、slog JSON 日志、core FirstByte、双路口径（录制同步/遥测走总线）；一轮 Request changes 处置后合并（critical-1 gate 化重写、major-1 白名单补 2 行、minor-1/2 数字更正入 gotchas）。M1 ✅ 完成待人打 tag `v0.1`。

## 现在该做什么（照着做即可）

1. **打 tag**（人执行，M1 出口最后一手，若还没打）：`git tag -a v0.1 -m "M1 透明管道：Claude Code 经网关无感" && git push origin v0.1`；
2. 开一个**新的**编码 Agent 会话**审查 PR #19**（T2.3 查询与 CLI；粘贴下方审查指令；对抗指令可选并行）；
3. 审查通过后由**人**合并 PR #19；实现会话做合并后落账（任务包 done + 合并哈希、看板、删分支），下一任务 **T2.4 关联键与计价**。

### 启动指令（当前任务：T2.3 查询与 CLI——PR #19 审查中）

```text
你在仓库 E:\githup_kaiyuan\seakeep 工作。你是审查者，不要参考实现会话的任何记录。
阅读 AGENTS.md、docs/03-工程实践手册.md §7 评审清单、docs/tasks/T2.3.md，审查 PR #19。
验收标准逐条核对（每命令临时库测试 / EXPLAIN 走线断言 / 表格与 --json 双输出 /
真实二进制冒烟），附你实际运行的命令与原始输出；按 critical/major/minor/nit 报告问题。
报告完成后，在 PR 上留下正式 review（Approve 或 Request changes）。只报告，不修改实现。

【对抗者】你在仓库 E:\githup_kaiyuan\seakeep 工作。你是对抗者，唯一任务是写新测试让实现失败：
并发、边界、模糊输入、超限值。不修改实现代码；每个新测试注明它攻击什么。
跑 make check，如实报告哪些变红、哪些扛住了。
```

## 状态总表

### 里程碑（完成标志见 [02 §3](02-实施计划.md#3-里程碑总览)）

| 里程碑 | 版本 | 状态 |
| - | - | - |
| M0 立项与环境 | — | ✅ done（2026-12-09，CI 线上全绿） |
| M1 透明管道 | v0.1 | ✅ **done（2026-12-14）**——T1.1–T1.8 + T1.7b 全部合并（tag 待人打）；出口标志四条全部达成 |
| M2 看得见 | v0.2 | **进行中（2/5 done：T2.1、T2.2；T2.3 审查中 PR #19）** |
| M3 扛得住 + 验得了 | v0.3 | 未开始（主线，不可裁） |
| M4 串得起来 | v0.4 | 未开始 |
| M5 用得起来 | v0.5 | 未开始（mini agent 已保住：裁剪顺位第 2） |
| M6 打磨与发布 | v1.0 | 未开始 |

### 本周（2026-12-09 – 12-15）

| 任务 | 状态 | 备注 |
| - | - | - |
| T1.1 SSE 解析器 | ✅ done | PR #1；验收线拍板修订为 ≥260 MB/s 中位（任务包有记录） |
| T1.2 Anthropic 适配层 | ✅ done | PR #4/#5 已合并（2026-12-09，审查通过）；覆盖率 92.3%，ping 事实入 facts.md |
| T1.3 mock 假上游 | ✅ done | PR #6/#7 已合并（2026-12-10）；2026-12-11 事后审计达标；major-1 数据竞争修复 PR #9 已合并（2026-12-11，issue #8 关闭） |
| T1.4 代理核心·请求侧 | ✅ done | PR #10 已合并（2026-12-12，squash → 1092cc9）：一轮审查 Request changes 后处置完毕（major-1 修复 + minor-1 开 issue），覆盖率 89.4%→89.9% |
| T1.5 代理核心·流式泵 | ✅ done | PR #12 已合并（2026-12-13 → `47966c7`）：一轮 Request changes 审查处置完毕（critical-1 CI 红灯 + major-1 写截止语义重排 + minor-1/2/3），终态覆盖率 core 90.5%/sse 97.2%、实现 239 行；**并入挂账随合并自动关闭**（issue #2 sse 帧配额选 A、issue #11 响应头超时 120s、minor-2 调用点断言） |
| T1.6 契约测试集 | ✅ done | PR #13 已合并（2026-12-13 → `e993727`）：13 条 `TestContract_*`（C1–C10/C12–C14）黑盒固化 + mock↔泵端到端；**变异抽样 3/3 全被抓**；一轮审查 **Approve**——2 minor 已处置（C10 补 400 子用例、413/400/502 三形态齐测；变异「不受累」说法按全包红名单更正：M1→HeaderMatrix、M2→+Parity、M3→+UpstreamErrorPassthrough/TestCopyResponseHeader），nit-1 记挂账、nit-2 已改。注：看板的 Approve 落账提交（`d7ec0bf`）因合并时序滞留远端分支未进 main，内容已由本行收编 |
| T1.7 录制器 | ✅ done | PR #14 已合并（2026-12-13 → `bc3cd9d`）：JSONL 一行一请求、UTC 按日滚动、五类密钥脱敏**先全量脱敏后截断**、写失败计数自愈、头白名单（C12 全集）；红→绿（`422e592` 实测 7 败→`2a87caa`）、覆盖率 **96.8%**、实现 281 insertions；**零核心 diff**（订阅接线归 serve 任务）；审查：一轮 Request changes（major-1 跨界残段/base64 豁免两个泄漏口）→ 处置 `e19f5d5`（修复 + `TestRecord_RedactBeforeTruncate` 回归 + tchar 全集 + 证据数字更正 + gotchas 元规则）→ 复审 **Approve**（探针重放 + 顺序回退变异双向验证闭环） |
| T1.8 接真实 Claude Code | ✅ done | PR #16 已合并（2026-12-14 → `055dc33`）：真实会话经 serve 无感跑通（GLM/BigModel，7 请求录制，2×200 完整流）；验收 1 TTFT p99 1.76/1.61ms<5ms；验收 2 金样本 4 条入库（TestGoldenSamplesParse 过，人已批准）；验收 3 facts.md 待复核 1 第一半结清 + BigModel 403 非标准信封新事实；OTel 同值比对挂 T2.x；M1 出口四标志全部达成（无感 ✓ 覆盖表+变异抽检 ✓ 金样本 ✓ 开销 ✓） |
| T1.7b serve 接线 | ✅ done | PR #15 已合并（2026-12-14 → `e3eb75f`）：`seakeep serve` 装配 Proxy + 录制器（默认只听 127.0.0.1:8787、非回环装配期拒绝、上游只来自配置、录制默认关）；core 请求级 hook `OnRequestDone` 每请求恰一次 + 有界响应捕获；红→绿 12 测试、覆盖率 core **92.3%**、实现 385 insertions；root_test.go 移出 serve 已 §8.3 披露；冒烟（真实二进制 + mock 上游）全对；审查 **Approve**（变异 M1/M2 钉住恰一次与回环校验；冒烟含 base64 意外实测）——minor×3 处置后合并（口径段更正/Err 语义注释/doc.go 白名单措辞），nit×3 记录（nit-1 已改，nit-2/3 归 T2.x） |
| T2.1 遥测底座 | ✅ done | PR #17 已合并（2026-12-15 → `4f22fae`，merge 非 squash）：`internal/telemetry` 有界总线（Publish 永不阻塞、丢弃精确计数、Close 排空）+ 7 指标独立 Registry（标签 ⊆ {code,stream,kind}，模型名不进标签）+ slog JSON 请求日志；serve `/metrics` 本地端点 + recordAdapter 双路（同步录制保 T1.7 不丢行 / 遥测走总线）；core `RequestInfo.FirstByte`（零 hook 零包装）；覆盖率 telemetry **98.1%** / record 96.9% / core 92.1% / cli 74.7%，实现 **+504/−47**；审查：一轮 Request changes → 处置 `326df00`（critical-1 gate 化重写 `-race -count=30` 0 败 + CI 四门全绿、major-1 白名单补 prometheus/common + client_model、minor-1/2 数字更正入 gotchas、nit-1 采纳为流程先例、nit-2 留观察、nit-3 随 critical 消除）；**挂账兑现 2 件**（T1.6 nit-1 helper 抽 `testing_helpers_test.go` 纯移动 §8.3 披露、T1.7 复审 nit 截断标记按脱敏后长度两方向回归）；冒烟（真实二进制 + mock：200 流 / 502 两路径）全对 |
| T2.2 存储 | ✅ done | PR #18 已合并（2026-12-16 → `f6b1a6a`，merge）：`internal/hub/store`——schema_migrations 严格递增迁移器 + v1.sql 内嵌（requests 一表 + §8.2 关联键列可空备好 + 三索引；范围裁剪显式记录）；单写者批量 500 行/200ms；claim.db BEGIN EXCLUSIVE 独占哨兵（双 serve 第二进程 300ms 内清晰报错，OS 锁随进程死亡自动释放）；WAL + synchronous=NORMAL；保留期 14 天（开库 + 每小时）；Handle 有界入队丢弃计数；serve `--data-dir`（默认关，closer 顺序 bus→store）；覆盖率 store **84.2%**；四验收全过（10 万条 1352 行/秒 p99 批时延 413ms 入证据节、强杀 WAL 恢复、双 serve、占位 v2 升级）；**红阶段测试独立成提交（nit-1 先例首兑现）**；脚手架/时序缺陷 5 处实测修复（任务包证据节）；审查：一轮 Request changes → 处置 `ead47f0`（**critical-1 生产二进制 sqlite 驱动未注册 `--data-dir` 即死**——门禁盲区：测试自 import 驱动+交叉编译不运行+本 PR 缺真实冒烟节，修复后三步冒烟复验；minor-1 时延样本封顶 4096、nit-1 gate sync.Once 兜底快红、nit-2 BatchSize 上限 1310 装配期拒绝、nit-3 看板文案）；「真实二进制冒烟」恢复为 PR 固定节（先例回填） |
| T2.3 查询与 CLI | 🔄 in-review | PR #19（2026-12-16 开出，待审查）：store 读侧 `queries.go`——OpenReadOnly（os.Stat 防只读静默建空库）+ 四查询具名 SQL 常量（EXPLAIN 断言引用同源常量防漂移）+ 失败口径集中一处（status>=400 或 =0）+ 分位数内存排序（诚实局限）；cli 四子命令（本地自然日窗口含今日、表格/`--json` 双形态、tabwriter stdlib 零新依赖、request 未找到 exit=1）；failures 经 `INDEXED BY` 钉走 `idx_requests_status`（优化器自由选择倾向 ts 索引，探针实证；TEMP B 树排序代价可接受）；实现 **+493 −2**、红提交独立（`fc88108` +590）、两包 60 测试 0 失败（`-race`）、make check 全绿；真实冒烟固定节：serve 不停六次查询 exit=0（WAL 并发读）、时区偏移诚实标注、`request 999` 明确错误 exit=1 |

## 挂账与待决

- [issue #2](https://github.com/wzxsdf/seakeep/issues/2)：internal/sse 的 dataBuf 无帧级上限（评审 R3）→ ✅ 已修复合并并关闭（PR #12 → `47966c7`，2026-12-13；**选 A：解析器自身有界**，`ErrFrameTooLong` 默认 16 MiB）
- [issue #3](https://github.com/wzxsdf/seakeep/issues/3)：CI 的 Node.js 20 弃用告警 → M1 出口前顺手升级 actions 版本
- [issue #8](https://github.com/wzxsdf/seakeep/issues/8)：mock Generator 并发数据竞争（T1.3 事后审计 major-1）→ ✅ 已修复并合并（PR #9，2026-12-11，issue 已自动关闭）
- **serve 接线（T1.8 硬前置，挂账兑现）**：✅ 已合并兑现（PR #15 → `e3eb75f`，2026-12-14）——`seakeep serve` 最小闭环 + core 请求级 hook（T1.7 口径 1 落点）
- **T1.7 复审 nit（非阻塞挂账）**：`Recorder` 的 `cl.Truncated` 按原始 body 长度判定而截断作用于脱敏后 body——短密钥→长占位符的膨胀在极限边缘可切尾而标记仍为 false（纯标记精度，无安全影响）→ ✅ 已随 T2.1 兑现：`encodeBody` 按**脱敏后**长度返回 truncated，两方向回归测试先红后绿
- **流程欠账（审计 minor-1）**：T1.3 的 PR #6/#7 合并前未经 review——T1.4 起恢复合并前审查（T1.4/T1.5 一轮 Request changes 处置后合并；T1.6/T1.7/T1.7b Approve 后合并），**连续五个任务已清偿，固化为默认流程**
- T1.1 验收线修订记录：人拍板选 A（原 ≥300 MB/s 不可稳定复现）——先例：验收标准可以修订，但必须留拍板记录与测量规程
- T1.2 实现代码 784 行 > 400 硬规则：人拍板拆两个 PR（#4/#5）——先例：大任务包的拆分拍板同样留痕
- **硬规则修订（2026-12-09 人拍板）**：实现代码 diff 上限 400 → **800** 行（手册 §8.2 有记录）——T1.2/T1.3 两个真实任务体量均超 400，原阈值过细；「超了就拆」机制不变
- testutil 迁移挂账（T3.1）：T1.1 的 math/rand、T1.2 的 RetryAfter now 参数、T1.3 的 Recorder time.Now（审计 minor-3）、T1.4 测试的固定种子 math/rand、T1.5 泵写截止 time.Now、T1.7 的 Config.Now（缺省 time.Now，构造时已可注入），届时统一接入注入接口
- [issue #11](https://github.com/wzxsdf/seakeep/issues/11)：上游响应头超时缺失（T1.4 审查 minor-1）→ ✅ 已随 PR #12 合并落地并关闭（2026-12-13；`ResponseHeaderTimeout` 默认 120s，覆盖非流式）；流内 idle/总时长超时归 T3.3
- **T1.4 审查 minor-2**：请求侧逐跳头剥离只有白盒测试、无调用点行为断言（变异 M1 存活）→ ✅ 已随 PR #12 合并落地并关闭（2026-12-13；`TestBuildUpstreamRequest_StripsHopByHop`，新增函数不改既有测试）
- **T1.6 审查 nit-1（挂账）**：契约测试复用同包行为测试文件的 10 个 helper（`mustURL`/`startProxy`/`newCaptureUpstream`/`sseFrame`/`readFrameArrivals` 等），行为层重构获授权、会连带契约层编译失败 → ✅ 已随 T2.1 兑现：11 个跨文件 helper 抽到中立文件 `testing_helpers_test.go`（纯移动，§8.3 披露）
- **T2.1 审查 nit-1（流程先例，2026-12-15 采纳）**：红阶段测试独立提交（T1.4–T1.7b 先例）——T2.1 测试与实现同提交致红证据不可由提交史复核，**T2.2 起恢复**
- count_tokens 兜底估算口径（mock 每 4 字节 1 token）与官方口径差异 → facts.md 待复核 3（T3.6）
- **T2.3 审查 nit-1（挂账，归 T2.4+ 顺手）**：QueryUsage 的聚合与时延是两条独立 SQL（各自 WAL 快照），窗口边界毫秒级并发写入时结果可能相差个别行——严格一致用单个只读事务包住；个人流量无实际影响
- T2.3 审查 nit-2：usage/failures 的 --days 无上界（--days 100000 语义只是「since 很早」，保留期已清理，无害）——已记录，无需处理

## 排期位置与保险

第 **1** 周 / 15 周（2026-12-09 起算）。缓冲规则：整体顺延 ≤ 2 周，超过或连续两周投入 < 4 h
→ 启用 [02 §8 裁剪线](02-实施计划.md#8-裁剪线)（第 1 裁剪项：Web UI；mini agent 顺位第 2，已保住）。
M1 出口的学习检查点：合上电脑手写 60 行 SSE 解析器（对照 `internal/sse/decoder.go`）；
自检题：「上游每 20 秒才发一个 ping，你的网关要做什么？」
