package mock

import (
	"encoding/json"
	"io"
	"net/http"
	"sync"
)

// maxRequestBody 与网关请求侧同上限（设计 §6.1），防畸形客户端撑爆内存。
const maxRequestBody = 32 << 20

// Server 是装配好的 mock 上游：路由 + 生成器 + 录制器。
//
// 并发：Handler 是标准 http.Handler，net/http 并发请求不可避免；mu 把生成器
// 消费段强制串行——mock 的语义是「确定性顺序回放」，到达顺序决定 rng 消耗顺序，
// 并发只影响节奏不影响每条响应的字节正确性（审计 major-1：T1.3 事后审计，
// -race 探针实测共享 rng/seq 冲突，见 TestHandler_ConcurrentRequestsNoRace）。
type Server struct {
	gen    *Generator
	rec    *Recorder
	script *Script
	mu     sync.Mutex // 串行化 respond；慢客户端会拖住后续请求，这是顺序回放语义的一部分
}

// New 校验脚本（幂等）并装配 Server；录制文件按脚本配置打开。
func New(script *Script) (*Server, error) {
	if err := script.validate(); err != nil {
		return nil, err
	}
	rec, err := NewRecorder(script.Record.Out)
	if err != nil {
		return nil, err
	}
	return &Server{gen: NewGenerator(script), rec: rec, script: script}, nil
}

// Handler 返回可被 httptest 或真实监听使用的 http.Handler。
func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serveHTTP) }

// Close 关闭录制文件；重复调用安全。
func (s *Server) Close() error {
	if s.rec != nil {
		return s.rec.Close()
	}
	return nil
}

// serveHTTP 只认 POST /v1/messages 与 /v1/messages/count_tokens；其余一律
// Anthropic 形状的 404。请求先录制后应答，录制失败不影响响应。
func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	body := readBody(w, r)
	if body == nil {
		return
	}
	if r.Method != http.MethodPost {
		s.writeErrorShape(w, http.StatusNotFound, "not_found_error", "只有 POST /v1/messages 与 /v1/messages/count_tokens")
		return
	}
	s.rec.Record(r, body)
	resp := s.match(r.URL.Path, modelOf(body))
	s.mu.Lock() // 生成器消费段串行化：并发请求按到达顺序依次消费 rng/seq
	defer s.mu.Unlock()
	s.respond(w, r, resp, body)
}

func readBody(w http.ResponseWriter, r *http.Request) []byte {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
	if err != nil {
		writePlainError(w, http.StatusBadRequest, "invalid_request_error", "读取请求体失败")
		return nil
	}
	if len(body) > maxRequestBody {
		writePlainError(w, http.StatusRequestEntityTooLarge, "request_too_large", "请求体超过 32 MiB 上限")
		return nil
	}
	return body
}

// match 按路径与请求体 model 匹配路由；两者都空视为通配。
func (s *Server) match(path, model string) *Respond {
	for i := range s.script.Routes {
		m := s.script.Routes[i].Match
		if (m.Path == "" || m.Path == path) && (m.Model == "" || m.Model == model) {
			return &s.script.Routes[i].Respond
		}
	}
	if s.script.Default != nil {
		return s.script.Default
	}
	return &Respond{
		Kind: "error", Status: http.StatusNotFound,
		Error: &ErrorBody{Type: "not_found_error", Message: "没有匹配的路由"},
	}
}

func modelOf(body []byte) string {
	var v struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &v) // 非法 body 按 model 为空匹配
	return v.Model
}

func (s *Server) respond(w http.ResponseWriter, r *http.Request, resp *Respond, body []byte) {
	for k, v := range resp.Headers {
		w.Header().Set(k, v)
	}
	switch resp.Kind {
	case "error":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.Status)
		_, _ = w.Write(s.gen.ErrorBodyBytes(resp))
	case "count_tokens":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(s.gen.CountTokensJSON(body, resp))
	case "message":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(s.gen.MessageJSON(resp, modelOf(body)))
	case "stream":
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if err := s.gen.WriteStream(flushWriter{w}, resp, modelOf(body)); err != nil {
			// 头已发出，只能截断流——这正是 chaos「流中截断」要模拟的形态的意外版本。
			return
		}
	}
}

// flushWriter 每帧刷一次，让客户端逐事件收到（TTFT 测量的前提）。
type flushWriter struct{ w http.ResponseWriter }

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}

// writeErrorShape / writePlainError 供路由前失败（方法、体积）使用，
// 保持 Anthropic 错误形状。
func (s *Server) writeErrorShape(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	shape, _ := json.Marshal(errorWire{
		Type: "error", Error: errorInner{Type: typ, Message: msg},
	})
	_, _ = w.Write(shape)
}

func writePlainError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	shape, _ := json.Marshal(errorWire{Type: "error", Error: errorInner{Type: typ, Message: msg}})
	_, _ = w.Write(shape)
}
