package mock

import (
	"encoding/json"
	"fmt"
	"net"
	"os"

	"gopkg.in/yaml.v3"
)

// 缺省值（见 TestLoadScript_Defaults；显式 seed: 0 与缺省不可区分，故 0 也落到 42）。
const (
	defaultSeed        = 42
	defaultListen      = "127.0.0.1:8081"
	defaultChunks      = 3
	defaultChunkChars  = 8
	thinkingChunkChars = 10
)

// Script 是 mock 上游的 YAML 脚本；字段含义与缺省值见包注释与测试。
type Script struct {
	Seed   int64   `yaml:"seed"`
	Listen string  `yaml:"listen"`
	Routes []Route `yaml:"routes"`
	// Default 是无路由命中时的响应；nil 且无路由命中时按 404 错误体处理。
	Default *Respond     `yaml:"default"`
	Record  RecordConfig `yaml:"record"`
}

// Route 按 Match 命中后以 Respond 应答；空匹配字段视为通配。
type Route struct {
	Match   Match   `yaml:"match"`
	Respond Respond `yaml:"respond"`
}

// Match 按 POST 路径与请求体 model 字段匹配；两者都为空时恒命中。
type Match struct {
	Path  string `yaml:"path"`
	Model string `yaml:"model"`
}

// Respond 描述一次响应的形态；kind ∈ stream | message | error | count_tokens。
type Respond struct {
	Kind        string            `yaml:"kind"`
	Status      int               `yaml:"status"`
	Headers     map[string]string `yaml:"headers"`
	Text        TextConfig        `yaml:"text"`
	Thinking    *ThinkingConfig   `yaml:"thinking"`
	ToolUse     *ToolUseConfig    `yaml:"tool_use"`
	PingEvery   int               `yaml:"ping_every"`
	DelayMS     int               `yaml:"delay_ms"`
	Error       *ErrorBody        `yaml:"error"`
	InputTokens int               `yaml:"input_tokens"`
}

// TextConfig：text_delta 分成 Chunks 片，每片 ChunkChars 个字符。
type TextConfig struct {
	Chunks     int `yaml:"chunks"`
	ChunkChars int `yaml:"chunk_chars"`
}

// ThinkingConfig：thinking_delta 分片数；WithSignature 追加一个 signature_delta
// （故障目录「去掉 signature」所要变异的底料）。每片固定 thinkingChunkChars 字符。
type ThinkingConfig struct {
	Chunks        int  `yaml:"chunks"`
	WithSignature bool `yaml:"with_signature"`
}

// ToolUseConfig：tool_use 块的名称与入参 JSON 文本（LoadScript 校验其合法性）。
type ToolUseConfig struct {
	Name string `yaml:"name"`
	Args string `yaml:"args"`
}

// ErrorBody 是 Anthropic 形状的错误体（docs/facts.md 2026-12-07）。
type ErrorBody struct {
	Type      string `yaml:"type"`
	Message   string `yaml:"message"`
	RequestID string `yaml:"request_id"`
}

// RecordConfig：Out 为 JSONL 录制文件路径（格式见 recording-format.md）；空则不录制。
type RecordConfig struct {
	Out string `yaml:"out"`
}

// LoadScript 读取并校验 YAML 脚本；返回值已完成缺省值填充（幂等，可重复调用）。
func LoadScript(path string) (*Script, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("mock: 读脚本 %s：%w", path, err)
	}
	var s Script
	if err := yaml.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("mock: 解析脚本 %s：%w", path, err)
	}
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("mock: 脚本 %s：%w", path, err)
	}
	return &s, nil
}

// validate 填充缺省值并检查约束。mock 只允许绑定回环地址（AGENTS.md 安全项）。
func (s *Script) validate() error {
	if s.Seed == 0 {
		s.Seed = defaultSeed
	}
	if s.Listen == "" {
		s.Listen = defaultListen
	}
	host, _, err := net.SplitHostPort(s.Listen)
	if err != nil {
		return fmt.Errorf("listen %q 不是 host:port：%w", s.Listen, err)
	}
	if host != "localhost" {
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("listen %q 不是回环地址（mock 只允许 127.0.0.1/::1/localhost）", s.Listen)
		}
	}
	if len(s.Routes) == 0 && s.Default == nil {
		return fmt.Errorf("至少需要一条 routes 或 default")
	}
	for i := range s.Routes {
		if err := s.Routes[i].Respond.validate(); err != nil {
			return fmt.Errorf("routes[%d]：%w", i, err)
		}
	}
	if s.Default != nil {
		if err := s.Default.validate(); err != nil {
			return fmt.Errorf("default：%w", err)
		}
	}
	return nil
}

func (r *Respond) validate() error {
	switch r.Kind {
	case "stream", "message":
		if r.Status != 0 && r.Status != 200 {
			return fmt.Errorf("kind=%s 的 status 只能是 200（错误响应用 kind=error）", r.Kind)
		}
		r.Status = 200
		if r.Text.Chunks == 0 {
			r.Text.Chunks = defaultChunks
		}
		if r.Text.ChunkChars == 0 {
			r.Text.ChunkChars = defaultChunkChars
		}
		if r.Text.Chunks < 0 || r.Text.ChunkChars < 0 || r.PingEvery < 0 || r.DelayMS < 0 {
			return fmt.Errorf("text/ping_every/delay_ms 不能为负")
		}
		if r.Thinking != nil {
			if r.Thinking.Chunks == 0 {
				r.Thinking.Chunks = 2
			}
			if r.Thinking.Chunks < 0 {
				return fmt.Errorf("thinking.chunks 不能为负")
			}
		}
		if r.ToolUse != nil {
			if r.ToolUse.Args == "" {
				r.ToolUse.Args = "{}"
			}
			if !json.Valid([]byte(r.ToolUse.Args)) {
				return fmt.Errorf("tool_use.args %q 不是合法 JSON", r.ToolUse.Args)
			}
		}
	case "error":
		if r.Error == nil {
			return fmt.Errorf("kind=error 必须给出 error 体")
		}
		if r.Status == 0 {
			r.Status = 429
		}
		if r.Status < 400 {
			return fmt.Errorf("kind=error 的 status 应 ≥400，got %d", r.Status)
		}
	case "count_tokens":
		if r.Status != 0 && r.Status != 200 {
			return fmt.Errorf("kind=count_tokens 的 status 只能是 200")
		}
		r.Status = 200
		if r.InputTokens < 0 {
			return fmt.Errorf("input_tokens 不能为负")
		}
	default:
		return fmt.Errorf("未知 kind %q（允许 stream/message/error/count_tokens）", r.Kind)
	}
	return nil
}
