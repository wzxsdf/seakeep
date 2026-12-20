package store

// T2.2 验收 4 的测试：迁移器——fresh 建 v1、重复打开幂等、注入占位 v2 验证
// 升级路径（生产清单不含占位迁移；注入面就是这里用的 Migrations 配置）。

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// openRaw 打开一个裸库（不走 Store 装配）——迁移器测试只关心 SQL 层。
func openRaw(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "seakeep.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func schemaVersion(t *testing.T, db *sql.DB) int {
	t.Helper()
	var v int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&v); err != nil {
		t.Fatalf("读 schema_migrations: %v", err)
	}
	return v
}

func TestMigrate_FreshCreatesV1(t *testing.T) {
	db := openRaw(t, t.TempDir())
	v, err := migrate(db, productionMigrations())
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// T2.4a（手册 §8.3，人已批准）：生产清单出现 v2 后 fresh 库落在清单最高版本——
	// 断言由「== 1」改为「== 清单末项版本」；不删、不跳过、不改名。
	want := productionMigrations()[len(productionMigrations())-1].id
	if v != want {
		t.Fatalf("fresh 库版本 = %d, want %d", v, want)
	}
	if got := schemaVersion(t, db); got != want {
		t.Fatalf("schema_migrations 版本 = %d, want %d", got, want)
	}
	// requests 表存在且主键可用
	if _, err := db.Exec(`INSERT INTO requests (req_id, ts) VALUES (1, 1)`); err != nil {
		t.Fatalf("v1 建表后插入失败: %v", err)
	}
	// 索引存在（EXPLAIN QUERY PLAN 用得上 idx_requests_ts——T2.3 验收的伏笔）。
	// 输出列序 (id, parent, notused, detail)：plan 文本在 detail 列。
	var plan string
	if err := db.QueryRow(`EXPLAIN QUERY PLAN SELECT * FROM requests WHERE ts > 0`).
		Scan(new(int), new(int), new(int), &plan); err != nil {
		t.Fatalf("EXPLAIN: %v", err)
	}
	if !strings.Contains(plan, "idx_requests_ts") {
		t.Errorf("ts 查询未走 idx_requests_ts: %q", plan)
	}
}

func TestMigrate_ReopenIdempotent(t *testing.T) {
	dir := t.TempDir()
	db := openRaw(t, dir)
	if _, err := migrate(db, productionMigrations()); err != nil {
		t.Fatalf("首次 migrate: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO requests (req_id, ts) VALUES (42, 42)`); err != nil {
		t.Fatalf("插入: %v", err)
	}
	// 二次执行（等价于重开时跑同一清单）：不得报错、不得重复、数据仍在
	if _, err := migrate(db, productionMigrations()); err != nil {
		t.Fatalf("重复 migrate: %v", err)
	}
	// T2.4a（§8.3 已批准）：同上，版本断言改为清单最高版本。
	want := productionMigrations()[len(productionMigrations())-1].id
	if got := schemaVersion(t, db); got != want {
		t.Fatalf("幂等后版本 = %d, want %d", got, want)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM requests`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("幂等后数据行 = %d (err=%v), want 1", n, err)
	}
}

func TestMigrate_UpgradeToPlaceholderV2(t *testing.T) {
	// 升级路径（验收 4）：v1 数据 → 注入占位 v2 → 版本前进、旧数据可读、新列在。
	// 占位 v2 只存在于测试注入面，生产清单（productionMigrations）不含它。
	dir := t.TempDir()

	db := openRaw(t, dir)
	// T2.4a（手册 §8.3，人已批准）：基线显式只到 v1——生产清单已含真实的 v2，若用完整
	// 清单建库，下面注入的占位 v2（id 同为 2）会被按版本号跳过。
	if _, err := migrate(db, productionMigrations()[:1]); err != nil {
		t.Fatalf("v1: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO requests (req_id, ts, model) VALUES (7, 7, 'glm-5.3')`); err != nil {
		t.Fatalf("v1 插入: %v", err)
	}

	v2 := migration{id: 2, sql: `ALTER TABLE requests ADD COLUMN note TEXT NOT NULL DEFAULT ''`}
	if _, err := migrate(db, []migration{productionMigrations()[0], v2}); err != nil {
		t.Fatalf("升级 v2: %v", err)
	}
	if got := schemaVersion(t, db); got != 2 {
		t.Fatalf("升级后版本 = %d, want 2", got)
	}
	var model, note string
	var reqID int64
	if err := db.QueryRow(`SELECT req_id, model, note FROM requests WHERE req_id = 7`).Scan(&reqID, &model, &note); err != nil {
		t.Fatalf("升级后旧数据不可读: %v", err)
	}
	if model != "glm-5.3" || note != "" {
		t.Fatalf("旧数据/新列默认值不符: model=%q note=%q", model, note)
	}
	// 再跑一次同清单：v2 不重复执行
	if _, err := migrate(db, []migration{productionMigrations()[0], v2}); err != nil {
		t.Fatalf("升级后重复 migrate: %v", err)
	}
	if got := schemaVersion(t, db); got != 2 {
		t.Fatalf("重复升级后版本 = %d, want 2", got)
	}
}

func TestMigrate_ReopenViaMigrateOnlyRunsNew(t *testing.T) {
	// 模拟 Store 重开路径：同一 dir，先 v1 后 v1+v2——迁移器只跑新版本。
	dir := t.TempDir()
	db := openRaw(t, dir)
	// T2.4a（§8.3 已批准）：同上，基线显式只到 v1，注入的占位 v2 才会真正执行。
	if _, err := migrate(db, productionMigrations()[:1]); err != nil {
		t.Fatalf("v1: %v", err)
	}
	_ = db.Close()

	db2, err := sql.Open("sqlite", filepath.Join(dir, "seakeep.db"))
	if err != nil {
		t.Fatalf("重开: %v", err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	v2 := migration{id: 2, sql: `CREATE TABLE IF NOT EXISTS marker (id INTEGER PRIMARY KEY)`}
	if _, err := migrate(db2, []migration{productionMigrations()[0], v2}); err != nil {
		t.Fatalf("重开并升级: %v", err)
	}
	if got := schemaVersion(t, db2); got != 2 {
		t.Fatalf("重开升级后版本 = %d, want 2", got)
	}
	if _, err := db2.Exec(`INSERT INTO marker (id) VALUES (1)`); err != nil {
		t.Fatalf("v2 表不可用: %v", err)
	}
}
