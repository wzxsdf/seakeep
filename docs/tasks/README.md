# docs/tasks/

任务包目录：**一个会话一个任务**（AGENTS.md 工作流程）。任务包从
[02-实施计划.md](../02-实施计划.md) 的同名任务展开为 `T<编号>.md`，格式见
[template.md](template.md)。开工前先建包，会话结束前更新「进度笔记」。

## 状态一览

| 任务 | 状态 | 日期 | 备注 |
| - | - | - | - |
| T0.1 | done | 2026-12-09 | 人 + ZCode 在立项会话中完成；细节见 [T0.1.md](T0.1.md) |
| T0.2 | done | 2026-12-09 | 仓库骨架与质量门禁；细节见 [T0.2.md](T0.2.md) |
| T0.3 | done | 2026-12-09 | CI 线上全绿（run 48225599876）；首跑两坑修复记录见 [T0.3.md](T0.3.md) |
| T0.4 | done | 2026-12-09 | 文档基线入库，doccheck 工具就位（见 [T0.4.md](T0.4.md)） |
| T1.1 | done | 2026-12-09 | PR #1 已合并、CI 绿；验收线经拍板修订，挂账见 [T1.1.md](T1.1.md) 与 issues #2/#3 |
| T1.2 | done | 2026-12-09 | PR #4/#5 已合并、审查通过；实现 diff 784 行 > 400 硬规则经人拍板拆两 PR（见 [T1.2.md](T1.2.md)） |
| T1.3 | done | 2026-12-10 | mock 假上游（PR #6/#7）；2026-12-11 事后审计达标，并发 major-1 修复 PR #9（见 [T1.3.md](T1.3.md)） |
| T1.4 | done | 2026-12-12 | 代理核心·请求侧（PR #10，squash → `1092cc9`） |
| T1.5 | done | 2026-12-13 | 代理核心·流式泵（PR #12 → `47966c7`） |
| T1.6 | done | 2026-12-13 | 契约测试集 13 条（PR #13 → `e993727`；变异抽检 3/3） |
| T1.7 | done | 2026-12-13 | 录制器（PR #14 → `bc3cd9d`；一轮 Request changes 处置后 Approve） |
| T1.7b | done | 2026-12-14 | serve 接线（PR #15 → `e3eb75f`） |
| T1.8 | done | 2026-12-14 | 接真实 Claude Code（PR #16 → `055dc33`）；M1 出口达成，tag `v0.1` |
| T2.1 | done | 2026-12-15 | 遥测底座（PR #17 → `4f22fae`） |
| T2.2 | done | 2026-12-16 | 存储（PR #18 → `f6b1a6a`） |
| T2.3 | done | 2026-12-17 | 查询与 CLI（PR #19 → `a3955a2`；critical-1 挂钟处置后合并） |
| T2.4 | done | 2026-12-21 | a 段关联键（PR #21 → `7ebe543`）+ b 段计价（PR #22 → `0910914`） |
| T2.5 | done | 2026-12-21 | 缓存健康 a 段（PR #25 → `c9b3ba5`）+ b 段 TTL 提示（PR #26 → `dc8aa1c`）；M2 出口复核 + tag `v0.2`（2026-12-22）；验收 1 真实会话挂账由人执行 |
| T3.1 | done | 2026-12-22 | 重试器与退避（[PR #27](https://github.com/wzxsdf/seakeep/pull/27) → `cc9a276`；审查 Approve——五变异全抓、分类器复用协议层的架构出入获认可） |
| T3.2 | done | 2026-12-23 | a 段（[PR #28](https://github.com/wzxsdf/seakeep/pull/28) → `6b61d3c`）+ b 段（[PR #29](https://github.com/wzxsdf/seakeep/pull/29) → `7105db8`）双 Approve 合并；验收 4（真实 Claude Code 前导断连）由人执行挂账（见 [T3.2.md](T3.2.md)） |
| T3.3 | done | 2026-12-27 | a 段（[PR #30](https://github.com/wzxsdf/seakeep/pull/30) → `c1baf60`）+ b 段（[PR #31](https://github.com/wzxsdf/seakeep/pull/31) → `5c71c2c`）双 Approve 合并；验收 3 真实客户端形态由人择机执行挂账（见 [T3.3.md](T3.3.md)） |
| T3.4 | done | 2026-12-27 | 熔断器（[PR #33](https://github.com/wzxsdf/seakeep/pull/33) → `866aff7`，审查 Approve、minor-1 数字勘正合并前完成）；见 [T3.4.md](T3.4.md) |
| T3.5 | done | 2026-12-27 | a 段（[PR #34](https://github.com/wzxsdf/seakeep/pull/34) → `fd2b100`）+ b 段（[PR #35](https://github.com/wzxsdf/seakeep/pull/35) → `442bcaa`）双 Approve 合并；b 段 minor-1 偏差声明/minor-2 数字勘正合并前完成，nit-1/nit-2 记挂账（见 [T3.5.md](T3.5.md)） |
| T3.6 | done | 2026-12-27 | a 段（[PR #36](https://github.com/wzxsdf/seakeep/pull/36) → `9226549`；审查 Request changes、major-1 合并前修复）+ b 段（[PR #37](https://github.com/wzxsdf/seakeep/pull/37) → `e4c1e82`；审查 Approve 合并前零动作）合并；facts.md 待复核 3 复核随 b 段交付；TPM 口径精确对齐挂 #32（见 [T3.6.md](T3.6.md)） |
| T3.7 | ✅ done | 2026-12-28 | a 段 ✅（[PR #38](https://github.com/wzxsdf/seakeep/pull/38) → `caa7d08f`）+ b 段 ✅（[PR #39](https://github.com/wzxsdf/seakeep/pull/39) → `f7834e5`，2027-01-01，审查双 Approve 合并前零动作）——跨层重试治理（算法面 + dispatch 接线 + 并入挂账三件 + 观测 + `--retry-govern` + serve 冒烟 E3 端到端 16 ≪ 40）；**M3 8/8 收口**（见 [T3.7.md](T3.7.md)） |
| T4.1 | done | 2027-01-02 | a 段（[PR #40](https://github.com/wzxsdf/seakeep/pull/40) → `0f96445`）+ b 段（[PR #41](https://github.com/wzxsdf/seakeep/pull/41) → `3a19d1b`，合并提交 CI 四门绿 4m21s）双 Approve 合并——OTLP 接收三信号（解码 + serve `--otlp-listen` 装配 + 总线三 Kind + store v4 三表 + SDK 往返到库）；验收 1/3/4 过，验收 2 真实 Claude Code 导出挂账由人执行（见 [T4.1.md](T4.1.md)） |
| T4.2 | 🔧 in review | 2027-01-03 | [PR #42](https://github.com/wzxsdf/seakeep/pull/42)——trace 续接（方案 B：core 手写最小 attempt Span + SpanSink 窄接口 + serve 装配落 `otlp_spans`；严格 W3C 解析 + 请求级 root 兜底；每 attempt 恰一含未触上游形态；fuzz 115 万次 0 失败、冒烟 LINEAGE=ok；偏差与收紧声明见证据节）（见 [T4.2.md](T4.2.md)） |

状态取值与生命周期语义：planned / drafted / approved / implementing /
in-review / done / partial / cut，见 [03 §4](../03-工程实践手册.md#4-任务生命周期)。
