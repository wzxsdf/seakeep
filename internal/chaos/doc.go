// Package chaos 是独立的故障注入代理（设计 §7，ADR-0006）。
//
// 职责：作为独立进程插在被测对象下游（客户端 → gateway → chaos → mock），
// 通过 toxiproxy 风格的 HTTP API（GET/POST/DELETE /proxies/{name}/toxics）
// 动态增删故障：网络类（延迟、带宽、超时、断连）与 LLM 特有类
// （TTFT 抖动、事件间隔放大、按事件序号/字节偏移截断、挂起、畸形
// input_json_delta、事件乱序、usage 篡改、ping 移除、流中 error 等）。
//
// 边界：**只允许显式启动**，且只绑定回环地址（AGENTS.md 不可协商项 5、ADR-0010）；
// 不解析业务语义，故障都作用在字节/事件层面。
//
// 计划任务：T3.9。
package chaos
