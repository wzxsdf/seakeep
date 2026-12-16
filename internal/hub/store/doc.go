// Package store 是遥测中枢的嵌入式存储（设计 §8.4 / ADR-0008，T2.2 落地）。
//
// 形态：telemetry.Bus 的订阅者（Handle 入队满则丢弃计数——不可协商项 3 与总线
// 同款契约）；SQLite（modernc.org/sqlite，纯 Go，Windows 免 gcc）；WAL +
// synchronous=NORMAL（进程被杀不丢已提交事务，断电丢最近事务）；单写者批量
// 落盘（500 行或 200ms 先到先触发）；claim.db 独占哨兵（「一个 serve 拥有一个
// 库」——双 serve 第二进程启动期拿到清晰错误，OS 锁随进程死亡自动释放）；
// 保留期默认 14 天（开库清理 + 每小时周期）；schema_migrations 严格递增迁移，
// v1 SQL 随二进制内嵌。
//
// 边界：默认只存元数据不存内容（ADR-0009）——Event 无正文字段，表里没有任何
// body 列，内容在结构上进不来；schema v1 范围裁剪为 requests 一表（关联键列
// 全集可空备好，T2.4 填值；events/attempts/spans 等按需迁移，生产者分别在
// OTel/M3）；读侧查询（queries.go，T2.3）经只读连接并发读，不与写者竞争（WAL）。
package store
