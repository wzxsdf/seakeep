-- v2（T2.4a）：关联键补全 + 真实 usage + tool_uses。
--
-- requests 加 7 列，全部 NOT NULL DEFAULT（与 v1 同一口径：可空语义用空串 / 0，
-- 免去 NULL 三值逻辑；已存在的行升级后自动取默认值）。ALTER TABLE ADD COLUMN
-- 在 SQLite 里只改元数据，带数据的旧库升级不重写表。
ALTER TABLE requests ADD COLUMN upstream_request_id   TEXT    NOT NULL DEFAULT '';  -- 上游响应头 request-id（§8.2 的 request_id）
ALTER TABLE requests ADD COLUMN session_source        TEXT    NOT NULL DEFAULT '';  -- session_id 的来源：header / metadata_session_id / metadata_user_id
ALTER TABLE requests ADD COLUMN input_tokens          INTEGER NOT NULL DEFAULT 0;   -- 以下 5 列是上游给的真实 usage；
ALTER TABLE requests ADD COLUMN output_tokens         INTEGER NOT NULL DEFAULT 0;   -- v1 的 est_input_tokens 是请求侧估算，保留不动
ALTER TABLE requests ADD COLUMN cache_read_tokens     INTEGER NOT NULL DEFAULT 0;
ALTER TABLE requests ADD COLUMN cache_write_5m_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE requests ADD COLUMN cache_write_1h_tokens INTEGER NOT NULL DEFAULT 0;

-- tool_uses：tool_use_id 的两侧记录（§8.2）——产出一侧（request_id = 产出该块的
-- requests 行）与消费一侧（result_request_id = 首个携带对应 tool_result 的请求，
-- 0 = 尚未见）。只存身份（id / name），不存入参——入参是内容（ADR-0009）。
-- 不声明外键：引用完整性由单写者的事务保证（保留期清理先删子表），不依赖每个
-- 连接的 PRAGMA foreign_keys。库里没有产出方的 tool_result（网关中途启用 / 换库）
-- 不建行——回链 UPDATE 匹配不到行即无事发生。
CREATE TABLE IF NOT EXISTS tool_uses (
    id                INTEGER PRIMARY KEY,
    request_id        INTEGER NOT NULL,             -- 产出该 tool_use 的 requests.id
    block_index       INTEGER NOT NULL,             -- 流式 content_block_start.index
    tool_use_id       TEXT    NOT NULL DEFAULT '',
    tool_name         TEXT    NOT NULL DEFAULT '',
    result_request_id INTEGER NOT NULL DEFAULT 0    -- 首个携带对应 tool_result 的 requests.id；0 = 尚未见
);
-- 一个请求的同一块只记一次（写入用 INSERT OR IGNORE：乱序流重复 start 不至于
-- 让整批回滚）；前缀 request_id 同时服务产出侧查询。
CREATE UNIQUE INDEX IF NOT EXISTS idx_tool_uses_block    ON tool_uses(request_id, block_index);
-- 回链按 tool_use_id 找行。
CREATE INDEX IF NOT EXISTS idx_tool_uses_tool_id   ON tool_uses(tool_use_id);
-- 消费侧查询（request <id> 的「它携带的 tool_result 产自哪」）。
CREATE INDEX IF NOT EXISTS idx_tool_uses_result    ON tool_uses(result_request_id);
