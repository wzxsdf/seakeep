-- v4（T4.1b）：Agent 自报 OTLP 三信号入库（01 §8 数据面——与网关侧同库不同表，
-- 对账按键 T4.4）。载荷已在 hub/otlp 解码层封顶（body 1 KiB / attrs 256 项·键 256 B·
-- 值 512 B / 桶 64，截断如实计数——AGENTS 不可协商项 4 的延伸），本层只搬运。
-- 时间戳是上游给的 unix nano（0 = 未带，如实存 0，不做本地时钟推断）；attrs/buckets
-- 以紧凑 JSON 数组承载（元数据，非内容）；保留期与 requests 同一套 14 天清理。
CREATE TABLE IF NOT EXISTS otlp_logs (
  id               INTEGER PRIMARY KEY,
  ts               INTEGER,
  observed_ts      INTEGER,
  severity_text    TEXT,
  severity_number  INTEGER,
  body             TEXT,
  body_truncated   INTEGER,
  attrs_json       TEXT,
  dropped_attrs    INTEGER,
  trace_id         TEXT,
  span_id          TEXT,
  service_name     TEXT
);
CREATE INDEX IF NOT EXISTS idx_otlp_logs_ts ON otlp_logs(ts);

CREATE TABLE IF NOT EXISTS otlp_metric_points (
  id                   INTEGER PRIMARY KEY,
  name                 TEXT,
  description          TEXT,
  unit                 TEXT,
  kind                 TEXT,
  temporality          TEXT,
  is_monotonic         INTEGER,
  start_ts             INTEGER,
  ts                   INTEGER,
  value                REAL,
  count                INTEGER,
  sum                  REAL,
  min                  REAL,
  max                  REAL,
  has_min_max          INTEGER,
  bucket_counts_json   TEXT,
  buckets_truncated    INTEGER,
  attrs_json           TEXT,
  service_name         TEXT
);
CREATE INDEX IF NOT EXISTS idx_otlp_metric_points_ts ON otlp_metric_points(ts);
CREATE INDEX IF NOT EXISTS idx_otlp_metric_points_name_ts ON otlp_metric_points(name, ts);

CREATE TABLE IF NOT EXISTS otlp_spans (
  id              INTEGER PRIMARY KEY,
  ts              INTEGER,
  start_ts        INTEGER,
  end_ts          INTEGER,
  trace_id        TEXT,
  span_id         TEXT,
  parent_span_id  TEXT,
  name            TEXT,
  kind            TEXT,
  status          TEXT,
  attrs_json      TEXT,
  dropped_attrs   INTEGER,
  service_name    TEXT
);
CREATE INDEX IF NOT EXISTS idx_otlp_spans_ts ON otlp_spans(ts);
CREATE INDEX IF NOT EXISTS idx_otlp_spans_trace ON otlp_spans(trace_id);
