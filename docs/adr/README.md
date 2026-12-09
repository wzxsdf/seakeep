# 架构决策记录（ADR）

一个决定一个文件。文件名 `NNNN-<英文短名>.md`，编号只增不减。

**什么时候写**：做出了影响结构、且将来有人会问「为什么不用另一种」的选择时。任务包里已经定好的事不必重写。

**谁写**：实现者在 PR 里提出「待决」；你来拍板；拍板后由实现者落成文件。

**状态**：`proposed`（待拍板）→ `accepted` → 需要时 `superseded by NNNN`。不删除旧记录。

## 模板

```markdown
# NNNN · 标题

- 状态：proposed
- 日期：YYYY-MM-DD

## 背景
当时面对的约束与问题。事实要带来源。

## 决定
做了什么。

## 备选方案
考虑过什么，为什么没选。

## 后果
好的与坏的都要写。坏的后果往往是最有价值的部分。
```

## 索引

| 编号 | 标题 | 状态 |
| - | - | - |
| [0001](0001-language-and-shape.md) | 语言与形态：Go，单二进制多子命令 | accepted |
| [0002](0002-handwritten-proxy-core.md) | 代理核心手写，`ReverseProxy` 作对拍基准 | accepted |
| [0003](0003-unified-event-model.md) | 统一事件模型隔离协议与中间件 | accepted |
| [0004](0004-streaming-retry-boundary.md) | 流式重试边界：首个内容事件转发后不重试 | accepted |
| [0005](0005-read-only-passthrough.md) | 默认只读透传，脱敏只作用于记录副本 | accepted |
| [0006](0006-standalone-chaos.md) | 故障注入独立于网关部署 | accepted |
| [0007](0007-handwritten-core-algorithms.md) | 核心算法手写，成熟库只做对照 | accepted |
| [0008](0008-telemetry-storage-and-otlp.md) | 遥测存储与 OTLP 接收方式 | accepted |
| [0009](0009-no-content-by-default.md) | 默认不存内容 | accepted |
| [0010](0010-failure-policy-matrix.md) | 失败策略矩阵 | accepted |
