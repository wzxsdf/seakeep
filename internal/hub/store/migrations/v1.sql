-- v1（T2.2）：遥测中枢首版 schema。
-- 范围裁剪（任务包显式记录）：只有 requests 一表——events/attempts/tool_uses/
-- spans/sessions 的生产者分别在 OTel（T4.1）、重试（M3）、关联键（T2.4）；
-- 空表无收益只添维护面，迁移器就是为增量建表准备的。
-- 所有关联键列为 NOT NULL DEFAULT ''（§8.2 全集；T2.4 起填值）——可空列在
-- SQLite 里与默认空串的查询成本无差，后者免去 NULL 三值逻辑。
-- 无任何 body/内容列（ADR-0009：默认只存元数据，结构上收不到内容——
-- telemetry.Event 本身无正文字段）。
CREATE TABLE IF NOT EXISTS requests (
    id               INTEGER PRIMARY KEY,          -- rowid：库内主键（req_id 是进程内序号，重启重来）
    req_id           INTEGER NOT NULL,             -- serve 进程内自增序号（telemetry.Event.ReqID）
    ts               INTEGER NOT NULL,             -- 收尾时刻 unix nano UTC（Event.Time）
    method           TEXT    NOT NULL DEFAULT '',
    path             TEXT    NOT NULL DEFAULT '',
    query            TEXT    NOT NULL DEFAULT '',  -- RawQuery 原样（如 beta=true）
    model            TEXT    NOT NULL DEFAULT '',  -- 高基数字段：只入行，绝不入指标标签（T2.1 口径）
    stream           INTEGER NOT NULL DEFAULT 0,   -- 0/1
    status           INTEGER NOT NULL DEFAULT 0,   -- 上游状态码；0 = 未到达上游
    req_bytes        INTEGER NOT NULL DEFAULT 0,
    resp_bytes       INTEGER NOT NULL DEFAULT 0,
    resp_content_type TEXT   NOT NULL DEFAULT '',
    est_input_tokens INTEGER NOT NULL DEFAULT 0,   -- 请求侧估算；真实 usage 列随 T2.4 迁移加
    events           INTEGER NOT NULL DEFAULT 0,   -- 流式事件数；非流式 0
    parse_errs       INTEGER NOT NULL DEFAULT 0,
    truncated        INTEGER NOT NULL DEFAULT 0,   -- 0/1：流未到 message_stop
    duration_ms      INTEGER NOT NULL DEFAULT 0,
    first_byte_ns    INTEGER NOT NULL DEFAULT 0,   -- Event.FirstByte（time.Duration）纳秒；0=无响应体
    err              TEXT    NOT NULL DEFAULT '',  -- 网关侧错误摘要（不含密钥）
    -- §8.2 关联键全集（可空语义用空串；T2.4 适配层起填）
    session_id        TEXT NOT NULL DEFAULT '',
    agent_id          TEXT NOT NULL DEFAULT '',
    parent_agent_id   TEXT NOT NULL DEFAULT '',
    prompt_id         TEXT NOT NULL DEFAULT '',
    request_class     TEXT NOT NULL DEFAULT '',
    client_request_id TEXT NOT NULL DEFAULT '',
    traceparent       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_requests_ts      ON requests(ts);        -- 今日用量/时间窗（T2.3）
CREATE INDEX IF NOT EXISTS idx_requests_status  ON requests(status);    -- 失败查询（T2.3）
CREATE INDEX IF NOT EXISTS idx_requests_session ON requests(session_id);-- 会话时间线（T2.3/T2.5）
