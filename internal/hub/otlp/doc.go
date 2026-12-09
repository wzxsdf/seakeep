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
// 计划任务：T4.1（接收器）、T4.2（trace 续接）。
package otlp
