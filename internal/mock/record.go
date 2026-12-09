package mock

import "net/http"

// Recorder 把请求逐行写成 JSONL（格式见 recording-format.md）。
type Recorder struct{}

// NewRecorder 打开输出文件；path 为空时返回不落盘的空实现。
func NewRecorder(path string) (*Recorder, error) {
	return nil, nil // stub：红
}

// Record 记录一次请求；写失败不阻塞响应，只计数。
func (r *Recorder) Record(req *http.Request, body []byte) {}

// Dropped 返回因写失败而丢弃的记录数。
func (r *Recorder) Dropped() int64 { return 0 }

// Close 关闭输出文件。
func (r *Recorder) Close() error { return nil }
