package record

import "regexp"

// redactRule 一条密钥特征规则；命中替换为 [REDACTED:<kind>]。
// 口径 3：宁多勿漏（占位可读），但长度下限/结构校验防误伤普通文本。
type redactRule struct {
	re   *regexp.Regexp
	kind string
}

// redactRules 的顺序即应用顺序（sk-ant- → Bearer → 私钥块 → JWT → AWS key）。
var redactRules = []redactRule{
	// Anthropic API key：sk-ant- 前缀 + ≥20 长随机段（官方密钥远长于此，普通文本
	// 撞不上这个前缀+长度组合）
	{regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{20,}`), "anthropic-key"},
	// Bearer 凭证：RFC 7235 方案名大小写不敏感；token 取 RFC 7230 tchar 全集
	//（审查 nit-1：缺 $%!#&'*^| 会让含这些字符的 token 前半替换、尾部残留）
	{regexp.MustCompile(`(?i)\bBearer[ \t]+[A-Za-z0-9._~+/$%!#&'*^|=-]+`), "bearer-token"},
	// 跨行私钥块：PEM 头尾对（RSA/EC/PKCS#8 都匹配 [A-Z ]*PRIVATE KEY），内容段非贪婪
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`), "private-key"},
	// JWT：三段 base64url 且首段以 eyJ 开头（`{"` 的 base64）；两段残缺不算（误伤反例）
	{regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`), "jwt"},
	// AWS access key id：永久 AKIA / 临时 ASIA + 恰 16 位大写数字，词边界防截断误伤
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), "aws-access-key"},
}

// Redact 把 b 中的密钥特征替换为 [REDACTED:<kind>]，返回新切片（不改写入参）。
// 只作用于记录副本（ADR-0005）：转发路径永不调用本函数。
func Redact(b []byte) []byte {
	out := b
	for _, r := range redactRules {
		out = r.re.ReplaceAll(out, []byte("[REDACTED:"+r.kind+"]"))
	}
	return out
}
