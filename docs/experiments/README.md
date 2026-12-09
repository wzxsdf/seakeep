# docs/experiments/

实验报告目录。约定（02 §8）：每份报告必须**一条命令可复现**（mock/chaos/lab），
每个数字都能溯源；报告必须有「局限」一节——任何时候都不砍。

| 编号 | 主题 | 计划任务 | 状态 |
| - | - | - | - |
| E1 | 429 风暴下的成功率对比（无网关 / 有网关） | T3.11 | planned |
| E2 | 断流与 TTFT 抖动下的表现 | T3.11 | planned |
| E3 | 客户端重试 × 网关重试的叠乘与治理 | T3.7 | planned |
| E4 | 真实 Claude Code + `seakeep mock` 假上游（零 token 成本端到端） | T3.11 | planned |
| E5 | 缓存未命中归因（分层 diff） | T2.5 | planned |
| E6 | Agent 韧性三组对比（裸 SDK / 经网关 / 自处理） | T5.6 | planned |
