package mock

// Script 是 mock 上游的 YAML 脚本（见 doc.go 与 recording-format.md）。
type Script struct {
	Seed   int64
	Listen string
	Routes []Route
	// Default 是无路由命中时的响应；nil 时按 404 错误体处理。
	Default *Respond
	Record  RecordConfig
}

type Route struct {
	Match   Match
	Respond Respond
}

type Match struct {
	Path  string
	Model string
}

type Respond struct {
	Kind        string
	Status      int
	Headers     map[string]string
	Text        TextConfig
	Thinking    *ThinkingConfig
	ToolUse     *ToolUseConfig
	PingEvery   int
	DelayMS     int
	Error       *ErrorBody
	InputTokens int
}

type TextConfig struct {
	Chunks     int
	ChunkChars int
}

type ThinkingConfig struct {
	Chunks        int
	WithSignature bool
}

type ToolUseConfig struct {
	Name string
	Args string
}

type ErrorBody struct {
	Type      string
	Message   string
	RequestID string
}

type RecordConfig struct {
	Out string
}

// LoadScript 读取并校验 YAML 脚本。
func LoadScript(path string) (*Script, error) {
	return nil, nil // stub：红
}
