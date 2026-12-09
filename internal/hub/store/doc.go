// Package store 是遥测中枢的嵌入式存储（设计 §8，ADR-0008）。
//
// 职责：SQLite（modernc.org/sqlite，纯 Go，Windows 免 gcc）；WAL 模式；
// 单写者 + 批量落盘（200 ms 或 500 行触发）；有界入队队列，满了丢弃并计数；
// 按保留期（默认 14 天）清理；schema 版本化迁移随二进制内嵌。
//
// 边界：默认只存元数据不存内容（ADR-0009）；表结构以设计 §8.4 为准
// （requests / attempts / tool_uses / events / spans / sessions）；
// 读侧走只读连接，不与写者竞争。
//
// 计划任务：T2.2。
package store
