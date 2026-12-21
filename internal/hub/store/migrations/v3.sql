-- v3（T2.5a）：分层身份哈希——缓存健康的相邻轮分层 diff（ADR-0009 的结构哈希，
-- 不是内容、不可反推）。三列存 JSON 数组：请求体 system / tools / messages 逐元素
-- 的原始 JSON 切片 SHA-256 截短 16 hex，最多 256 项、保留前缀（前缀比较靠头部）；
-- *_total 是实际项数（含未哈希的封顶尾巴——超长对话的尾部比对如实降级）。
-- '[]' / 0 = 无信息（老库行、解析失败、字段缺失），消费方不得解读为「无变化」。
ALTER TABLE requests ADD COLUMN system_hashes  TEXT    NOT NULL DEFAULT '[]';
ALTER TABLE requests ADD COLUMN system_total   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE requests ADD COLUMN tools_hashes   TEXT    NOT NULL DEFAULT '[]';
ALTER TABLE requests ADD COLUMN tools_total    INTEGER NOT NULL DEFAULT 0;
ALTER TABLE requests ADD COLUMN message_hashes TEXT    NOT NULL DEFAULT '[]';
ALTER TABLE requests ADD COLUMN message_total  INTEGER NOT NULL DEFAULT 0;
