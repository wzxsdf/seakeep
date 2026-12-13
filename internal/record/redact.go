package record

// Redact 把 b 中的密钥特征替换为 [REDACTED:<kind>]（红阶段桩：恒等返回）。
// 只作用于记录副本（ADR-0005）：转发路径永不调用本函数。
func Redact(b []byte) []byte {
	return b
}
