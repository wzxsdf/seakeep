package store

import (
	"database/sql"
	"embed"
	"fmt"
	"time"
)

// migration 是一个顺序 schema 版本。id 必须严格递增；sql 在单事务内执行
// （失败回滚且版本不前进——升级半途而废不会留下半套 schema）。
type migration struct {
	id  int
	sql string
}

//go:embed migrations/v1.sql migrations/v2.sql migrations/v3.sql migrations/v4.sql
var migrationsFS embed.FS

// productionMigrations 是生产迁移清单。追加版本：新建 migrations/v<N>.sql，
// 在此追加一项（id 严格 +1，永不改写已发布版本的 SQL——已存在的库按版本号
// 跳过旧项），并把文件名加进上面的 embed 指令。占位 v2 只出现在测试注入面
// （TestMigrate_UpgradeToPlaceholderV2）；生产的 v2 是 T2.4a 的关联键 / usage /
// tool_uses，v3 是 T2.5a 的分层身份哈希。
func productionMigrations() []migration {
	return []migration{
		{id: 1, sql: mustEmbed("migrations/v1.sql")},
		{id: 2, sql: mustEmbed("migrations/v2.sql")},
		{id: 3, sql: mustEmbed("migrations/v3.sql")},
		{id: 4, sql: mustEmbed("migrations/v4.sql")},
	}
}

func mustEmbed(name string) string {
	b, err := migrationsFS.ReadFile(name)
	if err != nil {
		panic(fmt.Sprintf("store: 内嵌迁移缺失 %s: %v（编程错误）", name, err))
	}
	return string(b)
}

// migrate 把库升级到 ms 覆盖的最高版本，返回当前版本。
// 幂等：已应用（version >= m.id）的项跳过；重复执行同一清单是普通操作
// （Store 每次重开都会跑）。
func migrate(db *sql.DB, ms []migration) (int, error) {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return 0, fmt.Errorf("store: 建 schema_migrations: %w", err)
	}
	var cur int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&cur); err != nil {
		return 0, fmt.Errorf("store: 读迁移版本: %w", err)
	}
	for _, m := range ms {
		if m.id <= cur {
			continue
		}
		if m.id != cur+1 {
			return cur, fmt.Errorf("store: 迁移版本不连续：当前 %d，下一项 %d（清单必须严格递增）", cur, m.id)
		}
		tx, err := db.Begin()
		if err != nil {
			return cur, fmt.Errorf("store: 迁移 v%d 开事务: %w", m.id, err)
		}
		if _, err := tx.Exec(m.sql); err != nil {
			_ = tx.Rollback()
			return cur, fmt.Errorf("store: 迁移 v%d 执行: %w", m.id, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			m.id, time.Now().UTC().Format(time.RFC3339)); err != nil {
			_ = tx.Rollback()
			return cur, fmt.Errorf("store: 迁移 v%d 记录版本: %w", m.id, err)
		}
		if err := tx.Commit(); err != nil {
			return cur, fmt.Errorf("store: 迁移 v%d 提交: %w", m.id, err)
		}
		cur = m.id
	}
	return cur, nil
}
