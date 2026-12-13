# PROGRESS · 进度看板

> 你只需要看这一个文件，就知道「现在在哪、下一步做什么」。
> 逐任务的明细与证据的权威在 [docs/tasks/README.md](tasks/README.md)。
>
> **维护规则**（AGENTS.md 工作流程）：每个任务会话结束前，由实现者刷新本文件的
> 「一句话状态」「现在该做什么」和「状态总表」对应行；里程碑收尾由人复核。
> 更新「启动指令」时必须同步其中的任务号与分支名。`make check-docs` 保证链接不死。
>
> 最后更新：2026-12-13（**T1.6 一轮审查 Approve + 处置完毕**——2 minor 已修（C10 补 400 子用例、变异红名单更正）、2 nit 落账，tip `d9098b4` CI 四门绿；PR #13 待对抗与合并）

## 一句话状态

**M1 · 透明管道，进行中（5/8）**——T1.1–T1.5 已合并；**T1.6 · 契约测试集实现+审查完毕**（13 条 `TestContract_*` 黑盒固化 + mock↔泵端到端，变异抽样 3/3 全被抓；审查者独立复核后 **Approve**，2 minor 已处置、CI 四门绿），PR #13 待对抗与人工评审合并；下一步：对抗者 → 合并 PR #13 → T1.7 · 录制器。

## 现在该做什么（照着做即可）

1. 开一个**新的**对抗者会话，把下方「审查与对抗」模板的**第二段**粘给它——审查者已 Approve（2026-12-13），对抗是合并前最后一道；
2. 你读测试与 diff（手册 §11 学习闭环：先测试后实现、让实现者讲不懂的行），批准后在 GitHub 上合并 PR #13；
3. 合并后，在 `E:\githup_kaiyuan\seakeep` 打开**新的**编码 Agent 会话实现 T1.7；
4. 粘贴下方「启动指令」（任务号已填 T1.7）；T1.7 任务包若不存在，由实现会话按手册 §4 步骤 1 代笔起草（T1.4–T1.6 先例）；它先给 ≤ 15 行计划，你**确认后**它才写码。

### 启动指令（当前任务：T1.7，T1.6 合并后再粘贴）

```text
你在仓库 E:\githup_kaiyuan\seakeep 工作。开始前完整阅读：
1. AGENTS.md
2. docs/PROGRESS.md（进度看板——会话结束前由你刷新）
3. docs/00-总览.md
4. docs/03-工程实践手册.md 的 §1–§5
5. docs/tasks/T1.7.md 与 docs/02-实施计划.md 的 T1.7

本次只做 T1.7。在分支 t/T1.7-recorder 上工作。按手册的任务生命周期执行：
先用不超过 15 行说明你的实现计划（改哪些文件、测试清单、新依赖），
等我确认后再写代码。测试先行。完成后运行 make check，把完整输出
原样贴在 PR 描述里，然后开 PR（base: main）。
会话结束前：更新任务包「进度笔记」，并刷新 docs/PROGRESS.md
（一句话状态、下一步、状态表对应行、启动指令里的任务号）。
```

### 审查与对抗（合并前做——审查者已 Approve（2026-12-13，报告在 PR #13）；**当前待做：对抗者**）

```text
【审查者】你在仓库 E:\githup_kaiyuan\seakeep 工作。你是审查者，不要参考实现会话的任何记录。
阅读 AGENTS.md、docs/03-工程实践手册.md §7 评审清单、docs/tasks/T1.6.md，审查 PR #13。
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
| M1 透明管道 | v0.1 | **进行中 5/8**（T1.1 ✅ T1.2 ✅ T1.3 ✅ T1.4 ✅ T1.5 ✅；T1.6 in-review；下一任务 T1.7） |
| M2 看得见 | v0.2 | 未开始 |
| M3 扛得住 + 验得了 | v0.3 | 未开始（主线，不可裁） |
| M4 串得起来 | v0.4 | 未开始 |
| M5 用得起来 | v0.5 | 未开始（mini agent 已保住：裁剪顺位第 2） |
| M6 打磨与发布 | v1.0 | 未开始 |

### 本周（2026-12-09 – 12-13）

| 任务 | 状态 | 备注 |
| - | - | - |
| T1.1 SSE 解析器 | ✅ done | PR #1；验收线拍板修订为 ≥260 MB/s 中位（任务包有记录） |
| T1.2 Anthropic 适配层 | ✅ done | PR #4/#5 已合并（2026-12-09，审查通过）；覆盖率 92.3%，ping 事实入 facts.md |
| T1.3 mock 假上游 | ✅ done | PR #6/#7 已合并（2026-12-10）；2026-12-11 事后审计达标；major-1 数据竞争修复 PR #9 已合并（2026-12-11，issue #8 关闭） |
| T1.4 代理核心·请求侧 | ✅ done | PR #10 已合并（2026-12-12，squash → 1092cc9）：一轮审查 Request changes 后处置完毕（major-1 修复 + minor-1 开 issue），覆盖率 89.4%→89.9% |
| T1.5 代理核心·流式泵 | ✅ done | PR #12 已合并（2026-12-13 → `47966c7`）：一轮 Request changes 审查处置完毕（critical-1 CI 红灯 + major-1 写截止语义重排 + minor-1/2/3），终态覆盖率 core 90.5%/sse 97.2%、实现 239 行；**并入挂账随合并自动关闭**（issue #2 sse 帧配额选 A、issue #11 响应头超时 120s、minor-2 调用点断言） |
| T1.6 契约测试集 | 🔄 in-review | PR #13（2026-12-13）：13 条 `TestContract_*`（C1–C10/C12–C14）黑盒固化 + mock↔泵端到端（T1.5 挂账兑现）；**变异抽样 3/3 全被抓**（丢 beta 值→C5、system 合并→C8、retry-after 日期→C6）；覆盖表落真实测试名（C11 留 T3.3/T4.6）；一轮审查 **Approve**——2 minor 已处置（C10 补 400 子用例、413/400/502 三形态齐测；变异「不受累」说法按全包实测更正），nit-1 记挂账、nit-2 已改；处置 tip `d9098b4`，CI 四门绿（run 49102305214） |

## 挂账与待决

- [issue #2](https://github.com/wzxsdf/seakeep/issues/2)：internal/sse 的 dataBuf 无帧级上限（评审 R3）→ ✅ 已修复合并并关闭（PR #12 → `47966c7`，2026-12-13；**选 A：解析器自身有界**，`ErrFrameTooLong` 默认 16 MiB）
- [issue #3](https://github.com/wzxsdf/seakeep/issues/3)：CI 的 Node.js 20 弃用告警 → M1 出口前顺手升级 actions 版本
- [issue #8](https://github.com/wzxsdf/seakeep/issues/8)：mock Generator 并发数据竞争（T1.3 事后审计 major-1）→ ✅ 已修复并合并（PR #9，2026-12-11，issue 已自动关闭）
- **流程欠账（审计 minor-1）**：T1.3 的 PR #6/#7 合并前未经 review——T1.4 实现了合并前审查（PR #10 一轮审查+处置后合并）；T1.5 延续（PR #12 一轮 Request changes 处置后合并）；T1.6 起延续
- T1.1 验收线修订记录：人拍板选 A（原 ≥300 MB/s 不可稳定复现）——先例：验收标准可以修订，但必须留拍板记录与测量规程
- T1.2 实现代码 784 行 > 400 硬规则：人拍板拆两个 PR（#4/#5）——先例：大任务包的拆分拍板同样留痕
- **硬规则修订（2026-12-09 人拍板）**：实现代码 diff 上限 400 → **800** 行（手册 §8.2 有记录）——T1.2/T1.3 两个真实任务体量均超 400，原阈值过细；「超了就拆」机制不变
- testutil 迁移挂账（T3.1）：T1.1 的 math/rand、T1.2 的 RetryAfter now 参数、T1.3 的 Recorder time.Now（审计 minor-3）、T1.4 测试的固定种子 math/rand、T1.5 泵写截止 time.Now，届时统一接入注入接口
- [issue #11](https://github.com/wzxsdf/seakeep/issues/11)：上游响应头超时缺失（T1.4 审查 minor-1）→ ✅ 已随 PR #12 合并落地并关闭（2026-12-13；`ResponseHeaderTimeout` 默认 120s，覆盖非流式）；流内 idle/总时长超时归 T3.3
- **T1.4 审查 minor-2**：请求侧逐跳头剥离只有白盒测试、无调用点行为断言（变异 M1 存活）→ ✅ 已随 PR #12 合并落地并关闭（2026-12-13；`TestBuildUpstreamRequest_StripsHopByHop`，新增函数不改既有测试）
- **T1.6 审查 nit-1（挂账）**：契约测试复用同包行为测试文件的 10 个 helper（`mustURL`/`startProxy`/`newCaptureUpstream`/`sseFrame`/`readFrameArrivals` 等），行为层重构获授权、会连带契约层编译失败 → M1 出口前抽到中立文件 `testing_helpers_test.go`
- count_tokens 兜底估算口径（mock 每 4 字节 1 token）与官方口径差异 → facts.md 待复核 3（T3.6）

## 排期位置与保险

第 **1** 周 / 15 周（2026-12-09 起算）。缓冲规则：整体顺延 ≤ 2 周，超过或连续两周投入 < 4 h
→ 启用 [02 §8 裁剪线](02-实施计划.md#8-裁剪线)（第 1 裁剪项：Web UI；mini agent 顺位第 2，已保住）。
M1 出口的学习检查点：合上电脑手写 60 行 SSE 解析器（对照 `internal/sse/decoder.go`）；
自检题：「上游每 20 秒才发一个 ping，你的网关要做什么？」
