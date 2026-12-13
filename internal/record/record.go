package record

import (
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultContentLimit 是 content: on 时单个 body 的截断上限：32 MiB，
// 与请求体读入上限（gateway/core）、mock 请求体上限同口径——防无上限缓冲。
const DefaultContentLimit = 32 << 20

// Config 是录制器配置。
type Config struct {
	// Dir 是 JSONL 文件目录；空表示不落盘（Record 变为空操作，不报错）。
	Dir string
	// Content 决定是否记录请求/响应内容（AGENTS 不可协商项 4：默认不存内容）。
	// 即便为 true，内容也必经 Redact 脱敏（ADR-0005：脱敏只作用于记录副本）。
	Content bool
	// Now 返回当前时刻；nil 取 time.Now。时间戳与按日滚动共用（测试注入固定时钟）。
	Now func() time.Time
}

// Recorder 把每个请求写成一行 JSONL（格式契约见包注释）。
type Recorder struct {
	mu      sync.Mutex
	cfg     Config
	file    *os.File
	enc     *json.Encoder
	day     string // 当前 file 对应的 UTC 日期（YYYYMMDD）
	dropped atomic.Int64
}

// New 打开当日录制文件；Dir 为空时返回不落盘的空实现（非 nil，调用方无需判空）。
func New(cfg Config) (*Recorder, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Recorder{cfg: cfg}, nil
}

// RequestRecord 是一行 = 一次请求收尾的全部元数据（字段来源见包注释表格）。
// Content 仅在配置 content: on 且调用方填入时落盘；content: off 时录制器
// 无条件剥离（默认不存内容，防调用方误填）。
type RequestRecord struct {
	Time            string // UTC RFC3339Nano；录制器盖戳，调用方无需填
	Method          string `json:"method,omitempty"`
	Path            string `json:"path,omitempty"`
	Query           string `json:"query,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	AgentID         string `json:"agent_id,omitempty"`
	ParentAgentID   string `json:"parent_agent_id,omitempty"`
	ClientRequestID string `json:"client_request_id,omitempty"`
	Traceparent     string `json:"traceparent,omitempty"`
	PromptID        string `json:"prompt_id,omitempty"`
	RequestClass    string `json:"request_class,omitempty"`
	Model           string `json:"model,omitempty"`
	Stream          bool   `json:"stream,omitempty"`
	MaxTokens       int64  `json:"max_tokens,omitempty"`
	EstInputTokens  int    `json:"est_input_tokens,omitempty"`
	RequestBytes    int64  `json:"request_bytes,omitempty"`
	Status          int    `json:"status,omitempty"`
	RespContentType string `json:"resp_content_type,omitempty"`
	RespBytes       int64  `json:"resp_bytes,omitempty"`
	Events          int    `json:"events,omitempty"`
	ParseErrs       int    `json:"parse_errs,omitempty"`
	Truncated       bool   `json:"truncated,omitempty"`
	DurationMS      int64  `json:"duration_ms,omitempty"`
	Content         *ContentRecord
}

// ContentRecord 是调用方填入的原始内容字节；落盘时由录制器截断（DefaultContentLimit）、
// 编码（utf8 | base64）并脱敏（Redact）。
type ContentRecord struct {
	RequestBody  []byte
	ResponseBody []byte
}

// Record 落一行（红阶段桩：不实现）。
func (r *Recorder) Record(rec RequestRecord) {}

// Dropped 返回因写失败而丢弃的行数。
func (r *Recorder) Dropped() int64 { return r.dropped.Load() }

// Close 关闭当前文件；空实现安全。
func (r *Recorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file != nil {
		err := r.file.Close()
		r.file, r.enc = nil, nil
		return err
	}
	return nil
}
