package mock

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// safeHeaders 是允许写入录制文件的请求头白名单（键 → JSON 键名）。
// 用白名单而非黑名单：x-api-key / authorization / cookie 等天然不可能混进来
// （密钥不落地，AGENTS.md 安全项）。traceparent 无敏感内容且 M4 关联要用。
var safeHeaders = map[string]string{
	"Content-Type":        "content_type",
	"User-Agent":          "user_agent",
	"Anthropic-Version":   "anthropic_version",
	"Request-Id":          "request_id",
	"X-Client-Request-Id": "client_request_id",
	"Traceparent":         "traceparent",
}

// Record 是录制文件的一行（格式契约见 recording-format.md，
// `agent --replay` 与 `lab` 都遵守它）。
type Record struct {
	Time         string            `json:"time"`
	Method       string            `json:"method"`
	Path         string            `json:"path"`
	Query        string            `json:"query"`
	Headers      map[string]string `json:"headers"`
	Body         string            `json:"body"`
	BodyEncoding string            `json:"body_encoding"` // utf8 | base64
	BodyBytes    int               `json:"body_bytes"`
}

// Recorder 把请求逐行写成 JSONL。写失败不阻塞响应，只计数（遥测不影响请求，契约 3）。
type Recorder struct {
	mu      sync.Mutex
	enc     *json.Encoder
	file    *os.File
	dropped atomic.Int64
}

// NewRecorder 打开输出文件；path 为空时返回不落盘的空实现（非 nil，调用方无需判空）。
func NewRecorder(path string) (*Recorder, error) {
	if path == "" {
		return &Recorder{}, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	return &Recorder{enc: json.NewEncoder(f), file: f}, nil
}

// Record 记录一次请求。r 为 nil（空实现）时安全。
func (r *Recorder) Record(req *http.Request, body []byte) {
	if r == nil || r.enc == nil {
		return
	}
	headers := make(map[string]string, len(safeHeaders))
	for canon, key := range safeHeaders {
		if v := req.Header.Get(canon); v != "" {
			headers[key] = v
		}
	}
	rec := Record{
		Time:      time.Now().UTC().Format(time.RFC3339Nano),
		Method:    req.Method,
		Path:      req.URL.Path,
		Query:     req.URL.RawQuery,
		Headers:   headers,
		BodyBytes: len(body),
	}
	if utf8.Valid(body) {
		rec.Body, rec.BodyEncoding = string(body), "utf8"
	} else {
		rec.Body, rec.BodyEncoding = base64.StdEncoding.EncodeToString(body), "base64"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.enc.Encode(rec); err != nil {
		r.dropped.Add(1)
	}
}

// Dropped 返回因写失败而丢弃的记录数。
func (r *Recorder) Dropped() int64 {
	if r == nil {
		return 0
	}
	return r.dropped.Load()
}

// Close 关闭输出文件；重复调用安全。Close 之后再到的请求按丢弃计数
// （Dropped = 未落盘的请求数），不静默吞掉。
func (r *Recorder) Close() error {
	if r == nil || r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}
