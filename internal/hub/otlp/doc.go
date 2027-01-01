// Package otlp 是遥测中枢的 OTLP 接收端（设计 §8，ADR-0008）。
//
// 职责：在 127.0.0.1:4318 接收 OTLP/HTTP（protobuf 与 JSON 两种编码）的
// logs / metrics / traces 三种信号，解码为统一事件进入 internal/telemetry
// 的事件总线；配合 trace 续接（traceparent → 与网关侧 attempt 合流）。
//
// 边界：只监听回环地址；只做「消费方」，绝不反向影响请求路径
// （ADR-0010：遥测失败丢弃并计数，永不阻塞请求）；
// 不依赖 gateway，与 gateway 只通过 telemetry 总线连接（AGENTS.md 依赖方向）。
//
// 已落地（T4.1a）：解码层——三信号 × 双编码（protobuf/protojson）→ 值域封顶后的
// LogRecord/MetricPoint/Span（封顶在转换时执行、截断如实计数）；Consumer 接口
// 形状对齐 Collector consumer（ADR-0008）。JSON 路径的 bytes 字段按 protojson
// 语义（base64，与 SDK http/json exporter 自洽；OTLP JSON 规范的 hex 形态是已知
// 分歧——facts.md）。接线（serve --otlp-listen、总线三 Kind、store v4）归 T4.1b。
//
// 计划任务：T4.1b（接收器接线）、T4.2（trace 续接）。
package otlp
