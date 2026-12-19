# PROGRESS · 进度看板

> 你只需要看这一个文件，就知道「现在在哪、下一步做什么」。
> 逐任务的明细与证据的权威在 [docs/tasks/README.md](tasks/README.md)。
>
> **维护规则**（AGENTS.md 工作流程）：每个任务会话结束前，由实现者刷新本文件的
> 「一句话状态」「现在该做什么」和「状态总表」对应行；里程碑收尾由人复核。
> 更新「启动指令」时必须同步其中的任务号与分支名。`make check-docs` 保证链接不死。
>
> 最后更新：2026-12-20（**T2.4a 实现完成、停在拍板**——代码/测试/基准/冒烟全过，只差两处既有测试
> 的 §8.3 追加批准；分支 `t/T2.4a-keys-usage` 六个提交未推、PR 未开）

## 一句话状态

**M2 进行中（3/5）**：T2.1 遥测底座 ✅（PR #17 → `4f22fae`）、T2.2 存储 ✅（PR #18 → `f6b1a6a`）、
**T2.3 查询与 CLI ✅（2026-12-17，PR #19 → `a3955a2`；一轮 Request changes（critical-1 测试挂钟）处置后合并）**
——`seakeep usage` / `requests` / `failures` / `request` 四命令可查 SQLite（WAL 并发读，serve 不必停）。
**T2.4a 关联键与真实 usage 入库 🔧 实现完成、待人一处拍板**：分支 `t/T2.4a-keys-usage`（红 `7c39e4a`
→ 绿 `daabf99` → README / 证据 / lint 收尾，HEAD `9371ea1`，未推）；10 万条写入 1352 → 37.6k–48.7k
行/秒；真实二进制冒烟两场景（关联键 / usage / tool_use 回链；v1 旧库升级）全对。
**唯一拦路**：生产 v2 进清单后 `TestMigrate_UpgradeToPlaceholderV2` 与 `TestMigrate_ReopenViaMigrateOnlyRunsNew`
两个既有测试实测红（任务包初判「不受影响」有误）——改法待 §8.3 追加批准，故 `make check` 未跑完、PR 未开。
T2.4b 计价待 a 合并后另给计划。M1 ✅ done，tag `v0.1` 已打。

## 现在该做什么（照着做即可）

1. **拍板一处**（手册 §8.3）：批准改 `TestMigrate_UpgradeToPlaceholderV2` / `TestMigrate_ReopenViaMigrateOnlyRunsNew`
   ——各一行，把第一步基线 `migrate(db, productionMigrations())` 改为 `migrate(db, productionMigrations()[:1])`
   （显式「只到 v1」，其余场景与断言不动）。依据与备选见 `docs/tasks/T2.4.md` 的「§8.3 披露」。
2. 批准后收尾（实现会话继续，或新开会话粘贴下方启动指令）：改两处 → `make check` 全绿（已预演：
   套用该改法后测试门全绿、lint 0 issues）→ 开 PR（base: main，描述含完整 `make check` 输出与
   「真实二进制冒烟」固定节）→ 回填审查模板 PR 号。
3. PR 开出后合并前审查照旧；T2.4a 合并后再给 T2.4b 计划。

### 启动指令（当前任务：T2.4a 收尾——改两处既有测试（已获批）→ make check → 开 PR）

```text
你在仓库 E:\githup_kaiyuan\seakeep 工作。开始前完整阅读：
1. AGENTS.md
2. docs/PROGRESS.md（进度看板——会话结束前由你刷新）
3. docs/00-总览.md
4. docs/03-工程实践手册.md 的 §1–§5 与 §8
5. docs/tasks/T2.4.md（已代笔；本次只做其中「T2.4a」节）与
   docs/01-设计构想.md 的 §8.2（关联键）与 §5（Usage 结构）；
   docs/facts.md 的 2026-12-14 取证行；真实 usage 形态见 testdata/golden/glm53-*.sse

T2.4a 的实现已全部完成并提交在分支 t/T2.4a-keys-usage 上（先 git checkout 该分支；红/绿/冒烟/基准
都在任务包证据节，不要重做）。本次只做收尾：
1. 人已批准的 §8.3 改动：internal/hub/store/migrate_test.go 的
   TestMigrate_UpgradeToPlaceholderV2 与 TestMigrate_ReopenViaMigrateOnlyRunsNew，各把第一步基线
   migrate(db, productionMigrations()) 改为 migrate(db, productionMigrations()[:1])——其余一行不动；
2. 运行 make check，把完整输出原样贴在 PR 描述里，然后开 PR（base: main）并推分支。PR 描述必须有
   「真实二进制冒烟」固定节（任务包证据节里有现成输出）与 §8.3 披露（四个既有测试的改动）。
不要合并 PR（合并只由人完成）。会话结束前：更新任务包「进度笔记」，并刷新 docs/PROGRESS.md。
```

### 审查与对抗（合并前做，任务号跟随当前任务：T2.4a → PR 号开出后回填）

```text
【审查者】你在仓库 E:\githup_kaiyuan\seakeep 工作。你是审查者，不要参考实现会话的任何记录。
阅读 AGENTS.md、docs/03-工程实践手册.md §7 评审清单、docs/tasks/T2.4.md 的「T2.4a」节，审查 <PR 号>。
验收标准逐条核对，附你实际运行的命令与原始输出；按 critical/major/minor/nit 报告问题。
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
| M1 透明管道 | v0.1 | ✅ **done（2026-12-14）**——T1.1–T1.8 + T1.7b 全部合并（tag `v0.1` → `355ad35`）；出口标志四条全部达成 |
| M2 看得见 | v0.2 | **进行中（3/5 done：T2.1、T2.2、T2.3；下一 T2.4）** |
| M3 扛得住 + 验得了 | v0.3 | 未开始（主线，不可裁） |
| M4 串得起来 | v0.4 | 未开始 |
| M5 用得起来 | v0.5 | 未开始（mini agent 已保住：裁剪顺位第 2） |
| M6 打磨与发布 | v1.0 | 未开始 |

### 第 1–2 周（2026-12-09 – 12-20）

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
| T2.3 查询与 CLI | ✅ done | PR #19 已合并（2026-12-17 → `a3955a2`，merge）：store 读侧 `queries.go`——OpenReadOnly（os.Stat 防只读静默建空库）+ 四查询具名 SQL 常量（EXPLAIN 断言引用同源常量防漂移）+ 失败口径集中一处（status>=400 或 =0）+ 分位数内存排序（诚实局限）；cli 四子命令（本地自然日窗口含今日、表格/`--json` 双形态、tabwriter stdlib 零新依赖、request 未找到 exit=1）；failures 经 `INDEXED BY` 钉走 `idx_requests_status`（优化器自由选择倾向 ts 索引，探针实证；TEMP B 树排序代价可接受）；实现 **+493 −2**、红提交独立（`fc88108` +590）；真实冒烟固定节：serve 不停六次查询 exit=0（WAL 并发读）、时区偏移诚实标注；审查：一轮 Request changes → 处置 `928b902`（**critical-1 cli 测试包级挂钟**——每日 00:00–03:00 days:1 窗口必红，审查者三次独立复现；同 PR 的 store 侧固定时钟做对了、cli 侧没照抄，挂钟坑第 3 次复发入 gotchas；变异 M1/M2 双双被抓——防漂移机制经对抗实证；nit-1/nit-2 记挂账） |
| T2.4a 关联键与真实 usage 入库 | 🔧 实现完成，**停在一处 §8.3 拍板** | 分支 `t/T2.4a-keys-usage`（未推、PR 未开）：红 `7c39e4a`（四包编译红）→ 绿 `daabf99`（实现 ≈ +710/−75）；协议层 `ResponseFacts`（只解析三类事件不累积正文）+ 非流式 `ParseResponse`；core `RequestInfo` 增上游 request-id / usage / tool_use；迁移 **v2**（requests 加 7 列 + `tool_uses` 表，回链首个携带者胜出）；插入改单事务逐行预编译——10 万条 **1352 → 37.6k–48.7k 行/秒**、批 p99 413 → 35–80ms；会话键三级回退 + `session_source`；`request <id>` 显示新字段；fuzz 172 万次 0 失败；真实冒烟两场景全对（含 v1 旧库升级）。**唯一拦路**：两个占位迁移测试被生产 v2 波及（任务包初判有误），改法待人批准 |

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
- **T2.3 审查 nit-1（挂账，归 T2.4b）**：QueryUsage 的聚合与时延是两条独立 SQL（各自 WAL 快照），窗口边界毫秒级并发写入时结果可能相差个别行——严格一致用单个只读事务包住；个人流量无实际影响；T2.4b 给 usage 聚合加真实 token/金额时一并处理
- T2.3 审查 nit-2：usage/failures 的 --days 无上界（--days 100000 语义只是「since 很早」，保留期已清理，无害）——已记录，无需处理
- **PR #20（主线杂项，非任务包；2026-12-19 合并 → `588e281`）**：C2 契约测试抗 CI 噪声——2026-12-16 macos CI 单点红（`TestContract_C2_StreamNotBuffered` 的 5 ms 绝对阈值把 runner 调度噪声误判成「网关缓冲流」，本地实测滞后 max 1.2 ms）；失败线改为从被测属性推导（一个帧间隔 + 相邻到达交错断言），不删不跳过契约测试，§8.3 已在 PR 置顶披露；时间敏感家族第 4 例已入 gotchas
- **T2.2 吞吐归因更正（2026-12-20，T2.4a 计划期探针）**：1352 行/秒的瓶颈是「多行 VALUES + 编号占位符 `?N`」的语句形态，不是 modernc 的 INSERT 本身——逐行（预编译）插入快约 45 倍（本机探针，非基准）→ **T2.4a 已重测：37.6k–48.7k 行/秒（三轮基准），T6.1 基线以任务包证据节为准**
- **T2.4a 实现期更正（2026-12-20）**：任务包初稿判定「`TestMigrate_UpgradeToPlaceholderV2` / `TestMigrate_ReopenViaMigrateOnlyRunsNew` 不受生产 v2 影响」有误——两测试第一步都用生产清单建库，清单到 v2 后占位 v2 被按版本号跳过。教训：给「既有测试是否受影响」下结论前，把清单真的改掉跑一遍

## 排期位置与保险

第 **2** 周 / 15 周（2026-12-09 起算；2026-12-20 是第 2 周最后一天）。实际进度领先 02 §5 排期约两周（T2.3–T2.5 原排在第 4 周）。缓冲规则：整体顺延 ≤ 2 周，超过或连续两周投入 < 4 h
→ 启用 [02 §8 裁剪线](02-实施计划.md#8-裁剪线)（第 1 裁剪项：Web UI；mini agent 顺位第 2，已保住）。
M1 出口的学习检查点：合上电脑手写 60 行 SSE 解析器（对照 `internal/sse/decoder.go`）；
自检题：「上游每 20 秒才发一个 ping，你的网关要做什么？」
