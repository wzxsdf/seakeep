package mock

import "net/http"

// Server 是装配好的 mock 上游：路由 + 生成器 + 录制器。
type Server struct{}

// New 校验脚本并装配 Server（录制文件按脚本配置打开）。
func New(script *Script) (*Server, error) {
	return &Server{}, nil // stub：红
}

// Handler 返回可被 httptest 或真实监听使用的 http.Handler。
func (s *Server) Handler() http.Handler {
	return nil // stub：红
}

// Close 关闭录制文件等资源。
func (s *Server) Close() error {
	return nil // stub：红
}
