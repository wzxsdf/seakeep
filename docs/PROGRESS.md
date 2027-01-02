# PROGRESS · 进度看板

> 你只需要看这一个文件，就知道「现在在哪、下一步做什么」。
> 逐任务的明细与证据的权威在 [docs/tasks/README.md](tasks/README.md)。
>
> **维护规则**（AGENTS.md 工作流程）：每个任务会话结束前，由实现者刷新本文件的
> 「一句话状态」「现在该做什么」和「状态总表」对应行；里程碑收尾由人复核。
> 更新「启动指令」时必须同步其中的任务号与分支名。`make check-docs` 保证链接不死。
>
> **交接惯例（2026-12-30 人定）**：每次执行完成后（落账 / 开 PR / 处置审查意见 / 开新段），
> 会话答复末尾必须附带下方「审查与对抗」节里**当前待审项的提示词原文**，让人一眼看到
> 「需要审查了」并可直接取用发起审查。
>
> 最后更新：2027-01-03（**T4.2 🔧 in review——[PR #42](https://github.com/wzxsdf/seakeep/pull/42) 已开出**（trace 续接：网关 attempt Span 挂入站 traceparent 上下文——方案 B 手写最小 span 走既有总线 → `otlp_spans`，service_name 区分两侧；红 `4b279dd` +492（10 测试）→ 绿 `bcba4f9` 实现 +189/−1 → fuzz `4b54543`；变异 3/3 逐字红、core 全量 `-race -count=10` 绿、`FuzzParseTraceparent` 115 万次 0 失败、make check 六门绿、**真实二进制冒烟 LINEAGE=ok**——一条 trace 双视角落库）；
> 上一条：**T4.1 ✅ 整体 done——[PR #41](https://github.com/wzxsdf/seakeep/pull/41) → `3a19d1b`（审查 Approve 合并前零动作；合并提交 CI 四门绿 4m21s）**；
> 原 2027-01-01 记录：**T3.7 ✅ 整体 done——b 段 [PR #39](https://github.com/wzxsdf/seakeep/pull/39) → `f7834e5`（审查 Approve 合并前零动作：三专项全过——恰一次纪律逐点核清 / recover 两形态 + `Probes=1` 判别器 / `--retry-govern` 零改动专测 + E3 端到端 16≪40 逐字复现 counter 9·attempts 16；六变异全红逐字、五相冒烟复现间隔闸 [510,501,500]ms、四包 coverage 逐字；nit×3 记录项随落账入账），a 段 [PR #38](https://github.com/wzxsdf/seakeep/pull/38) → `caa7d08f`；合并提交 CI 四门绿 3m2s）——**M3 ✅ done 8/8，里程碑收口**（出口标志复核 + tag `v0.3` 待人）；
> **M4 2/6（T4.1 ✅ → `0f96445`+`3a19d1b`；T4.2 🔧 in review（[PR #42](https://github.com/wzxsdf/seakeep/pull/42)））**；
> windows TTFT 修复 A/B、`TestPump` 竞态修复（**已第 4 次复发**，见挂账——**当前最高优先级待拍板**）两案仍待拍板；
> 真实会话×4（E5 回填、T3.2 验收 4、T3.3 验收 3 真实客户端形态、T4.1 验收 2 真实 Claude Code OTel 导出）仍待人跑）

## 一句话状态

**M2 进行中（4/5）**：T2.1 遥测底座 ✅（PR #17 → `4f22fae`）、T2.2 存储 ✅（PR #18 → `f6b1a6a`）、
**T2.3 查询与 CLI ✅（2026-12-17，PR #19 → `a3955a2`；一轮 Request changes（critical-1 测试挂钟）处置后合并）**
——`seakeep usage` / `requests` / `failures` / `request` 四命令可查 SQLite（WAL 并发读，serve 不必停）。
**T2.4a 关联键与真实 usage 入库 ✅（2026-12-21，[PR #21](https://github.com/wzxsdf/seakeep/pull/21) → `7ebe543`，
merge；审查 Approve、两条 nit 已处置）**：§8.2 关联键与真实 usage 已入库，`request <id>` 可查。
**T2.4b 计价 ✅ done（2026-12-21，[PR #22](https://github.com/wzxsdf/seakeep/pull/22) → `0910914`，merge；
审查 Approve——评论承载，nit-1 记挂账归 T5.x）**：`internal/pricing`（用户可编辑价格 JSON、五类 token、
严格校验、缺失即「无法计价」、不内置厂商价格）+ `seakeep usage` 增真实 token 合计与按模型拆分、
`--prices` 出估算金额；读侧多查询包进只读事务（兑现 T2.3 nit-1 与 T2.4a nit-2——审查者变异 M1 拆事务
3/3 红，判别力独立实证）。**T2.4 整体 done——M2 4/5**。**T2.5 缓存健康 a 段 🔧 in review（2026-12-21，[PR #25](https://github.com/wzxsdf/seakeep/pull/25)）**：
网关对请求体旁路算三层结构哈希（system/tools/messages，SHA-256 截短 16 hex、封顶 256 保留前缀——
ADR-0009 明文「结构哈希不是内容」）随 v3 迁移入库；`seakeep cache` 出窗口命中率与按会话拆分、
`--session` 逐轮时间线判定变化层（system/tools/仅追加/前缀变化，封顶尾部如实标注）。
实现 +695/−13、全套 11 包 `-race` 绿、fuzz 139.3 万次 0 失败、冒烟六判定吻合 + 64.4% 手算吻合；
**T2.5a ✅ done（2026-12-21，[PR #25](https://github.com/wzxsdf/seakeep/pull/25) → `c9b3ba5`，merge；审查
Approve——评论承载，§8.3 两处 BatchSize 改动获人批准；minor-1 数字失准入 gotchas、nit-1/2 记挂账）**。
**T2.5b ✅ done（2026-12-21，[PR #26](https://github.com/wzxsdf/seakeep/pull/26) → `dc8aa1c`，merge；审查
Approve——变异 4/4 被抓、声明数字零偏差、TTL 提示经真实 12 分钟等待触发验证；minor-1 冒烟固定节缺席
入 gotchas，下个 PR 起恢复）**。**M2 五任务全部完成——出口标志已复核（2026-12-22：真实二进制 `v0.1-53-ga2bc543` + mock 上游 6 轮，
`usage` 6 请求/1 失败、`failures` 500 那轮、`cache` 64.4% + 时间线判定全对；serve 仅四项启动参数，零 OTel）**，
**tag `v0.2` → `a2bc543` 已打**（复核证据摘要写进 tag 注释）。[E5 报告](experiments/E5-cache-miss-attribution.md)
真实会话对照待人跑回填（不阻塞）。**T3.1 ✅ done（2026-12-22，[PR #27](https://github.com/wzxsdf/seakeep/pull/27) → `cc9a276`，merge；
审查 Approve——评论承载，五条变异全被抓（含 M5 协议层分类漂移 → 委托测试红的绑定实证）、架构面出入
「分类器复用协议层单一事实源」获明确认可；minor-1 测试计数 26 实为 25+1 入 gotchas）**：
红 `f0e8383` +773 → 绿 `1bf3472` Go 实现 401/−20；retry 覆盖率 91.7%/testutil 100%、fuzz 259 万次
0 失败、冒烟固定节回归形态（审查者双构建对照逐字节一致）；testutil Clock/Rand 首次落地。
**T3.2 a 段 ✅ done（2026-12-23，[PR #28](https://github.com/wzxsdf/seakeep/pull/28) → `6b61d3c`，merge；
审查 Approve——评论承载：白名单制精化获认可、变异三条决定性（含两条无限重试挂死形态）、数字零偏差、
契约零改动、双构建冒烟一致；nit-1/2 归 b 段；macos 三连零步取消由人以其余证据裁决合并——
环境注记入挂账）**：泵状态机 + 前导缓冲 + `RetryFactory` 注入（nil=现状单次重试语义；窗口缓冲本身
按 ADR-0004 已进生产路径）+ 非流式同窗；红 `fec611b` +376 → 绿 +339/−68，core 覆盖率 87.2%
（审查者补测记账）。
**b 段 ✅ done（2026-12-23，[PR #29](https://github.com/wzxsdf/seakeep/pull/29) → `7105db8`，merge；
审查 Approve——**真实重试形态冒烟五形态全过**（审查者加跑 always-500 耗尽透传 + /metrics 实测累加）、
变异 3 条全红、§8.3 预申报流程正确闭环、覆盖率六包全达标；nit-1 无需行动、nit-2 前向标记归 T3.7）**：
serve 默认启用重试（4/120s + flag）、等待走注入时钟（Clock.After + ctx 取消）、流内 error 分类
（protocol StreamErrorClass，unknown→Fatal）、观测三件套（attempts 累加 + retry_wait 直方图 +
诊断头 attempts:2/ttft 含重试等待）。**核查漏项如实结清：x-seakeep-attempts v0.1 已有（恒 1），
b 段传真实值 + 补 ttft 头。T3.2 全段就绪；验收 4（真实 Claude Code 前导期断连无感知）由人执行挂账。**
**T3.3 a 段 ✅ done（2026-12-27 合并，[PR #30](https://github.com/wzxsdf/seakeep/pull/30) → `c1baf60`，merge；
审查 Approve——变异 4 条全红、冒烟复跑全过、minor-1 §8.3 声明勘正 + observRetrier.Wait ctx 对齐经人合并确认）**
（红 `a9d4ab0` +392 → 绿 `da4909b` +374/−47；四段超时 + C11 装配校验 + `TestContract_C11`（coverage 同步）
+ Stalled 观测位 + 看门狗单 goroutine 相位机；**冒烟真实形态两观察点全中**：ttft 2s 静默→窗口重试不可见
attempts:2、idle 2s 中止截断三帧无伪造 stop 且 usage 截断数=0（stalled≠truncated 真实二进制实证）；
七个调试自愈见任务包证据节；core 87.5%；冲突解决 `55959bc`、合并提交 CI 绿）。
**b 段 ✅ done（2026-12-27 合并，[PR #31](https://github.com/wzxsdf/seakeep/pull/31) → `5c71c2c`，merge；
审查 Approve——变异 3/3 红在宣称位置、三观察点干净 HEAD 独立复跑全过、§8.3 声明与 numstat 逐项相符，
合并前零动作项；nit-1 冒烟构建形态入 gotchas、nit-2 gap-idle 校验缺位记挂账随配置治理）**
（红 `49ee599` +227 → 绿 `f724bdb` +195/−34 + keepalive.go 101 行；验收 3 落地：补发只在窗口出口启动
（ADR-0004 前导期绝不生成）、帧与金样本逐字节一致、不进 tap/Events、不重置 idle 看门狗 + serve
`--keepalive-gap`（默认 100s）；变异 3/3 全红、冒烟三观察点全中；实现期抓到一处真数据竞争
（补发写 vs finishRequest 回收 bufio.Writer——stop+waitDone 修复）；core 88.6%）。
**T3.3 ✅ 整体 done（`c1baf60`+`5c71c2c`）**。**T3.4 ✅ done（2026-12-27 合并，[PR #33](https://github.com/wzxsdf/seakeep/pull/33) → `866aff7`，merge；
审查 Approve——变异 3/3 逐字红、并发/对照/性质/冒烟四类证据独立复跑成立、minor-1 两处数字勘正合并前完成）**
（红 `33de4d6` +560 → 绿 `dfc4e40` +495/−39，实现 +391/−2：三态全原子状态机 + 60s 秒桶时间滑动窗口 +
翻倍重开封顶 5min + 半开 3 名额 + KindCircuit 事件与两个聚合指标（粒度进事件字段不进标签）；
五项验收全落——含 gobreaker v1.0.0 同点对照（差异点注释）与性质分离（判定线从剧本推导）；
变异 3/3 红、`-race` ×3/×5 稳定、circuit 97.5%；冒烟干净树 `dfc4e40` demo 二进制三观察点全中；
windows 作业首跑吃了粗时钟 TTFT 挂账项、补跑绿已留痕）。**——M3 4/8**。
**T3.5a ✅ done（2026-12-27 合并，[PR #34](https://github.com/wzxsdf/seakeep/pull/34) → `fd2b100`，merge；审查 Approve——三变异全红、四相冒烟干净树复跑、覆盖率 88.2% 逐字；minor-1 红体量勘正（+327）+ nit-1 证据块控制字符修复合并前完成；meta 规则收紧「体量数字一律对提交取」已入 gotchas）**
（红 `a16ad2e` +319 → 绿 `9b577fc` +216/−7，实现 +198/−2：circuit 探询面三方法
（Probing/Available/RetryAfterHint——选择 ≠ 放行）+ Config.Validate 装配尾巴补齐；
route.Registry（上游×模型惰性注册表、同 key 恰一实例、Wire 装配回调恰一次）+ Pick 头部
扫描无粘性（主优先含主探测、failover_open/failover_probe、全开 ErrAllOpen 取 min）；
变异 3/3 红（M1 探询面放水 route+circuit 双包红）、route -race ×5、覆盖率 88.2%；
冒烟干净树 `9b577fc` demo 四相全中——切备/切回/全开拒/wire 恰一次）。
**T3.5b ✅ done（2026-12-27 合并，[PR #35](https://github.com/wzxsdf/seakeep/pull/35) → `442bcaa`，merge；
审查 Approve——三变异全红（M3 连截断流长度 len=206 都逐字）、serve 形态冒烟干净 HEAD 独立复跑 P1–P3 逐字 +
503 观察点审查者补齐全过、§8.3 声明与 diff 逐字节相符；minor-1 两条偏差声明（recover 兜底缺口/冒烟 503 观察点）+
minor-2 数字勘正（红例数 core 4 例/终树 5、覆盖率 87.5%）合并前完成；nit-1 随 T3.7、nit-2 随 issue #32 记挂账）**
（红 `5e10b53` +278 → 绿 `df5e6c2` +245/−28，实现 +180/−9：dispatch 池化接线——Pick→Allow（nit-1 放行点）
→8 退出路径恰一次 Record；全开 503+Retry-After+x-should-retry；`RequestInfo.Routes`（封顶 8）；
serve `--upstream` 可重复并逐粒度接 WireTelemetry；§8.3 一行既有测试适配（--upstream 默认值表示形态）；
变异 3/3 红、core 87.5%；**冒烟揭示 serve 形态设计内行为：T3.2b 默认重试与熔断叠加——学习期约 5 个
请求即开门、其后重试 Pick 直接落备，客户端透明**；干净树 `df5e6c2` 冒烟六段全中）。
**T3.5 ✅ 整体 done（`fd2b100`+`442bcaa`）——M3 5/8**。
**T3.6a ✅ done（2026-12-27 合并，[PR #36](https://github.com/wzxsdf/seakeep/pull/36) → `9226549`，merge；
审查 Request changes——算法面验收 1–3 全过、三变异全红逐字（M2 连统计值 118 都逐字）、四相冒烟复现、
对照基准 substance 一致、**数字纪律七组声明全逐字命中被评「本系列最佳」**；major-1 非确定性测试
（asyncAcquire 双通道无条件发送 → 三路 select 随机红，-race 实测 ~5%/次）合并前修为单载体通道
（`e88317f`）+ `-race -count=20` 回归绿，nit-1 冒烟 [5] 行算术改准；审查者言「修复后无保留推荐 Approve」）**
（红 `057b7ab` +777 → 绿 `578d132` +485/−36，实现 6 Go 文件 +450：双层并发信号量（全局 MaxInflight +
每会话 PerSessionInflight、排队超时 QueueTimeout→ErrQueueTimeout——ADR-0010、失败回滚防槽泄漏、
快速路径锁内占槽、ctx 取消入口即拒、per-session 惰性摘除）+ RPM 令牌桶（上游×密钥哈希手写、
burst=RPM、hint 整秒 ceil——C6）+ TPM 账本（信用卡预授权：Reserve 预扣/Settle 冲正、容量 TPM、
债务下限 −TPM——02 验收 3、结算恰一次）+ 估算器注入接口（CJK≈1 其它≈0.25 ceil）；
覆盖率 88.3%、对照基准 1.5×（135.3 vs 88.42ns，明文不要求一致）、`-race` 多轮绿、
干净树 `v0.2-69-ge88317f` 冒烟四相全中）。
**T3.6b ✅ done（2026-12-27 合并，[PR #37](https://github.com/wzxsdf/seakeep/pull/37) → `e4c1e82`，merge；
审查 Approve——评论承载，合并前零动作：三变异全红逐字（M2 账本指纹 `"4"`）、五相 serve 冒烟干净 HEAD
`v0.2-75-gba3aa9d` 复跑全过、a 段 major-1 修复经 20× -race 回归确认、T3.5b nit-1 以 M3 变异牙闭环；
nit-1 doccheck links 时点漂移（绿提交 308 ✓ / 收尾 docs 后 310）+ nit-2 冒烟 [6]「5s 等待」注释与证明
逻辑时序不符——审查者以即时发送复得干净证明；两条记录项均已随落账勘正）**
（红 `a41b413` +571 → 绿 `39224eb` +255/−26，实现 4 文件 +232/−5：并发准入（attempt 循环前请求级恰一次、
排队 10s 超时 429——ADR-0010、会话键复用三级回退）→ Pick → 扣上游桶（Allow 前）→ circuit.Allow；
限流拒绝不换上游、不喂熔断；429 面统一（rate_limit_error + Retry-After 整秒 + x-should-retry + 观测回填）；
TPM 结算挂 OnRequestDone 恰一次（无 usage 凭据留存）；serve `--max-inflight/--per-session-inflight/--rpm/--tpm`
默认全 0 = 零改动；拒绝观测 counter 无标签 + KindRateLimit 事件；**facts.md 待复核 3 复核**——上游限流
RPM/ITPM/OTPM 三维分列 + cache read 不计 ITPM（官方引证），本实现单一合并桶差异如实声明挂 #32；
core 88.0%；实现会话另做一轮自审（已标注自审性质，nit×2 记挂账））。
**T3.6 ✅ 整体 done（`9226549`+`e4c1e82`）——M3 6/8**。
**T3.7a ✅ done（2026-12-30 合并，[PR #38](https://github.com/wzxsdf/seakeep/pull/38) → `caa7d08f`，merge；
审查 Approve——评论承载，合并前零动作：三专项全过（① 确定性 `-race -count=20`——29 例×20 = 580 次调用零 flake，T3.6a major-1 同类排查干净；
② E3=16 推导逐元素核实（上界 10×(N+1)=40、治理序列 4,3,2,1,1×7）+ 在飞判别屏障式并发剧本；③ 放行闸间隔（窗口 min retry-after→500ms 缺省→32s 封顶）
与滞回（0.5 进入 / 0.3 或 30s 零 429 惰性退出）代码+变异+冒烟三层核清）；四变异全红逐字（审查者按文重造全部写死形态）、五相冒烟干净 HEAD `c601e0f`
独立复现、数字纪律连续第二个 PR 全绿；nit-1/nit-2 记录项已随落账勘正）**
（红 `d085bb5` +707 → 绿 `2aac0b7` +539/−18，实现 +512/−4：`retry.Fingerprint`（原始请求体 SHA-256 截短 16 hex）+ `retry.Tracker`
（有界 TTL 注册表：同会话同指纹 120s 窗口内重复到达 = 客户端重试、在飞重复不计、空会话键不识别、封顶 1024 淘汰最旧）+ `retry.AttemptBudget`
（每识别一次减 1，下限 1——E3 算法面 10 连发预算 4+3+2+1×7 = 16 ≪ 40）+ `ratelimit.Storm`（每上游 429 占比秒桶窗：样本 ≥ 20 且占比 ≥ 0.5 进入、
占比 < 0.3 或连续 30s 零 429 滞回退出 + 放行间隔闸方案 A：按窗口内 retry-after 最小值依次放行、排队超时 429）；
变异 4/4 逐字红（含滞回）、`-race -count=10` 稳定（审查者升格 ×20）、retry 93.8% / ratelimit 92.1%、干净树冒烟五相全中）。
**T3.7b ✅ done（2027-01-01 合并，[PR #39](https://github.com/wzxsdf/seakeep/pull/39) → `f7834e5`，merge；
审查 Approve——评论承载，合并前零动作：三专项全过（① 恰一次纪律逐点核清——Arrive 单点/Depart 单 defer 闭包收值全出口平衡（panic 路径也平衡——defer 栈序核过）/TPM 跨 attempt 沿 T3.6b/Storm 喂窗逐路径枚举/PickAvoid 只改选择不碰退避；
② recover 两形态实证（头未写出 502 / 已写出断流不伪造完成事件）+ M5 证明 `Probes=1` 判别器抓漏记；③ `--retry-govern=false` 专测 + E3 端到端 16 ≪ 40 逐字复现（counter 9 / attempts 16 / storm 0））；
六变异全红逐字、五相冒烟干净 HEAD 复现（间隔闸 [510,501,500]ms）、四包 coverage 逐字、**T3.5b minor-1/nit-1 与 T3.2b nit-2 三笔跨 PR 挂账全部收口**、数字纪律连续第三个 PR 全绿；nit×3 记录项随落账入账）**
（红 `b63efcf` +1117（20 例）→ 绿 `553c47d` +336/−9，实现 +336/−9；自审升格复跑 `-race -count=20` 四包绿；CI 处置链两轮——ubuntu cli 测试少等总线投递 `ac4433d` 修复 / macos 泵测 5ms 阈值 flake 未复发 / 既有 Pump 竞态第 4 次复发（失败作业补跑绿覆盖），最新 HEAD 四门绿；合并提交 CI 四门绿 3m2s）。
**T3.7 ✅ 整体 done（`caa7d08f`+`f7834e5`）——M3 8/8，里程碑收口**。
**T4.1 ✅ 整体 done（2027-01-02，拆 a/b 双 Approve：[PR #40](https://github.com/wzxsdf/seakeep/pull/40) → `0f96445` +
[PR #41](https://github.com/wzxsdf/seakeep/pull/41) → `3a19d1b`）**：OTLP 接收三信号（logs/metrics/traces，
x-protobuf 与 JSON 双编码）——a 段解码层（collector consumer 形状对齐、封顶与降维、错误面 400/415、
facts.md 记 protojson bytes=base64 与 OTLP JSON 规范 hex 的分歧）+ b 段 serve `--otlp-listen` 装配
（默认 127.0.0.1:4318、空串关闭、非回环装配期拒绝、独立 handler 绝不挂主 mux——路径空间属于透传代理）+
总线三 Kind + store v4 三表（同事务批量写、保留期覆盖三表 M1 牙、只 CREATE 升级无损）+ SDK 往返到库
端到端测试 + 真实二进制冒烟六相；验收 1/3/4 ✅、验收 2（真实 Claude Code 导出）由人跑挂账。**——M4 2/6**。
M1 ✅ done，tag `v0.1` 已打；M2 ✅ done，tag `v0.2` → `a2bc543`。

## 现在该做什么（照着做即可）

1. **审查并合并 T4.2**（[PR #42](https://github.com/wzxsdf/seakeep/pull/42)）——trace 续接：
   网关 attempt Span 挂入站 traceparent 上下文。合并只由人完成；合并后 T4.2 落账
   （验收 1 真人形态挂账随合并记录）→ T4.3 Web UI v1 开工（M4 第三棒换防）。
2. **M3 出口标志复核 + tag `v0.3`（人）**：八任务全部合并（T3.1 → T3.7 见状态总表）；比照 M1/M2 形态
   （真实二进制冒烟复核 → 证据摘要进 tag 注释）。
3. **两案待拍板**（挂账区）：`TestPump_ParityWithReverseProxy` 竞态修复（**已第 4 次复发，最高优先级**）与泵测 5ms
   绝对阈值（同族 flake）——修法照搬 PR #20 推导线先例，§8.3、单独小 PR；windows TTFT 修复 A（推荐）/ B。
4. （不阻塞）**跑四条真实会话**：T2.5 验收 1（E5 回填）、T3.2 验收 4（前导期断连）、T3.3 验收 3
   （长思考不被客户端看门狗切断）、T4.1 验收 2（真实 Claude Code OTel 导出——开启
   `CLAUDE_CODE_ENABLE_TELEMETRY`，导出端点指向 serve 的 127.0.0.1:4318，serve 需带 `--data-dir`；
   三表落库取证）——费用你确认；脚本已备好（启动指令 (f)）→ 实现/后续会话取数回填
   [E5 对照表](experiments/E5-cache-miss-attribution.md)（docs 提交直接上 main）。
5. [#23](https://github.com/wzxsdf/seakeep/issues/23) / [#24](https://github.com/wzxsdf/seakeep/issues/24) /
   [#32](https://github.com/wzxsdf/seakeep/issues/32)（配置校验 nit-2）小 PR 留人定。

### 启动指令（当前任务：M4 T4.2 trace 续接——PR #42 待人审查合并）

```text
你在仓库 E:\githup_kaiyuan\seakeep 工作。开始前完整阅读：
1. AGENTS.md
2. docs/PROGRESS.md（进度看板——会话结束前由你刷新）
3. docs/00-总览.md
4. docs/03-工程实践手册.md 的 §4、§7 与 §8
5. docs/02-实施计划.md 的 T4.2 条目（trace 续接：网关解析入站 traceparent、attempt Span 挂入站
   上下文；UI 合并展示归 T4.3）；docs/tasks/T4.2.md（若已建——任务包）
6. docs/adr/0008-telemetry-storage-and-otlp.md（OTLP 采集形态 ADR）；docs/01-设计构想.md 的 §8
   （遥测中枢与数据面——两侧按键对账）；internal/gateway/core（attempt 路径与 RequestInfo——
   Span 挂点）；internal/telemetry（事件总线）；internal/hub/otlp（T4.1 交付——Agent 自报侧）

当前状态：T4.2 已实现并开出 [PR #42](https://github.com/wzxsdf/seakeep/pull/42)（红 `4b279dd` → 绿 `bcba4f9` → fuzz `4b54543`）。本次按情形做：
（a）T4.2 PR 待审/在审 → 审查（下方「审查与对抗」定稿提示词）；审查通过由人合并。
（b）T4.2 审查有修订意见 → 实现会话在 t/T4.2-trace 分支处置后重推。
（c）T4.2 已合并 → T4.2 落账（验收 1 真人形态挂账随合并记录）→ T4.3 Web UI v1 开工（02 条目）。
（c2）T4.1 验收 2 人已跑完（会给结果）→ 如实记录进 docs/tasks/T4.1.md 证据节（docs 提交直接上 main）。
（d）人复核 M3 出口标志 → 打 tag `v0.3`（比照 M1/M2：真实二进制冒烟 + 证据摘要进 tag 注释）。
（e）人拍板 Pump 竞态修复 / 泵测 5ms 阈值 / windows TTFT（挂账区）→ 单独小 PR 走（不在 T4.2 包内）。
（f）人已跑完真实会话（会给结果）→ 如实记录进对应任务包证据节（docs 提交直接上 main）。
（g）人指定先做 #23 / #24 / #32 小 PR → 按「一个会话一个任务」单独走。
任何情况下都不要合并 PR——合并只由人完成。
会话结束前：更新任务包「进度笔记」，并刷新 docs/PROGRESS.md。
```

### 审查与对抗（合并前做；当前待审：**T4.2 / [PR #42](https://github.com/wzxsdf/seakeep/pull/42)**。T4.1 双段已审合并（a：Approve → `0f96445`；b：Approve → `3a19d1b`，合并前零动作）；M3 全清）

```text
【审查者】你在仓库 E:\githup_kaiyuan\seakeep 工作。你是审查者，不要参考实现会话的任何记录。
阅读 AGENTS.md、docs/03-工程实践手册.md §7 评审清单、docs/tasks/T4.2.md 的验收与证据节，审查 T4.2 的 [PR #42](https://github.com/wzxsdf/seakeep/pull/42)（含置顶 §8.3 与真实二进制冒烟固定节——以干净 HEAD 构建复跑）。
验收标准逐条核对，附你实际运行的命令与原始输出；按 critical/major/minor/nit 报告问题。
重点：① 严格 W3C 解析与 root 兜底（version 00 / 55 字符 / 小写 hex / 全零拒绝；缺失与畸形绝不报错、绝不影响请求——不可协商项 3 的延伸）与字节保真（traceparent 只读不改不剥——不可协商项 1 / C12，转发头原样透传是客户端自己的传播决策）；
② attempt Span 挂接的恰一纪律（与 recordAttempt 同址 13 处发射逐路径核对——含限流拒 / circuit 拒 / all_open / storm 闸 / client_cancel 等未触上游形态 status=0 如实；起止走注入时钟——挂钟坑家族预防；C12 只读）；
③ 遥测绝不影响请求（core 不 import telemetry 的依赖方向、`SpanSink` nil 零改动面、serve 装配经有界总线——ADR-0010）与级联真实形态（SDK e2e + 真实二进制冒烟双证——LINEAGE=ok 一条 trace 双视角）。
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
| M2 看得见 | v0.2 | ✅ **done（2026-12-21，5/5：T2.1–T2.5 全部合并，T2.5b → `dc8aa1c`）——出口标志已复核（2026-12-22 真实二进制冒烟）、tag `v0.2` → `a2bc543`** |
| M3 扛得住 + 验得了 | v0.3 | ✅ **done（2027-01-01，8/8：T3.1 ✅ → `cc9a276`；T3.2 ✅ → `6b61d3c`+`7105db8`；T3.3 ✅ → `c1baf60`+`5c71c2c`；T3.4 ✅ → `866aff7`；T3.5 ✅ → `fd2b100`+`442bcaa`；T3.6 ✅ → `9226549`+`e4c1e82`；T3.7 ✅ → `caa7d08f`+`f7834e5`）——出口标志复核 + tag `v0.3` 待人** |
| M4 串得起来 | v0.4 | 🔧 **进行中（2/6：T4.1 ✅ → `0f96445`+`3a19d1b`（拆 a/b 双 Approve）；T4.2 🔧 in review（[PR #42](https://github.com/wzxsdf/seakeep/pull/42)））** |
| M5 用得起来 | v0.5 | 未开始（mini agent 已保住：裁剪顺位第 2） |
| M6 打磨与发布 | v1.0 | 未开始 |

### 第 1–3 周（2026-12-09 – 12-27）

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
| T2.4a 关联键与真实 usage 入库 | ✅ done | PR #21 已合并（2026-12-21 → `7ebe543`，merge）：红 `7c39e4a`（四包编译红）→ 绿 `daabf99`（实现 ≈ +710/−75）；协议层 `ResponseFacts`（只解析三类事件不累积正文）+ 非流式 `ParseResponse`；core `RequestInfo` 增上游 request-id / usage / tool_use；迁移 **v2**（requests 加 7 列 + `tool_uses` 表，回链首个携带者胜出）；插入改单事务逐行预编译——10 万条 **1352 → 37.6k–48.7k 行/秒**、批 p99 413 → 35–80ms；会话键三级回退 + `session_source`；`request <id>` 显示新字段；fuzz 172 万次 0 失败；真实冒烟两场景全对（含 v1 旧库升级）；`make check` 六门全绿；**§8.3 披露四个既有迁移测试的改动（均经人批准，PR 置顶）**——后两个是实现期才发现受波及（任务包初判有误）；审查：**Approve**（评论承载）——七条验收独立复现、四条变异全被抓（M1 usage 合并 / M2 回链 first-wins / M3 消费侧索引 / M4 回退链中段），审查者复测写入 60k–69k 行/秒、fuzz 185 万次 0 失败；nit-1（PR 正文 `make check` 快照过期）终树重跑已换、nit-2（`QueryToolUsesByRequest` 双查询不共享快照）并入挂账；2026-12-21 落账（本地与远端分支已删），nit-1 的教训入 gotchas |
| T2.4b 计价 | ✅ done | [PR #22](https://github.com/wzxsdf/seakeep/pull/22) 已合并（2026-12-21 → `0910914`，merge）：红 `89983b8`（pricing / store / cli 三包编译红）→ 绿 `d6e1d9f`（实现 **+447/−36**）；`internal/pricing`——用户可编辑价格 JSON（五类 token、`per_million_tokens` 唯一单位、未知键 / 缺项 / 负数 / 空模型名一律拒绝并指出哪个模型哪个字段）、`Estimate` 纯函数（不在表里 → `ok=false`，绝不猜）、不内置厂商价格、只依赖标准库（go.mod 零改动）；store：`Usage` 增五项真实 token 合计 + `by_model`（`GROUP BY model` 走 ts 索引，EXPLAIN 钉死），`QueryUsage` 三条查询与 `QueryToolUsesByRequest` 两条查询各包进一个只读事务（签名不变、既有测试零改动）；cli：`usage --prices`（表格追加「真实 tokens / 按模型 / 估算金额」，`--json` 只追加五个 `*_tokens`、`by_model`、`cost`——无价格表为 `null`）；新增 21 + 46 个用例，pricing 覆盖率 **98.5%**、fuzz 226.9 万次 0 失败；快照测试去掉事务 10/10 红、带事务 10/10 绿；真实冒烟三形态 + 改价重算 + 三个坏文件全对；`make check` 六门全绿；既有测试零改动；审查 **Approve**（评论承载，独立会话）——八项验收/口径独立复现、变异 M1/M2/M3b、c 全被抓（快照判别力 3/3 红独立实证）、M3 去 `ORDER BY` 无牙如实记录、声明数字终树零偏差；nit-1（金额 float64 出 JSON）记挂账归 T5.x |
| T2.5 缓存健康 | ✅ **done** | 任务包 2026-12-21 人批准（五项口径按建议），比照 T2.4 拆 a/b，两段均已合并。**a 段 ✅**（[PR #25](https://github.com/wzxsdf/seakeep/pull/25) → `c9b3ba5`）：请求体三层结构哈希入库（原始 JSON 切片 SHA-256 截短 16 hex、封顶 256 保留前缀；ADR-0009 结账「不是内容」）+ `seakeep cache`（命中率 + 逐轮变化层判定）+ v3 迁移；审查 Approve、§8.3 获批、fuzz 139.3 万次 0 失败、冒烟六判定吻合。**b 段 ✅**（[PR #26](https://github.com/wzxsdf/seakeep/pull/26) → `dc8aa1c`）：`cachehealth.HintFor` TTL 疑似过期提示（取上一轮写入类型；收尾间隔为充分不必要条件）+ `Official()` 官方参数配置表（facts 待复核 4 Anthropic 结账）+ [E5 报告](experiments/E5-cache-miss-attribution.md) mock 部分；审查 Approve——变异 4/4 被抓、声明数字零偏差、**TTL 提示经审查者真实 12 分钟等待触发验证**；b 段 minor-1（冒烟固定节缺席）入 gotchas。**剩余：验收 1 / E5 真实会话对照由人跑完回填（不阻塞里程碑收尾）** |
| T3.1 重试器与退避 | ✅ done | [PR #27](https://github.com/wzxsdf/seakeep/pull/27) 已合并（2026-12-22 → `cc9a276`，merge）：红 `f0e8383`（+773）→ 绿 `1bf3472`（Go 实现 401/−20）；retry 覆盖率 **91.7%** / testutil **100%**、`FuzzDecide` 259 万次 0 失败、`-race` 全绿；**分类器复用 `anthropic.ClassifyResponse`（T1.2a 既有、零调用方——单一事实源，审查明确认可，变异 M5 证明委托绑定）**，retry 侧补 `x-should-retry` 三态与已解析 retry-after；四条验收全落（1 万次采样精确分位 / retry-after 下界 / 预算耗尽即停 / 对照测试 sethvargo 完全一致 + failsafe 次数精确）；testutil Clock/Rand 首次落地；审查 **Approve**（评论承载，五变异全抓）——minor-1 测试计数 26 实为 25+1 入 gotchas、nit-1 双时钟入口挂账归 T3.2 |
| T3.2 前导缓冲与安全重试窗口 | 🔧 **implementing** | 拆 a/b（口径 2026-12-22 按建议拍定）。**a 段 ✅**（[PR #28](https://github.com/wzxsdf/seakeep/pull/28) → `6b61d3c`，2026-12-23）：泵状态机 + 前导缓冲（1 MiB 有界）+ `RetryFactory` 注入（nil=现状单次**重试**语义；窗口缓冲按 ADR-0004 已进生产路径）+ 非流式同窗；**出口判定精化为前导白名单制**（协议外事件照常透传，审查认可）；红 `fec611b` +376 → 绿 +339/−68、core 87.2%、契约零改动、双构建冒烟一致；审查 Approve（M4/M1e/M3b 决定性含两条挂死形态）；macos 三连零步取消由人以其余证据裁决合并。**b 段 ✅**（[PR #29](https://github.com/wzxsdf/seakeep/pull/29) → `7105db8`，2026-12-23）：serve 默认启用重试（4/120s + flag）、等待走注入时钟（Clock.After + ctx 取消）、流内 error 分类（protocol StreamErrorClass，unknown→Fatal）、观测三件套（attempts 累加 + retry_wait 直方图 + 诊断头 attempts:2/ttft 含重试等待）；**真实重试形态冒烟五形态全过**（含 always-500 耗尽透传 + /metrics 累加实测）；变异 3 条全红；核查漏项结清（attempts 头 v0.1 已有恒 1）|
| T3.3 四段超时与保活 | ✅ **done** | 拆 a/b（口径 2026-12-23 按建议拍定）。**a 段 ✅**（[PR #30](https://github.com/wzxsdf/seakeep/pull/30) → `c1baf60`，2026-12-27 merge；审查 Approve）：四段超时（ttft/stream_idle/max_duration，看门狗单 goroutine 相位机）+ C11 装配期校验 + `TestContract_C11`（coverage 同步）+ `Stalled` 观测位（与 Truncated 互斥）+ 四 serve flag；**ttft 进 T3.2 窗口走既有重试（验收 1 零新机制）**；冒烟两观察点全中；core 87.5%。**b 段 ✅**（[PR #31](https://github.com/wzxsdf/seakeep/pull/31) → `5c71c2c`，2026-12-27 merge；审查 Approve 合并前零动作项）：验收 3 补发 ping——窗口出口启动（ADR-0004 前导期绝不生成）、金样本形态、不进 tap/Events、不重置 idle + `--keepalive-gap`（默认 100s）；变异 3/3 红、冒烟三观察点全中（4 帧 ping / 截断数=0）；stop+waitDone 修复 finishRequest 竞态；core 88.6%。**剩余：验收 3 真实客户端形态（长思考不被 Claude Code 看门狗切断）由人择机执行挂账** |
| T3.4 熔断器 | ✅ **done** | [PR #33](https://github.com/wzxsdf/seakeep/pull/33) 已合并（2026-12-27 → `866aff7`，merge；审查 Approve——变异 3/3 逐字红、四类证据独立复跑成立；minor-1 两处数字勘正合并前完成）（红 `33de4d6` +560 → 绿 `dfc4e40` +495/−39，实现 +391/−2）：三态全原子状态机（转移 CAS 恰一次，mutex 只护秒桶记账）+ 60s 秒桶时间滑动窗口（total/failures 双计数，Fatal/Capability/Auth 计请求不计失败）+ 翻倍重开封顶 5min + 半开 3 名额 + `ErrOpen` 带 retryAfter；**验收五条全落**——100 goroutine `-race` / 双误开防线 / 三类指标（KindCircuit 事件粒度进字段 + gauge/counter 同步更新不经总线 + 无标签）/ gobreaker v1.0.0 同点对照（差异三点注释）/ 性质分离（判定线从剧本推导）；变异 3/3 红、circuit 97.5%、干净树 `dfc4e40` 冒烟三观察点全中；dispatch 接线/503 面/装配校验/flag 归 T3.5 |
| T3.5 路由与同协议故障转移 | ✅ **done** | 拆 a/b（口径与拆段 2026-12-27 按建议拍定）。**a 段 ✅**（[PR #34](https://github.com/wzxsdf/seakeep/pull/34) → `fd2b100`，2026-12-27 merge；审查 Approve；红 `a16ad2e` +319 → 绿 `9b577fc` +216/−7，实现 +198/−2）：circuit 探询面三方法（Probing/Available/RetryAfterHint——选择 ≠ 放行）+ Config.Validate 装配尾巴补齐；route.Registry（上游×模型惰性注册表、同 key 恰一实例、Wire 装配回调恰一次）+ Pick 头部扫描无粘性（主优先含主探测、failover_open/failover_probe、全开 ErrAllOpen 取 min）；变异 3/3 红（M1 双包）、route -race ×5、88.2%；冒烟四相全中。**b 段 ✅**（[PR #35](https://github.com/wzxsdf/seakeep/pull/35) → `442bcaa`，2026-12-27 merge；审查 Approve——三变异全红、serve 冒烟干净 HEAD 复跑 + 503 观察点审查者补齐、§8.3 逐字节相符；minor-1 两条偏差声明 + minor-2 数字勘正合并前完成；红 `5e10b53` +278 → 绿 `df5e6c2` +245/−28，实现 +180/−9）：dispatch 池化接线（Pick→Allow→8 退出路径恰一次 Record——nit-1 契约）+ 全开 503+Retry-After+x-should-retry + `RequestInfo.Routes`（封顶 8，不进库列）+ serve `--upstream` 可重复并逐粒度接 WireTelemetry；变异 3/3 红、core 87.5%、干净树冒烟六段全中；§8.3 一行披露（--upstream 默认值表示形态）；**冒烟揭示 serve 形态设计内行为：默认重试与熔断叠加，学习期约 5 请求即开门、客户端全程透明**；nit-1（503 观测字段）随 T3.7、nit-2（parseUpstreams 报错）随 issue #32、recover 兜底缺口随 T3.7 记挂账 |
| T3.6 准入与限流 | ✅ **done** | 拆 a/b（口径与拆段 2026-12-27「按照建议执行」拍定）。**a 段 ✅**（[PR #36](https://github.com/wzxsdf/seakeep/pull/36) → `9226549`，2026-12-27 merge；审查 Request changes → major-1 非确定性测试合并前修复 `e88317f` + `-race -count=20` 回归绿；红 `057b7ab` +777 → 绿 `578d132` +485/−36，实现 6 Go 文件 +450）：双层并发信号量（全局/每会话、排队超时 ADR-0010、失败回滚、快速路径锁内占槽、ctx 入口即拒、惰性摘除）+ RPM 令牌桶（上游×密钥哈希手写、burst=RPM、hint 整秒 ceil）+ TPM 账本（预扣-结算冲正、债务下限 −TPM、结算恰一次）+ 估算器注入接口；覆盖率 88.3%、对照基准 1.5×、干净树冒烟四相全中。**b 段 ✅**（[PR #37](https://github.com/wzxsdf/seakeep/pull/37) → `e4c1e82`，2026-12-27 merge；审查 Approve 合并前零动作——三变异全红逐字、五相 serve 冒烟干净 HEAD `v0.2-75-gba3aa9d` 复跑、a 段 major-1 修复 20× 回归确认、T3.5b nit-1 闭环成牙；nit-1/nit-2 记录项已勘正；红 `a41b413` +571 → 绿 `39224eb` +255/−26，实现 4 文件 +232/−5）：dispatch 接线（并发准入请求级恰一次 → Pick → 扣上游桶（Allow 前）→ Allow；限流拒绝不换上游不喂熔断）+ 429 面（rate_limit_error + Retry-After 整秒 + x-should-retry + 观测回填）+ TPM 结算挂 OnRequestDone + serve 四 flag（默认全 0 = 零改动）+ 拒绝观测 counter/KindRateLimit 事件；core 88.0%；**facts.md 待复核 3 复核**（上游 RPM/ITPM/OTPM 三维分列 + cache read 不计 ITPM 官方引证；cache write 子项保持待复核；本实现单一合并桶差异挂 #32）；干净树 `v0.2-74-g39224eb` 冒烟五相全中。挂账：TPM 口径精确对齐随 #32；自审 nit×2 随 T3.7 |
| T3.7 跨层重试治理 | ✅ **done** | 拆 a/b（七项口径与拆段 2026-12-28「按照建议执行」拍定）。**a 段 ✅ done（[PR #38](https://github.com/wzxsdf/seakeep/pull/38) → `caa7d08f`，2026-12-30 merge；审查 Approve 合并前零动作；红 `d085bb5` +707 → 绿 `2aac0b7` +539/−18，实现 +512/−4）**：`retry.Fingerprint`（原始请求体 SHA-256 截短）+ `retry.Tracker`（有界 TTL 注册表，在飞重复不计、空会话键不识别）+ `retry.AttemptBudget`（减 1 下限 1）+ `ratelimit.Storm`（429 占比秒桶窗、滞回进入退出、放行间隔闸方案 A）；变异 4/4 逐字红、`-race -count=10` 稳定（审查者升格 ×20）、retry 93.8% / ratelimit 92.1%、干净树冒烟五相全中；nit-1/nit-2 记录项已随落账勘正。**b 段 ✅ done（[PR #39](https://github.com/wzxsdf/seakeep/pull/39) → `f7834e5`，2027-01-01 merge；审查 Approve 合并前零动作；红 `b63efcf` +1117（20 例）→ 绿 `553c47d` +336/−9，实现 +336/−9）**：`RetryFactoryFor` 预算注入 + `route.PickAvoid` 优先换上游 + Arrive-Depart 恰一次 + 429 喂 Storm 窗 + attempt 头部放行闸（排队超时 429 不喂熔断）+ recover 兜底两形态 + 全开 503 观测回填 + Routes 进事件/日志字段 + counter/gauge/两条 Kind 事件 + `--retry-govern`（默认 true）；变异 6/6 逐字红、`-race -count=10` 四包绿、route 90.0%/core 88.4%、干净树 serve 冒烟五相全中（E3 端到端 16 ≪ 40、间隔闸 [501,499]ms）；T3.2b nit-2 复核：维持默认 4 次/120s；T3.5b minor-1/nit-1、T3.6b 自审 nit×2 随合并关闭；审查 nit×3 记录项随落账入账 |

### 第 4 周起（2026-12-28 –）

| 任务 | 状态 | 备注 |
| - | - | - |
| T4.2 trace 续接 | 🔧 in review | [PR #42](https://github.com/wzxsdf/seakeep/pull/42)（2027-01-03 开出）：方案 B——core 手写最小 attempt Span（`trace.go` +106：严格 W3C 解析 + 请求级 root 兜底 + crypto/rand）+ proxy `SpanSink` 窄接口与 recordAttempt 同址 13 处发射（每 attempt 恰一，含限流拒/circuit/all_open/storm/client_cancel 未触上游形态）+ serve 装配转 `KindOtlpSpan` 落 `otlp_spans`（service_name=seakeep-gateway 区分两侧）；红 `4b279dd` +492 → 绿 `bcba4f9` 实现 +189/−1 → fuzz `4b54543`（`FuzzParseTraceparent` 1,150,397 次 0 失败）；变异 3/3 逐字红、core 全量 race ×10、覆盖率 core 88.6% / cli 83.4%、make check 六门绿、冒烟 LINEAGE=ok；偏差两条（attrs 无 usage、rand 失败静默不产）+ 口径 2 收紧 version 00 已声明（见 [T4.2.md](tasks/T4.2.md) 证据节） |
| T4.1 OTLP 接收 | ✅ done | 拆 a/b（口径与拆段 2027-01-01 按建议拍定）。**a 段 ✅**（[PR #40](https://github.com/wzxsdf/seakeep/pull/40) → `0f96445`，2027-01-01 merge；审查 Approve 合并前零动作）：解码层——proto/otlp v1.11.0（collector 三信令）、双编码、封顶（body 1 KiB / attrs 256 项 / 桶 64）与 exp-histogram·Summary 降维、错误面 400/415、consumer 形状对齐 Collector；GO-2026-7051 随依赖树升级 x/net v0.64.0 收口；fuzz 814,618 次 0 失败、otlp 84.3%。**b 段 ✅**（[PR #41](https://github.com/wzxsdf/seakeep/pull/41) → `3a19d1b`，2027-01-02 merge；审查 Approve 合并前零动作）：serve `--otlp-listen`（默认 127.0.0.1:4318 / 空串关闭 / 非回环装配期拒绝 / 独立 handler 绝不挂主 mux）+ 总线三 Kind + store v4 三表（同事务批量写、保留期覆盖三表、只 CREATE 升级无损）+ SDK 往返到库端到端 + 冒烟六相；三变异全红、四包 race 绿、store 82.7% / otlp 74.5%（consumer 覆盖在 cli 计数）；合并提交 CI 四门绿 4m21s。**剩余：验收 2 真实 Claude Code 导出由人跑挂账** |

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
- testutil 迁移挂账（T3.1）：T1.1 的 math/rand、T1.2 的 RetryAfter now 参数、T1.3 的 Recorder time.Now（审计 minor-3）、T1.4 测试的固定种子 math/rand、T1.5 泵写截止 time.Now、T1.7 的 Config.Now（缺省 time.Now，构造时已可注入），届时统一接入注入接口。→ **Clock/Rand 已随 T3.1 落地**（retry/testutil 两包接入，2026-12-22）；其余旧包迁移仍挂账；**T3.1 审查 nit-1 并入**：`FactsFromResponse` 与 `ClassifyResponse` 双时钟入口并存，T3.2 接线时收敛；**T3.2a 审查 nit-1 并入**：`retryWindow` 内部 nil 守卫不可达（调用点已各自判 nil）——b 段接线时顺手统一两处守卫风格（一行级）
- [issue #11](https://github.com/wzxsdf/seakeep/issues/11)：上游响应头超时缺失（T1.4 审查 minor-1）→ ✅ 已随 PR #12 合并落地并关闭（2026-12-13；`ResponseHeaderTimeout` 默认 120s，覆盖非流式）；流内 idle/总时长超时归 T3.3
- **T1.4 审查 minor-2**：请求侧逐跳头剥离只有白盒测试、无调用点行为断言（变异 M1 存活）→ ✅ 已随 PR #12 合并落地并关闭（2026-12-13；`TestBuildUpstreamRequest_StripsHopByHop`，新增函数不改既有测试）
- **T1.6 审查 nit-1（挂账）**：契约测试复用同包行为测试文件的 10 个 helper（`mustURL`/`startProxy`/`newCaptureUpstream`/`sseFrame`/`readFrameArrivals` 等），行为层重构获授权、会连带契约层编译失败 → ✅ 已随 T2.1 兑现：11 个跨文件 helper 抽到中立文件 `testing_helpers_test.go`（纯移动，§8.3 披露）
- **T2.1 审查 nit-1（流程先例，2026-12-15 采纳）**：红阶段测试独立提交（T1.4–T1.7b 先例）——T2.1 测试与实现同提交致红证据不可由提交史复核，**T2.2 起恢复**
- count_tokens 兜底估算口径（mock 每 4 字节 1 token）与官方口径差异 → facts.md 待复核 3 的「上游 TPM 计数口径」部分**已复核结清**（2026-12-28，T3.6b：三维分列 RPM/ITPM/OTPM + cache read 不计 ITPM）；**本行剩余子项**：`count_tokens` 的官方计数口径 vs 本仓启发式/兜底估算的差异未取证——随 T3.7（count_tokens 精确预扣挂账）一并查证
- **T2.3 审查 nit-1（挂账，归 T2.4b）**：QueryUsage 的聚合与时延是两条独立 SQL（各自 WAL 快照），窗口边界毫秒级并发写入时结果可能相差个别行——严格一致用单个只读事务包住；个人流量无实际影响；T2.4b 给 usage 聚合加真实 token/金额时一并处理；**T2.4a 审查 nit-2 同族并入（2026-12-20）**：`store.QueryToolUsesByRequest` 的产出侧 / 消费侧两条查询同样各取一次快照——同一个修法，T2.4b 一并包住 → ✅ **已随 T2.4b 合并关闭（PR #22 → `0910914`，2026-12-21；`readTx` 单快照，审查者变异 M1 拆事务 3/3 红独立实证判别力）**
- **T2.4b 审查 nit-1（挂账，归 T5.x）**：金额以 float64 出 JSON——1e-6 舍入已把表示误差压到位（本轮冒烟未见尾数），但极端单价组合下可能出现二进制表示尾巴；T5.x 的 MCP `usage_summary` 复用 `internal/pricing` 时对**输出层**做字符串化/定点化（库与计算层不动，审查者原话「记录在案即可，不阻塞」）
- **T2.5a 审查 nit-1（挂账，随 T2.5b）**：`TestExplain_SessionTurnsPlan` 的防漂移牙齿与 T2.3 叙述不同——M3 探针实测去掉 `INDEXED BY` 断言不红（优化器在此数据分布下自然选同一索引），真正的牙齿是「索引被删 → INDEXED BY 响亮报错」；两种机制都有效，测试注释一行写实即可（改测试文件，届时 §8.3 披露）→ ✅ **已随 T2.5b 合并关闭（PR #26 → `dc8aa1c`；§8.3 纯注释，审查者逐字核对与当时实测一致）**
- **T2.5 验收 1 / E5 真实会话对照（挂账，由人执行）**：脚本已呈报（`seakeep serve --data-dir` + Claude Code 指过来跑 ≥10 轮含工具调用）；跑完把 data-dir 交给会话，取数回填 [E5 对照表](experiments/E5-cache-miss-attribution.md)（docs 提交直接上 main）——不阻塞 v0.2 打标
- **T2.5b 审查 minor-1（流程先例，2026-12-22 起）**：本 PR 缺「真实二进制冒烟固定节」（b 段计划没把它列为交付物 + 收尾按变更面推断可省）——审查者独立补跑救场；**下个 PR 起冒烟固定节恢复为 PR 固定项**，已写进启动指令 (b) 与 gotchas
- **T3.2 验收 4 / E4 前导期断连（挂账，由人执行）**：真实 Claude Code 指向 serve + mock 脚本化「前导期断连一次」→ Claude Code 无感知（ADR-0004 的端到端实证）；跑完把结果交给会话如实记录进任务包（比照 T2.5 验收 1 形态）——mock 脚本由实现会话准备
- **T3.3 验收 3 真实客户端形态（挂账，由人执行）**：真实 Claude Code 指向 serve + mock 长思考上游（不发 ping）→ 长思考期间客户端不被自身 300s 看门狗切断（补发 ping 的端到端实证）；比照 T3.2 验收 4 形态——mock 思路已备（`.git/smoke_upstream_t33b.py` 的长思考剧本）
- **T4.1 验收 2 真实 Claude Code 导出（挂账，由人执行）**：开启 `CLAUDE_CODE_ENABLE_TELEMETRY`（导出端点指向 serve 的 `127.0.0.1:4318`；serve 需带 `--data-dir`）跑真实会话 → `otlp_logs` / `otlp_metric_points` / `otlp_spans` 三表落库取证。机器替身已过（SDK 往返 e2e + 冒烟六相）；取证前不把「Claude Code 导出 = XX 事件集」写成事实（T4.1.md 风险节）。跑完把结果交给会话如实记录进 T4.1.md（docs 提交直接上 main）
- **T4.2 验收 1 真人形态（挂账，由人执行；可与 T4.1 验收 2 同场并跑）**：真实 Claude Code 加开 `CLAUDE_CODE_PROPAGATE_TRACEPARENT=1` → serve 带 `--data-dir` 跑真实会话 → `otlp_spans` 里网关 `seakeep.attempt` 行的 trace_id 与 `claude_code.llm_request` 行相同、parent_span_id 级联（01 §8.2 链路续接的真人取证）。机器替身已过（SDK e2e + 冒烟 LINEAGE=ok）；跑完把结果交给会话如实记录进 T4.2.md（docs 提交直接上 main）
- **gofmt 门扫描 `.git/` 内未跟踪 Go 文件（T4.2 审查 nit-3 加固点，记录不处理随 Makefile 治理）**：门的全树 gofmt 扫描不排除 `.git/`——仓库内临时 Go 驱动（冒烟脚本等）会被纳入；T4.1b 的脚本恰好格式干净未暴露，T4.2 的 query 脚本首次踩中。加固：扫描排除 `.git/` 前缀；约定临时驱动保持 gofmt 干净（gotchas 2027-01-03 行有完整事实链）
- **T3.3b 审查 nit-2（挂账，随配置治理；[issue #25](https://github.com/wzxsdf/seakeep/issues/25)）**：`--keepalive-gap` 与 `--stream-idle-timeout` 间无装配期校验（gap ≥ idle 补发静默失效；gap ≥ 客户端看门狗 300s 补发无意义）——口径 5 的 C11 校验范围只含 `stream_idle < client_watchdog`，本项在批准口径之外（审查者原话「记录不处理」）；默认值下无影响，随配置治理任务一并考虑
- **T3.2b 审查 nit-2（前向标记，归 T3.7）**：`--retry-attempts 1` 边界与 120s 预算的生产默认——真实 Claude Code 叠乘治理（客户端自身重试 10 次）落地时回头复核默认值是否仍合适；**T3.7a 审查 nit-1 处置（2027-01-01）**：a 段零接线无法有意义复核，推迟至 **b 段接线后**复核，结论写进 T3.7 证据节（b 段交付物之一）
- **T3.5b 审查 minor-1（偏差声明已入 PR 正文；recover 兜底缺口随 T3.7）**：批准拆段承诺「Allow→Record 单路径封装 + recover 兜底」未按原文交付（交付为 8 退出点显式 `recordAttempt`、生产代码零 recover）——恰一次记账靠退出点纪律成立（变异 M3 钉住其牙）；attempt 中途 panic 时 net/http 逐连接 recover 保进程、Record 漏记，half_open 滞留风险随 T3.7 观测治理一并落地 → ✅ **已随 T3.7b 合并关闭（[PR #39](https://github.com/wzxsdf/seakeep/pull/39) → `f7834e5`：dispatch recover 兜底 + `Record(Fatal)` 完成半开，变异 M5 钉住）**
- **T3.5b 审查 nit-1（挂账，随 T3.7）**：全开 503 返回路径不设 `hs.status`/`hs.attempts` → request_done 记 `code="0"`、`X-Seakeep-Attempts` 头缺席（审查者冒烟 [4] req10 实测：客户端拿到 503、metrics 记 `requests_total{code="0"}`）——观测口径小缺口；**T3.6b 已为 429 限流路径立同款回填先例（`rateLimitReject` + M3 变异牙），503 路径仍待回填——并入 T3.7** → ✅ **已随 T3.7b 合并关闭（全开 503 回填 + 变异 M6 钉住，`f7834e5`）**
- **T3.6b 实现会话自审 nit×2（自审提出——口径注释已随 T3.7b 落地）**：① RPM 先于 TPM 的令牌不迁移声明；② admission 拒绝 `hs.attempts=0` → 事件面按 1 呈现声明——两条均已成 proxy.go 注释（`f7834e5`），T3.7b 独立审查「读到注释即与实现对上，自审披露真实」→ ✅ 关闭
- **T3.7b 审查 nit×3（记录项，2027-01-01 随落账入账）**：① 既有 Pump 竞态（第 4 次）+ 泵测 5ms 绝对阈值——见上方「main 合并后 CI 单点红」行，单独修复 PR 尽快排期（审查者同意见）；② **Storm 喂窗分母缺口**——前导窗口传输失败与非流式读失败两路径不喂非 429 样本（429 分子完备；「风暴+传输故障混合」场景分母略欠、退出判定稍迟，行为无损）；③ **recover 后二次 Record 理论窗口**——同一 attempt 内 Record 后 glue 行（retryWindow/cancelGuard）再 panic 时 panicRecovered 二次 Record（Fatal 计请求不计失败、双计无熔断正确性影响；3 行编程错误窗口、无可达路径）——②③ 行为无损，随后续小批次处理
- **实现会话顺带观察（2027-01-01，记录不处理，待单独小项）**：① `TestPoolStalledFeedsFailover` 的上游 handler 对 `started` channel 重复 close——第 2 个请求起每请求 panic 一次（net/http 逐连接兜住、结果碰巧一致，仅 stderr 噪声，非本次引入）；② serve 启动 banner 的上游地址恒显示默认值（`--upstream` 实际生效，banner 读的是 `opts.Upstream` 旧字段——T3.5b 引入 `--upstream` StringArray 时未同步 banner）
- **T3.5b 审查 nit-2（挂账，随配置治理 [issue #32](https://github.com/wzxsdf/seakeep/issues/32)）**：`parseUpstreams` 对「`url.Parse` 成功但无 Host」的条目（如缺 scheme）静默滤除——池可能静默降级为更小池/单上游（`--upstream http://a --upstream 127.0.0.1:9002` 会静默跑成单上游）；装配期宜报错（与 C11 资源前置校验同精神），随配置治理任务一并考虑
- **T3.6b 审查 nit-1/nit-2（记录项，已随落账勘正）**：① doccheck links 计数时点漂移——正文 `links=308` 在绿提交 `39224eb` 逐字正确，收尾 docs 提交后 HEAD 为 310（取数点须后移到「docs 收尾提交之后」，gotchas 有行）；② 冒烟 [6]「5s 真实等待后」注释与证明逻辑时序不符——等待回流约 83 枚会使未结算世界同样过线（983−1901=−918 ≥ −1000），「未结算则 429」不成立；审查者以**即时发送**复得干净证明（900→拒 / 950→过，实测 200 且无 Retry-After），est=3000 的 hint（63~66）反过来成为结算的第二证。行为无缺陷，任务包证据节与 PR 正文注释已勘正
- **T3.6b 实现会话自审 nit×2（自审提出，未经独立审查复核——记录不处理，随 T3.7 观测治理）**：① RPM 检查先于 TPM——TPM 拒绝时已扣的 RPM token 被烧（令牌桶惯常语义；`chargeRateLimits` 注释只写了「Allow 拒不迁移」未覆盖此组合）——补一句注释；② admission 拒绝路径 `hs.attempts=0`，而总线 Event 消费约定「Attempts 零值按 1 计」→ 事件/存储面呈现为 1 attempt——一行注释声明口径
- **T3.7a 审查 nit-1/nit-2（记录项，已随落账勘正 2027-01-01）**：① 证据节补「T3.2b nit-2 复核推迟」一行——a 段零接线时无法有意义复核默认 4 次/120s（恰当性取决于接线后的真实叠乘），推迟至 **b 段接线后**复核、结论写进 b 段证据节；② 冒烟相 4 补写明**双 Storm 实例构造**（[1]–[3] 用默认 QueueTimeout 10s 等间隔放行 / [4] 用 100ms 独立实例即刻超时——单实例 100ms 下 [2] 即刻超时也是口径 5 的设计行为，审查者首跑即遇）
- **TPM 口径与上游精确对齐（挂账，随配置治理 [issue #32](https://github.com/wzxsdf/seakeep/issues/32)）**：本实现是单一合并桶（Reserve 预扣估算 / Settle 按 usage 五类合计冲正），上游口径为 ITPM/OTPM 分列 + cache read 不计 ITPM（[facts.md](facts.md) 2026-12-28）——方向保守（本机 token 预算语义，非上游限流仿真）；facts.md「cache write 是否计 ITPM」子项因官方页区域屏蔽**保持待复核**
- **windows runner 粗时钟 → TTFT 漏记（2026-12-22 发现；main `804f53a` windows CI 红×2，待拍板）**：
  `TestServe_MetricsEndpoint`（serve_test.go:496）连红两次，`ttft count = 0, want 1`；同树 ubuntu/macos
  绿、本地 windows `-race -count=200` 绿、纯 docs 提交（Go 代码树与绿的 `a2bc543` 全同）。根因（非可见性竞态——
  `Metrics.Handle` 里 requests 与 ttft 是同一次同步处理先后更新）：windows-latest runner 的单调时钟**粗粒度**，
  亚刻度的真实首字节时延 `time.Since` 精确返回 0 → `firstByteReader` 保持 0（proxy.go:58 注释
  「真实到达不可能为 0」的假设被打破）→ `Metrics.Handle` 守卫 `if e.FirstByte > 0`（metrics.go:110）
  把「量到 0」误判为「无响应体」不 Observe。**这是生产指标缺陷**（粗时钟 Windows 上 TTFT 漏记），
  时间敏感家族第 6 例（与第 1–5 例的挂钟/阈值/异步不同源）。CI 日志佐证：同 runner 多请求 `ttft_ms:0`。
  已按纪律停重跑（连续 2 次失败）。修复二选一（人拍板，单独小 PR 走，不进 T3.1 任务包）：
  **A（推荐）**：`Event` 增 `HasFirstByte bool`（core 在 n>0 时恒置位，哪怕量到 0），metrics 守卫改 bool——
  语义上不再把「量到 0」与「无体」混同；现有测试零改动即可在粗时钟 runner 上转绿。
  **B**：测试断言放宽（不推荐——把生产缺陷藏进测试容忍度）。
- **CI macos runner 窗口性故障（2026-12-21 15:38Z–17:42Z，已收尾）**：macos 作业连续 8 次 cancelled（恰 15 分钟零步骤——基建签名，gotchas 有完整事实链与处置口径）；同期 ubuntu/windows/cross-build 三门在每个提交上都绿。→ ✅ **已收尾**：窗口 17:43Z 恢复后两笔补跑均绿（合并提交 `dc8aa1c`、落账提交 `a3b2464` 各自四门全绿）；重试纪律留档——连续重试 2 次仍取消就停下记录事实链，等窗口恢复再补，不空转消耗 runners。尾注（2026-12-22）：`748745f` 自身的 run 随后也以 15m4s failure 收尾（同一窗口签名，第 9 次）——其内容（纯 docs）已被 `a2bc543` 的绿树完整覆盖，不再补跑空耗 runners。**2026-12-22 复发**：落账提交 `7afc3cf` 的 macos 又以 15m2s 零步骤取消（同窗 `cc9a276` 的 macos 13:40–13:43 实跑绿——非窗口整体坏死，抖动性饥饿）；已按纪律发起第一次重跑（落账时仍排队；纪律：连续 2 次取消即停，等窗口恢复再补）。**2026-12-23 收口**：`7afc3cf` 补跑一次即绿；`ef963ab` 的取消被后继 `349e6a3` 绿树覆盖不补跑；[PR #28](https://github.com/wzxsdf/seakeep/pull/28) 的 macos **三连零步取消**（15:56/16:20/16:36 三窗）——审查 Approve 后**人以其余证据裁决合并**（ubuntu/windows/cross + 审查者本地六门全绿 + 变异实证；事实链见 [PR 评论](https://github.com/wzxsdf/seakeep/pull/28#issuecomment-7959592106)）。日累计 5 次零步取消，窗口性饥饿无修复动作、只记录。尾注：`aab873f`（12-23）也吃了一次零步取消（同窗 `779dd92` macos 实跑绿）。**2026-12-27 复发（main 双连取消 + 补跑再取消）**：`c1baf60`（PR #30 合并提交）与 `f42b301`（T3.3a 落账 docs）的 macos 双双 15 分钟零步取消（16:24Z/16:34Z 两窗重叠），ubuntu/windows/cross 各自全绿；`f42b301` 的 macos **补跑再取消——连续 2 次即停**。非代码佐证：同 Go 树 `55959bc`（分支 run）与 `54d5610`（[PR #31](https://github.com/wzxsdf/seakeep/pull/31)）的 macos 实跑绿；main 树的 macos 绿由 PR #31 合并提交 CI 兜底。**尾注（同日）**：`9be816e`（看板回填）四门全绿含 macos 实跑 11 步——窗口恢复，main HEAD 的 macos 绿直接落袋，`c1baf60`/`f42b301` 同 Go 树的取消疑虑回溯解除。**尾注 2（同日晚）**：`6429bcc`（T3.4 落账 docs）的 macos 又零步取消一次（今日第 5 次），首次补跑即绿——窗口在恢复/饥饿间抖动，纪律（每 run 首次取消补跑一次、再取消即停）运转正常。**2026-12-30 复发（`e9c6b51` 双取消 + watcher 教训两条落账）**：main `e9c6b51`（T3.7a 看板回填 docs）的 macos 15 分钟零步取消连吃两次（run `52157895038`，19:12Z 首跑 / 补跑再取消）——连续 2 次即停；Go 树与 `c482d5e` 全同（其 macos 实跑绿 11 步）、同窗 [PR #38](https://github.com/wzxsdf/seakeep/pull/38) 的 macos 实跑绿——以 Go 树相同先例覆盖，不空耗 runners。**watcher 纪律（同日落账）**：`gh run list --commit` 必须用**全长提交号**（短号返回 0 条——runs=0 是没查到，不是完成态）；盯单个 run 用 run ID 或全长 SHA 钉死（分支切换会让 `HEAD` 漂移）。**2027-01-01 窗口恢复佐证**：main `13a6e2b` 的 macos 实跑绿 50s（run `52767065690`，四门一次全绿）。**同日补记（[PR #38](https://github.com/wzxsdf/seakeep/pull/38) 合并提交）**：`caa7d08f` 的 macos 15m2s failure（零步取消签名，run `52786907630`；ubuntu/windows/cross 各自绿）——同 Go 树的落账提交 `3b24a5a` 四门全绿（3m47s 含 macos 实跑）按先例覆盖，不补跑。**watcher 纪律补充**：循环里 `gh … 2>/dev/null` 会把「gh 调用失败（代理抖动）」与「runs=0 没查到」混同——watcher 输出里 gh 失败必须显式可见（本次已改：先探测失败再计数）。**2027-01-02 复发**：`21ffe6b`（T4.1 落账 docs）的 macos cancelled（run `53305996379`，零失败步骤——取消家族签名；ubuntu/windows/cross 各自绿）——同 Go 树的 `c042094`（T4.2 任务包 docs，晚 8 分钟）四门全绿含 macos 实跑，按同树绿 run 覆盖先例不补跑
- **T2.5a 审查 nit-2（挂账，后续迁移设计留意）**：maxBatchRows 随迁移持续收缩——v3 后 862 对默认 BatchSize 500 余量 1.7×；每加 6 列约 −137（862 → 725 → 588），与默认 500 渐近。当前无问题；届时上限护栏与默认值的间距值得一句注释
- **`261b100` 推 main 后 CI 未等到结果（2026-12-21 落账时发现）**：T2.5 任务包代笔提交在 main 的 CI macos 作业 **cancelled**（15m4s，runner 挂起后被取消，非测试红）——推送后未等 CI 就收会话，3 小时后落账才发现；同树的合并提交 `c9b3ba5` 四门全绿复证为环境抖动。动作纪律：**推 main 后必须等到 CI 出结果再收会话**
- **失败时错误打印两遍（T2.4b 冒烟发现；不在任何任务包内，未处理）**：根命令没设 cobra 的 `SilenceErrors`，cobra 打一行 `Error: …`，`Execute` 又打一行 `seakeep: …`——内容相同（T2.4a 冒烟的原始输出里就有，任务包那节节选漏了第二行）→ [issue #23](https://github.com/wzxsdf/seakeep/issues/23)，建议单独一个小 PR
- **价格表 JSON 重复键静默「后者胜」（T2.4b 实现期发现；任务包「严格校验」清单没覆盖，未处理）**：`{"input":1,"input":2}` 被 `encoding/json` 取 2——现有校验防的是拼错与缺项，不是复制粘贴出重复键 → [issue #24](https://github.com/wzxsdf/seakeep/issues/24)
- T2.3 审查 nit-2：usage/failures 的 --days 无上界（--days 100000 语义只是「since 很早」，保留期已清理，无害）——已记录，无需处理
- **PR #20（主线杂项，非任务包；2026-12-19 合并 → `588e281`）**：C2 契约测试抗 CI 噪声——2026-12-16 macos CI 单点红（`TestContract_C2_StreamNotBuffered` 的 5 ms 绝对阈值把 runner 调度噪声误判成「网关缓冲流」，本地实测滞后 max 1.2 ms）；失败线改为从被测属性推导（一个帧间隔 + 相邻到达交错断言），不删不跳过契约测试，§8.3 已在 PR 置顶披露；时间敏感家族第 4 例已入 gotchas。**同族复发（2027-01-01）**：泵版 `TestPump_ForwardsEachEventImmediately`（pump_test.go，同一 5ms 绝对阈值、未随 PR #20 一并改）在 [PR #39](https://github.com/wzxsdf/seakeep/pull/39) CI macos 首跑发作（帧 5 滞后 7.7ms；同一 run 修复提交的 macos 25s 绿——flake 未复发，时间敏感家族第 7 例）——修法照搬 PR #20 推导线（失败线从被测属性推导），改既有测试须 §8.3 获批，记录待拍板
- **main 合并后 CI 单点红（2026-12-21 落账时发现；不在任何任务包内，未处理，修法留给人定）**：PR #21 的合并提交 `7ebe543` 在 ubuntu 的 `make check` 红——`TestPump_ParityWithReverseProxy`（T1.5 对拍测试）客户端读到 `unexpected EOF`；同一棵树的下一提交 `426a5e7`（只多文档）四门全绿。已复现并定到根因（临时诊断文件已删、未入库）：标准库 `httputil.ReverseProxy` 把入站请求体**流式**交给 Transport 的 writeLoop，writeLoop「读到 EOF」与「关闭请求体」之间有个微秒级窗口；上游若在窗口内应答、ReverseProxy 开始向客户端写响应头，`http.Server` 会按历史行为丢弃（关闭）未关闭的请求体，writeLoop 随即读到 `invalid Read on closed Body` 并关闭上游连接，ReverseProxy 中止客户端响应。只有上游在收到请求体后微秒级应答才撞得上——所以只在「进程内假上游 + `-race`」的测试里偶发：本地 `-race -count=400` 复现 1 次（落在 ReverseProxy 那一腿），单独高频重放那一腿在第 836 / 12916 次复现；每轮新建服务器的形态 1000 轮未复现。那一腿不经过本仓库代码；生产路径理论上同构，但真实上游不可能微秒级应答。**建议单独一个小 PR**：让对拍基准那一腿不再流式转发入站请求体（包一层先读完再交给 ReverseProxy）；改既有测试须 §8.3 披露。**2026-12-22 复发（第二次）**：PR #27 合并提交 `cc9a276` 的 ubuntu 再次单点红（同测试）；同一 Go 代码树在 `7afc3cf` 的 ubuntu 上绿（13 分钟后）——与诊断的微秒级窗口竞态一致；M3 每次合并都可能咬到，**修复拍板的紧迫性升级**。**第 3 次复发（2026-12-23）**：`aab873f`（T3.3 草案，纯 docs）的 ubuntu 再次单点红（同测试）；同一 Go 代码树在 `779dd92` 的 ubuntu 上刚全绿——三次复发坐实「M3 每次合并都可能咬到」，本项为当前最高优先级待拍板。**第 4 次复发（2027-01-01）**：[PR #39](https://github.com/wzxsdf/seakeep/pull/39) head `ac4433d` 的 ubuntu 首跑红（run `53027268671`，同测试）——同 run macos/windows/cross 绿；失败作业按纪律补跑一次绿（2m34s）留痕，PR 四门全绿。本 PR 的 Go 树改动（dispatch 接线）与该测试无交集（竞态在测试本地对拍腿，已诊断）；「每次合并都可能咬到」持续兑现
- **T2.2 吞吐归因更正（2026-12-20，T2.4a 计划期探针）**：1352 行/秒的瓶颈是「多行 VALUES + 编号占位符 `?N`」的语句形态，不是 modernc 的 INSERT 本身——逐行（预编译）插入快约 45 倍（本机探针，非基准）→ **T2.4a 已重测：37.6k–48.7k 行/秒（三轮基准），T6.1 基线以任务包证据节为准**
- **T2.4a 实现期更正（2026-12-20）**：任务包初稿判定「`TestMigrate_UpgradeToPlaceholderV2` / `TestMigrate_ReopenViaMigrateOnlyRunsNew` 不受生产 v2 影响」有误——两测试第一步都用生产清单建库，清单到 v2 后占位 v2 被按版本号跳过。教训：给「既有测试是否受影响」下结论前，把清单真的改掉跑一遍

## 排期位置与保险

第 **4** 周 / 15 周（2026-12-09 起算；2026-12-28 是第 4 周第一天）。实际进度领先 02 §5 排期约一到两周——**M3 于 2027-01-01 收口**（8/8，较 02 §5 原排提前）。缓冲规则：整体顺延 ≤ 2 周，超过或连续两周投入 < 4 h
→ 启用 [02 §8 裁剪线](02-实施计划.md#8-裁剪线)（第 1 裁剪项：Web UI；mini agent 顺位第 2，已保住）。
M1 出口的学习检查点：合上电脑手写 60 行 SSE 解析器（对照 `internal/sse/decoder.go`）；
自检题：「上游每 20 秒才发一个 ping，你的网关要做什么？」
