package record

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// DefaultContentLimit 是 content: on 时单个 body 的截断上限：32 MiB，
// 与请求体读入上限（gateway/core）、mock 请求体上限同口径——防无上限缓冲。
const DefaultContentLimit = 32 << 20

// dayFormat 是按日滚动的文件名日期段（UTC——与行内 time 字段同一时区，口径 3）。
const dayFormat = "20060102"

// Config 是录制器配置。
type Config struct {
	// Dir 是 JSONL 文件目录；空表示不落盘（Record 变为空操作，不报错）。
	Dir string
	// Content 决定是否记录请求/响应内容（AGENTS 不可协商项 4：默认不存内容）。
	// 即便为 true，内容也必经 Redact 脱敏（ADR-0005：脱敏只作用于记录副本）。
	Content bool
	// Now 返回当前时刻；nil 取 time.Now。时间戳与按日滚动共用（测试注入固定时钟）。
	Now func() time.Time
	// ContentLimit 是 content: on 时单个 body 的截断上限；<=0 取 DefaultContentLimit
	//（32 MiB）。测试用小值验证截断语义，不必灌 32 MiB。
	ContentLimit int64
}

// Recorder 把每个请求写成一行 JSONL（格式契约见包注释）。写失败丢弃并计数，
// 绝不阻塞或失败请求（契约 3「遥测不影响请求」）。写路径串行（mu）：JSONL 行序
// 即请求收尾序，录制器自身不并发分发——并发收口由调用方（serve 适配层）保证。
type Recorder struct {
	mu      sync.Mutex
	cfg     Config
	file    *os.File
	enc     *json.Encoder // 当前文件的编码器（SetEscapeHTML(false)，口径 4）
	day     string        // 当前 file 对应的 UTC 日期（YYYYMMDD）
	dropped atomic.Int64
}

// New 打开当日录制文件；Dir 为空时返回不落盘的空实现（非 nil，调用方无需判空）。
// 目录不可用时显式报错——调用方应在启动期发现，而不是静默丢数据。
func New(cfg Config) (*Recorder, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	r := &Recorder{cfg: cfg}
	if cfg.Dir == "" {
		return r, nil
	}
	if err := r.openDayLocked(cfg.Now().UTC().Format(dayFormat)); err != nil {
		return nil, err
	}
	return r, nil
}

// dayFile 是按日滚动的文件路径：record-YYYYMMDD.jsonl。
func dayFile(dir, day string) string {
	return filepath.Join(dir, "record-"+day+".jsonl")
}

// openDayLocked 关旧开新。O_APPEND：同日重启续写，不丢历史（mock 用 O_TRUNC 是
// 「每次运行重新录」的语义，录制器是长期旁路，语义不同）。
func (r *Recorder) openDayLocked(day string) error {
	f, err := os.OpenFile(dayFile(r.cfg.Dir, day), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if r.file != nil {
		_ = r.file.Close()
	}
	r.file = f
	r.day = day
	r.enc = json.NewEncoder(f)
	r.enc.SetEscapeHTML(false) // 口径 4：金样本回放等价（\u003c 解码同 <），可读性优先
	return nil
}

// RequestRecord 是一行 = 一次请求收尾的全部元数据（字段来源见包注释表格）。
// Content 仅在配置 content: on 且调用方填入时落盘；content: off 时录制器
// 无条件剥离（默认不存内容，防调用方误填）。
type RequestRecord struct {
	Time string `json:"time"` // UTC RFC3339Nano；录制器盖戳，调用方无需填
	// Content 是输入形态（原始字节），不直接落盘——线上形状由 line.Content
	//（编码/脱敏后的 contentLine）提供。防泄三层：Record 显式置 nil（content: off）、
	// 这里的 json:"-"、line 的 shadow 字段——**本 tag 是结构上的主防线**（审查 nit-2）：
	// 即便前两层被改坏，输入字节也进不了 JSON，改标签/字段名时勿删。
	Method          string         `json:"method,omitempty"`
	Path            string         `json:"path,omitempty"`
	Query           string         `json:"query,omitempty"`
	SessionID       string         `json:"session_id,omitempty"`
	AgentID         string         `json:"agent_id,omitempty"`
	ParentAgentID   string         `json:"parent_agent_id,omitempty"`
	ClientRequestID string         `json:"client_request_id,omitempty"`
	Traceparent     string         `json:"traceparent,omitempty"`
	PromptID        string         `json:"prompt_id,omitempty"`
	RequestClass    string         `json:"request_class,omitempty"`
	Model           string         `json:"model,omitempty"`
	Stream          bool           `json:"stream,omitempty"`
	MaxTokens       int64          `json:"max_tokens,omitempty"`
	EstInputTokens  int            `json:"est_input_tokens,omitempty"`
	RequestBytes    int64          `json:"request_bytes,omitempty"`
	Status          int            `json:"status,omitempty"`
	RespContentType string         `json:"resp_content_type,omitempty"`
	RespBytes       int64          `json:"resp_bytes,omitempty"`
	Events          int            `json:"events,omitempty"`
	ParseErrs       int            `json:"parse_errs,omitempty"`
	Truncated       bool           `json:"truncated,omitempty"`
	DurationMS      int64          `json:"duration_ms,omitempty"`
	Content         *ContentRecord `json:"-"`
}

// ContentRecord 是调用方填入的原始内容字节；落盘时由录制器截断（DefaultContentLimit）、
// 编码（utf8 | base64）并脱敏（Redact）。
type ContentRecord struct {
	RequestBody  []byte
	ResponseBody []byte
}

// contentLine 是 content 的落盘形状（与 RequestRecord.Content 分离：输入是原始
// 字节，输出是编码后的字符串，见 encodeBody）。
type contentLine struct {
	RequestBody      string `json:"request_body,omitempty"`
	RequestEncoding  string `json:"request_encoding,omitempty"`
	ResponseBody     string `json:"response_body,omitempty"`
	ResponseEncoding string `json:"response_encoding,omitempty"`
	Truncated        bool   `json:"truncated,omitempty"`
}

// line 是整行的落盘形状：内嵌 RequestRecord 的字段 + 编码后的 content
// （shadow 掉输入形态的 *ContentRecord 字段）。
type line struct {
	RequestRecord
	Content *contentLine `json:"content,omitempty"`
}

// Record 落一行。时间戳由录制器按 Config.Now 盖（UTC RFC3339Nano，调用方无需填）；
// content: off 无条件剥离 Content；content: on 先截断后脱敏。任何失败丢弃并计数
// （Dropped），绝不向调用方返回错误——契约 3。编码走 r.enc（SetEscapeHTML(false)）：
// json.Marshal 的包函数会强制 HTML 转义，与口径 4 冲突，故序列化必须在锁内经
// Encoder 直写文件。
func (r *Recorder) Record(rec RequestRecord) {
	if r == nil || r.cfg.Dir == "" {
		return
	}
	now := r.cfg.Now()
	rec.Time = now.UTC().Format(time.RFC3339Nano)
	var cl *contentLine
	if r.cfg.Content && rec.Content != nil {
		limit := r.cfg.ContentLimit
		if limit <= 0 {
			limit = DefaultContentLimit
		}
		cl = &contentLine{}
		var reqTrunc, respTrunc bool
		cl.RequestBody, cl.RequestEncoding, reqTrunc = encodeBody(rec.Content.RequestBody, limit)
		cl.ResponseBody, cl.ResponseEncoding, respTrunc = encodeBody(rec.Content.ResponseBody, limit)
		// 截断按单个 body 判定（口径 2）；判定对象 = **脱敏后**长度（T2.1 挂账兑现，
		// T1.7 复审 nit）：encodeBody 先脱敏后截断，判定必须与实际截断对象一致——
		// 短密钥→长占位符会膨胀（原始未超限但脱敏后切了尾），长凭证→短占位符会收缩
		//（原始超限但一字未切），按原始长度判定两种都错。
		cl.Truncated = reqTrunc || respTrunc
	}
	rec.Content = nil // 输入形态不落盘

	r.mu.Lock()
	defer r.mu.Unlock()
	day := now.UTC().Format(dayFormat)
	if r.file == nil || day != r.day {
		if err := r.openDayLocked(day); err != nil {
			r.dropped.Add(1) // 重开失败：本行丢弃，下次 Record 再试（自愈）
			return
		}
	}
	if err := r.enc.Encode(line{RequestRecord: rec, Content: cl}); err != nil {
		r.dropped.Add(1)
		_ = r.file.Close()
		r.file, r.enc = nil, nil // 下次 Record 自愈重开（TestRecord_DropCountOnWriteFailure）
	}
}

// encodeBody 脱敏（全量 Redact）→ 截断（limit）→ 编码；truncated 按脱敏后长度
// 判定（T2.1 挂账兑现）。顺序不可换（审查 major-1，不可协商项 6）：截断在先会让
// 跨界密钥以残段落盘（残段不足规则长度下限，正则不命中），且 base64 路径会整体
// 跳过脱敏；先脱敏后，截断只会切坏 [REDACTED:…] 占位符，无害。「内存上界」不构成
// 先截断的理由——完整 body 本就驻留在调用方给的 ContentRecord 里
// （TestRecord_RedactBeforeTruncate 钉住顺序）。
func encodeBody(b []byte, limit int64) (s, enc string, truncated bool) {
	b = Redact(b)
	truncated = int64(len(b)) > limit
	if truncated {
		b = b[:limit]
	}
	if utf8.Valid(b) {
		return string(b), "utf8", truncated
	}
	return base64.StdEncoding.EncodeToString(b), "base64", truncated
}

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
