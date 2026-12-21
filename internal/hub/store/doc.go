// Package store 是遥测中枢的嵌入式存储（设计 §8.4 / ADR-0008，T2.2 落地）。
//
// 形态：telemetry.Bus 的订阅者（Handle 入队满则丢弃计数——不可协商项 3 与总线
// 同款契约）；SQLite（modernc.org/sqlite，纯 Go，Windows 免 gcc）；WAL +
// synchronous=NORMAL（进程被杀不丢已提交事务，断电丢最近事务）；单写者批量
// 落盘（500 行或 200ms 先到先触发）；claim.db 独占哨兵（「一个 serve 拥有一个
// 库」——双 serve 第二进程启动期拿到清晰错误，OS 锁随进程死亡自动释放）；
// 保留期默认 14 天（开库清理 + 每小时周期）；schema_migrations 严格递增迁移，
// v1/v2/v3 SQL 随二进制内嵌（v3 = T2.5a 的分层身份哈希：结构哈希不是内容，ADR-0009）。
//
// 边界：默认只存元数据不存内容（ADR-0009）——Event 无正文字段，表里没有任何
// body 列，内容在结构上进不来；events/attempts/spans 等按需迁移，生产者分别在
// OTel/M3；读侧查询（queries.go，T2.3）经只读连接并发读，不与写者竞争（WAL）；多条查询
// 的读侧函数在一个只读事务里取同一个快照（T2.4b：usage 的聚合、按模型拆分、时延三条
// 查询因此对得上，serve 持续写入时也是）。
//
// T2.4a 起的写入形态：单事务内逐行预编译 INSERT（tool_uses 要关联到 requests 行的
// rowid，多行 VALUES 拿不到）；tool_uses 表记 tool_use_id 的两侧——产出它的请求与
// 首个携带对应 tool_result 的请求（回链 0 = 尚未见），只存身份不存入参；保留期
// 清理在同一事务先删子表再删父行。
package store
