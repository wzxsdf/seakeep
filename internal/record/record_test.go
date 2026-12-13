package record

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m) // 与 cli/sse/core 包同一模式：测试不留 goroutine
}

// fakeClock 注入时钟：时间戳与按日滚动共用（Config.Now，缺省 time.Now 的替身）。
type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time { return c.t }

func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

// readAllFiles 读目录下全部文件（名 → 内容），并断言目录非空。
func readAllFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读目录 %s: %v", dir, err)
	}
	if len(entries) == 0 {
		t.Fatalf("目录 %s 为空：未产生任何录制文件", dir)
	}
	m := make(map[string]string, len(entries))
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("读 %s: %v", e.Name(), err)
		}
		m[e.Name()] = string(b)
	}
	return m
}

// singleFile 返回目录里唯一文件的内容（多文件时报错并列出）。
func singleFile(t *testing.T, dir string) string {
	t.Helper()
	files := readAllFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("期望恰好 1 个录制文件, got %d: %v", len(files), fileNames(files))
	}
	for _, v := range files {
		return v
	}
	panic("unreachable")
}

func fileNames(m map[string]string) []string {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	return names
}

// contentWire 是落盘 content 字段的读回形状（与 doc.go 格式契约对应）。
type contentWire struct {
	RequestBody      string `json:"request_body"`
	RequestEncoding  string `json:"request_encoding"`
	ResponseBody     string `json:"response_body"`
	ResponseEncoding string `json:"response_encoding"`
	Truncated        bool   `json:"truncated"`
}

// TestRecord_ContentOff_SentinelNeverLands 是验收 1：content: off 时，调用方即便
// 误填内容，落盘文件也不得出现任何提示词文本（哨兵字符串 + content 字段全查）。
func TestRecord_ContentOff_SentinelNeverLands(t *testing.T) {
	dir := t.TempDir()
	rec, err := New(Config{Dir: dir, Content: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec.Record(RequestRecord{
		Method: "POST", Path: "/v1/messages", Model: "claude-sonnet-4-5", Status: 200,
		Content: &ContentRecord{ // 误填：录制器必须剥离
			RequestBody:  []byte(`{"messages":[{"content":"SENTINEL-PROMPT-紫槐-777"}]}`),
			ResponseBody: []byte(`{"text":"SENTINEL-RESP-紫槐-888"}`),
		},
	})
	if err := rec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	body := singleFile(t, dir)
	if strings.Contains(body, "SENTINEL") {
		t.Fatalf("哨兵字符串泄进落盘文件（默认不存内容被违反）：\n%s", body)
	}
	for _, key := range []string{`"content"`, "request_body", "response_body"} {
		if strings.Contains(body, key) {
			t.Fatalf("content: off 的行里出现 %s 字段：\n%s", key, body)
		}
	}
}

// TestRecord_ContentOn_Replayable 是验收 2 + 口径 4：content: on 时一行内含完整
// 内容，读回可还原非敏感字节（UTF-8 与二进制 base64 两条编码路径）；HTML 字符
// 不做 \u 转义（金样本回放等价、文件可读）。
func TestRecord_ContentOn_Replayable(t *testing.T) {
	dir := t.TempDir()
	rec, err := New(Config{Dir: dir, Content: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	reqBody := `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"中文 prompt <with>&html</with>"}]}`
	respBody := []byte{0x00, 0xFF, 0xFE, 'b', 'i', 'n', 0x00}
	rec.Record(RequestRecord{
		Method: "POST", Path: "/v1/messages", Model: "claude-sonnet-4-5", Status: 200,
		Content: &ContentRecord{RequestBody: []byte(reqBody), ResponseBody: respBody},
	})
	if err := rec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw := singleFile(t, dir)

	var got struct {
		Time    string `json:"time"`
		Model   string `json:"model"`
		Content struct {
			RequestBody      string `json:"request_body"`
			RequestEncoding  string `json:"request_encoding"`
			ResponseBody     string `json:"response_body"`
			ResponseEncoding string `json:"response_encoding"`
			Truncated        bool   `json:"truncated"`
		} `json:"content"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("读回 JSONL: %v\n%s", err, raw)
	}
	if got.Time == "" || got.Model != "claude-sonnet-4-5" {
		t.Fatalf("元数据缺失/不符: time=%q model=%q", got.Time, got.Model)
	}
	if got.Content.Truncated {
		t.Fatal("未超限不得标记截断")
	}
	// UTF-8 路径：无密钥时 Redact 恒等 → 逐字节还原
	if got.Content.RequestEncoding != "utf8" || got.Content.RequestBody != reqBody {
		t.Fatalf("utf8 body 未还原:\n got  %q (%s)\n want %q", got.Content.RequestBody, got.Content.RequestEncoding, reqBody)
	}
	// 二进制路径：base64 编码 → 解码还原
	if got.Content.ResponseEncoding != "base64" {
		t.Fatalf("非 UTF-8 body 应为 base64, got %q", got.Content.ResponseEncoding)
	}
	dec, err := base64.StdEncoding.DecodeString(got.Content.ResponseBody)
	if err != nil || !bytes.Equal(dec, respBody) {
		t.Fatalf("base64 body 未还原: err=%v got=%d bytes want=%d bytes", err, len(dec), len(respBody))
	}
	// 口径 4：HTML 不转义
	if strings.Contains(raw, `\u003c`) || !strings.Contains(raw, "<with>&html</with>") {
		t.Fatalf("HTML 被转义或丢失（应 SetEscapeHTML(false)）：\n%s", raw)
	}
}

// TestRedact_TableDriven 是验收 3 + 口径 3：五类密钥特征原值不出现于输出、
// 占位可读；普通文本（task/goal、两段 eyJ、小写 akia）不误伤。
func TestRedact_TableDriven(t *testing.T) {
	cases := []struct {
		name   string
		kind   string
		secret string
	}{
		{"anthropic-key", "anthropic-key", "sk-ant-api03-1234567890abcdefghijklmn"},
		{"bearer-token", "bearer-token", "Bearer xY3token_.-abc/def=="},
		{"rsa-private-key", "private-key", "-----BEGIN RSA PRIVATE KEY-----\nMIIEoWWWWfake\nabc123\n-----END RSA PRIVATE KEY-----"},
		{"ec-private-key", "private-key", "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEfake\n-----END EC PRIVATE KEY-----"},
		{"jwt", "jwt", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.sflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV"},
		{"aws-akia", "aws-access-key", "AKIAIOSFODNN7EXAMPLE"},
		{"aws-asia-temp", "aws-access-key", "ASIAXYZABCDEF123456"},
	}
	t.Run("命中替换", func(t *testing.T) {
		for _, tc := range cases {
			in := []byte("prefix|" + tc.secret + "|suffix")
			out := string(Redact(in))
			if strings.Contains(out, tc.secret) {
				t.Errorf("%s: 密钥原值残留: %s", tc.name, out)
			}
			if !strings.Contains(out, "[REDACTED:"+tc.kind+"]") {
				t.Errorf("%s: 缺占位 [REDACTED:%s]: %s", tc.name, tc.kind, out)
			}
			if !strings.HasPrefix(out, "prefix|") || !strings.HasSuffix(out, "|suffix") {
				t.Errorf("%s: 前后文被破坏: %s", tc.name, out)
			}
		}
	})
	t.Run("误伤反例", func(t *testing.T) {
		in := "task 与 goal 没有 sk 密钥；eyJabc.def 两段不是 JWT；akia123 小写；" +
			"AKIA1 短位数不够；Bearer 行没有 token"
		if out := string(Redact([]byte(in))); out != in {
			t.Fatalf("普通文本被误伤:\n got  %q\n want %q", out, in)
		}
	})
	t.Run("一body多密钥", func(t *testing.T) {
		in := []byte("k=" + cases[0].secret + " and " + cases[5].secret)
		out := string(Redact(in))
		for _, tc := range []string{cases[0].secret, cases[5].secret} {
			if strings.Contains(out, tc) {
				t.Fatalf("多密钥替换不完整: %s", out)
			}
		}
	})
}

// TestRecord_RotatesByUTCDate 是验收 4 + 口径 3（时间戳与滚动共用注入时钟）：
// UTC 日期切换即关旧开新，两行各归各自日期文件。
func TestRecord_RotatesByUTCDate(t *testing.T) {
	dir := t.TempDir()
	clk := &fakeClock{t: time.Date(2026, 12, 13, 23, 59, 58, 0, time.UTC)}
	rec, err := New(Config{Dir: dir, Content: false, Now: clk.Now})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec.Record(RequestRecord{Method: "POST"}) // 12-13
	clk.advance(5 * time.Second)              // 跨过 UTC 午夜
	rec.Record(RequestRecord{Method: "POST"}) // 12-14
	if err := rec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	files := readAllFiles(t, dir)
	if len(files) != 2 {
		t.Fatalf("跨天应产生 2 个文件, got %v", fileNames(files))
	}
	d1, ok1 := files["record-20261213.jsonl"]
	d2, ok2 := files["record-20261214.jsonl"]
	if !ok1 || !ok2 {
		t.Fatalf("文件名不是 record-YYYYMMDD.jsonl: %v", fileNames(files))
	}
	if n := strings.Count(d1, "\n"); n != 1 {
		t.Fatalf("12-13 文件应有 1 行, got %d", n)
	}
	if n := strings.Count(d2, "\n"); n != 1 {
		t.Fatalf("12-14 文件应有 1 行, got %d", n)
	}
	if !strings.Contains(d1, `"time":"2026-12-13T23:59:58`) {
		t.Fatalf("12-13 行的时间戳不对: %s", d1)
	}
	if !strings.Contains(d2, `"time":"2026-12-14T00:00:03`) {
		t.Fatalf("12-14 行的时间戳不对: %s", d2)
	}
}

// TestRecord_DropCountOnWriteFailure 是验收 5：底层写失败 → 该行丢弃并计数、
// 无 panic；下一次 Record 自愈重开（O_APPEND 续写，已落行不丢）。
func TestRecord_DropCountOnWriteFailure(t *testing.T) {
	dir := t.TempDir()
	rec, err := New(Config{Dir: dir, Content: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec.Record(RequestRecord{Method: "POST"}) // 第 1 行正常落盘
	if rec.Dropped() != 0 {
		t.Fatalf("初始 dropped = %d, want 0", rec.Dropped())
	}

	// 白盒：只关底层文件、不清引用——制造「写已关闭文件」的失败
	f := rec.file
	if f == nil {
		t.Fatal("New 后 file 为空")
	}
	if err := f.Close(); err != nil {
		t.Fatalf("预置写失败: %v", err)
	}
	rec.Record(RequestRecord{Method: "POST"}) // 失败：丢弃 + 计数
	if got := rec.Dropped(); got != 1 {
		t.Fatalf("写失败后 dropped = %d, want 1", got)
	}
	rec.Record(RequestRecord{Method: "POST"}) // 自愈：重开文件继续写
	if got := rec.Dropped(); got != 1 {
		t.Fatalf("自愈后 dropped 应仍为 1, got %d", got)
	}
	if err := rec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if n := strings.Count(singleFile(t, dir), "\n"); n != 2 {
		t.Fatalf("自愈续写后应有 2 行（第 1 行 + 第 3 行）, got %d", n)
	}
}

// TestRecord_ContentTruncatedAtLimit 是口径 2：content 超过 DefaultContentLimit
// 截断并标记 truncated——防无上限缓冲。
func TestRecord_ContentTruncatedAtLimit(t *testing.T) {
	dir := t.TempDir()
	rec, err := New(Config{Dir: dir, Content: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	big := bytes.Repeat([]byte("a"), DefaultContentLimit+1) // 超 1 字节
	rec.Record(RequestRecord{
		Status: 200,
		Content: &ContentRecord{
			RequestBody:  big,
			ResponseBody: []byte("small"),
		},
	})
	if err := rec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw := singleFile(t, dir)
	var got struct {
		Content struct {
			RequestBody      string `json:"request_body"`
			Truncated        bool   `json:"truncated"`
			ResponseBody     string `json:"response_body"`
			ResponseEncoding string `json:"response_encoding"`
		} `json:"content"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("读回 JSONL: %v", err)
	}
	if !got.Content.Truncated {
		t.Fatal("超限必须标记 truncated")
	}
	if got.Content.RequestBody != strings.Repeat("a", DefaultContentLimit) {
		t.Fatalf("截断后长度 = %d, want %d", len(got.Content.RequestBody), DefaultContentLimit)
	}
}

// TestNew_EmptyDirIsNoop 与 TestNew_BadDirReturnsError：空目录 = 不落盘空实现；
// 目录不可用 = 显式报错（调用方在启动期就该知道，而不是静默丢数据）。
func TestNew_EmptyDirIsNoop(t *testing.T) {
	rec, err := New(Config{Dir: ""})
	if err != nil || rec == nil {
		t.Fatalf("空目录应返回非 nil 空实现, err=%v", err)
	}
	rec.Record(RequestRecord{Method: "POST", Content: &ContentRecord{RequestBody: []byte("x")}})
	if err := rec.Close(); err != nil {
		t.Fatalf("空实现 Close: %v", err)
	}
	if rec.Dropped() != 0 {
		t.Fatalf("空实现 dropped = %d, want 0", rec.Dropped())
	}
}

func TestNew_BadDirReturnsError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "occupied")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatalf("预置: %v", err)
	}
	if _, err := New(Config{Dir: p}); err == nil {
		t.Fatal("目录路径不可用（父级是文件）应返回错误")
	}
}
