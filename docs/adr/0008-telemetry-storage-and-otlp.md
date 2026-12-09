# 0008 · 遥测存储与 OTLP 接收方式

- 状态：accepted
- 日期：2026-12-08

## 背景

- 单机个人使用，事件量在每天数千到数十万条量级。
- 开发机是 Windows，且本机的 gcc 版本较旧。
- Claude Code 的 OTLP 导出对 `http://` 端点默认使用 `http/protobuf`，也支持 `http/json` 与 gRPC。
- OpenTelemetry Collector 可以作为库嵌入，但依赖树庞大。

## 决定

- **存储**：SQLite，驱动用纯 Go 的 `modernc.org/sqlite`（无需 cgo，交叉编译友好）。WAL 模式；单写者 goroutine 加批量提交；队列有界，满了丢弃并计数；内建迁移器；默认保留 14 天。
- **OTLP 接收**：直接使用 `go.opentelemetry.io/proto/otlp` 的数据结构解码，支持 HTTP/protobuf 与 HTTP/JSON。内部消费者接口的形状对齐 Collector 的 consumer，以便将来需要时替换为内嵌的 `otlpreceiver`。
- **优先级**：先做 logs 与 metrics（Claude Code 默认导出的两个信号），再做 traces（beta 链路追踪），gRPC 监听最后做。

## 备选方案

- 内嵌 OpenTelemetry Collector 的 `otlpreceiver`：协议兼容性最有保障；未选为先，因为依赖树大、构建慢、二进制体积大，而首期只需要三个 HTTP 端点。
- 直接写 JSONL 文件加内存索引：最简单；未选，因为需要按会话、按请求、按时间范围的查询，以及并发读写。
- DuckDB：分析能力强；未选，因为 cgo 依赖重，且数据量用不到。

## 后果

- 好：零外部依赖，Windows 上开箱即用；SQL 查询本身是可展示的后端技能。
- 坏：自己承担 OTLP 解码的兼容性风险，需要用 OpenTelemetry Go SDK 做「往返测试」兜底。
- 坏：若将来要支持大规模部署，需要更换存储——接口上保留这个可能，但不为它提前设计。
