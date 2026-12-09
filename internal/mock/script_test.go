package mock

import (
	"os"
	"path/filepath"
	"testing"
)

// writeScript 把 YAML 写进临时文件，返回路径供 LoadScript 读取。
func writeScript(t *testing.T, yamlText string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "script.yaml")
	if err := os.WriteFile(path, []byte(yamlText), 0o644); err != nil {
		t.Fatalf("写临时脚本失败：%v", err)
	}
	return path
}

const validScript = `
seed: 7
listen: 127.0.0.1:8081
routes:
  - match: {model: claude-stream}
    respond:
      kind: stream
      text: {chunks: 3, chunk_chars: 10}
      thinking: {chunks: 2, with_signature: true}
      tool_use: {name: read_file, args: '{"path":"a.txt"}'}
      ping_every: 2
      delay_ms: 0
  - match: {path: /v1/messages/count_tokens}
    respond: {kind: count_tokens, input_tokens: 123}
default:
  kind: message
  text: {chunks: 2, chunk_chars: 6}
record:
  out: ""
`

// TestLoadScript_Valid 合法脚本解析正确，缺省值按文档填充。
func TestLoadScript_Valid(t *testing.T) {
	s, err := LoadScript(writeScript(t, validScript))
	if err != nil {
		t.Fatalf("LoadScript 不应报错：%v", err)
	}
	if s.Seed != 7 || s.Listen != "127.0.0.1:8081" || len(s.Routes) != 2 {
		t.Fatalf("顶层字段解析不符：%+v", s)
	}
	r0 := s.Routes[0]
	if r0.Match.Model != "claude-stream" || r0.Respond.Kind != "stream" ||
		r0.Respond.Text.Chunks != 3 || r0.Respond.Text.ChunkChars != 10 {
		t.Fatalf("路由 0 解析不符：%+v", r0)
	}
	if r0.Respond.Thinking == nil || !r0.Respond.Thinking.WithSignature ||
		r0.Respond.ToolUse == nil || r0.Respond.ToolUse.Name != "read_file" {
		t.Fatalf("思考/工具配置解析不符：%+v %+v", r0.Respond.Thinking, r0.Respond.ToolUse)
	}
	if s.Routes[1].Respond.Kind != "count_tokens" || s.Routes[1].Respond.InputTokens != 123 {
		t.Fatalf("路由 1 解析不符：%+v", s.Routes[1])
	}
	if s.Default == nil || s.Default.Kind != "message" {
		t.Fatalf("default 解析不符：%+v", s.Default)
	}
}

// TestLoadScript_Defaults 缺省字段自动填充：seed/listen/text 分片。
func TestLoadScript_Defaults(t *testing.T) {
	s, err := LoadScript(writeScript(t, "routes:\n  - match: {model: m}\n    respond: {kind: stream}\n"))
	if err != nil {
		t.Fatalf("LoadScript 不应报错：%v", err)
	}
	if s.Seed != 42 || s.Listen != "127.0.0.1:8081" {
		t.Fatalf("缺省 seed/listen 不符：%d %q", s.Seed, s.Listen)
	}
	if s.Routes[0].Respond.Text.Chunks != 3 || s.Routes[0].Respond.Text.ChunkChars != 8 {
		t.Fatalf("缺省 text 分片不符：%+v", s.Routes[0].Respond.Text)
	}
}

// TestLoadScript_RejectsNonLoopback mock 只允许回环地址（AGENTS.md 安全项）。
func TestLoadScript_RejectsNonLoopback(t *testing.T) {
	for _, listen := range []string{"0.0.0.0:8081", "192.168.1.5:80", ":8081"} {
		s := "listen: " + listen + "\nroutes:\n  - match: {model: m}\n    respond: {kind: message}\n"
		if _, err := LoadScript(writeScript(t, s)); err == nil {
			t.Fatalf("listen %q 应被拒绝（非回环）", listen)
		}
	}
	for _, listen := range []string{"127.0.0.1:8081", "localhost:8081", `[::1]:8081`} {
		// [::1] 必须带引号：YAML 会把裸 [ 解析成流式数组。
		s := "listen: \"" + listen + "\"\nroutes:\n  - match: {model: m}\n    respond: {kind: message}\n"
		if _, err := LoadScript(writeScript(t, s)); err != nil {
			t.Fatalf("listen %q 应被接受：%v", listen, err)
		}
	}
}

// TestLoadScript_RejectsBadConfig 非法配置：未知 kind、error 缺体、stream 带非 200、
// tool_use 入参非法 JSON、文件不存在。
func TestLoadScript_RejectsBadConfig(t *testing.T) {
	cases := map[string]string{
		"未知kind":       "routes:\n  - match: {model: m}\n    respond: {kind: bogus}\n",
		"error缺体":      "routes:\n  - match: {model: m}\n    respond: {kind: error, status: 429}\n",
		"stream非200":   "routes:\n  - match: {model: m}\n    respond: {kind: stream, status: 500}\n",
		"工具入参非法JSON":   "routes:\n  - match: {model: m}\n    respond: {kind: stream, tool_use: {name: f, args: '{oops'}}\n",
		"无路由且无default": "listen: 127.0.0.1:8081\n",
	}
	for name, yamlText := range cases {
		if _, err := LoadScript(writeScript(t, yamlText)); err == nil {
			t.Fatalf("%s 应被拒绝", name)
		}
	}
	if _, err := LoadScript(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Fatalf("文件不存在应报错")
	}
}
