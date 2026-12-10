package mock

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRecorder_RedactsAndWrites 敏感头永不落盘；安全头与请求体按格式写入。
func TestRecorder_RedactsAndWrites(t *testing.T) {
	out := filepath.Join(t.TempDir(), "rec.jsonl")
	r, err := NewRecorder(out)
	if err != nil {
		t.Fatalf("NewRecorder：%v", err)
	}
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:8081/v1/messages?beta=true",
		strings.NewReader(`{"model":"m"}`))
	req.Header.Set("X-Api-Key", "sk-ant-secret-123")
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "test-agent")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	r.Record(req, []byte(`{"model":"m"}`))
	if err := r.Close(); err != nil {
		t.Fatalf("Close：%v", err)
	}

	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("录制文件未产生：%v", err)
	}
	lower := strings.ToLower(string(raw))
	for _, banned := range []string{"sk-ant", "authorization", "x-api-key", "bearer"} {
		if strings.Contains(lower, banned) {
			t.Fatalf("录制泄漏 %q：%s", banned, raw)
		}
	}
	if !strings.Contains(string(raw), `"content_type":"application/json"`) ||
		!strings.Contains(string(raw), `"user_agent":"test-agent"`) ||
		!strings.Contains(string(raw), `"anthropic_version":"2023-06-01"`) {
		t.Fatalf("安全头未按格式记录：%s", raw)
	}
	if !strings.Contains(string(raw), `"path":"/v1/messages"`) ||
		!strings.Contains(string(raw), `"query":"beta=true"`) ||
		!strings.Contains(string(raw), `"body":"{\"model\":\"m\"}"`) {
		t.Fatalf("请求内容未按格式记录：%s", raw)
	}
}

// TestRecorder_NoPathIsNoop 不配置录制时为空实现，不产生文件。
func TestRecorder_NoPathIsNoop(t *testing.T) {
	r, err := NewRecorder("")
	if err != nil {
		t.Fatalf("NewRecorder(\"\")：%v", err)
	}
	dir := t.TempDir()
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1/v1/messages", strings.NewReader("{}"))
	r.Record(req, []byte("{}"))
	if err := r.Close(); err != nil {
		t.Fatalf("Close：%v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("空实现不应产生文件：%v %v", entries, err)
	}
}

// TestRecorder_DroppedCounts 写失败后丢弃计数递增，不影响调用方。
func TestRecorder_DroppedCounts(t *testing.T) {
	out := filepath.Join(t.TempDir(), "rec.jsonl")
	r, err := NewRecorder(out)
	if err != nil {
		t.Fatalf("NewRecorder：%v", err)
	}
	if err := r.Close(); err != nil { // 先关文件制造写失败
		t.Fatalf("Close：%v", err)
	}
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1/v1/messages", strings.NewReader("{}"))
	r.Record(req, []byte("{}"))
	r.Record(req, []byte("{}"))
	if got := r.Dropped(); got != 2 {
		t.Fatalf("Dropped=%d，want 2", got)
	}
}
