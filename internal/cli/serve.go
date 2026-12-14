package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wzxsdf/seakeep/internal/gateway/core"
	"github.com/wzxsdf/seakeep/internal/record"
)

// serve 的默认值（T1.7b 计划口径，人已拍板）：
// 默认只听本机 8787（不可协商项 5）、上游默认官方 API（上游地址只来自配置）、
// 录制默认关（不可协商项 4）。关闭宽限期取「远短于一个流式请求」的量级——
// 在途流越多等待越久，完整「等在途流 + 上限」语义归 T2.x。
const (
	defaultServeListen   = "127.0.0.1:8787"
	defaultServeUpstream = "https://api.anthropic.com"
	serveShutdownGrace   = 10 * time.Second
)

// ServeOptions 是 serve 的装配参数（flag → opts → assembleServe → runServe）。
// 全部有默认值：零值即「默认只听本机 8787、上游官方 API、不录制」。
type ServeOptions struct {
	Listen        string // 默认 defaultServeListen；只允许回环
	Upstream      string // 默认 defaultServeUpstream；上游地址只来自配置
	RecordDir     string // 空 = 不录制
	RecordContent bool   // 默认 false（默认不存内容；开启后内容仍经录制器脱敏）
}

func (o ServeOptions) listen() string {
	if o.Listen == "" {
		return defaultServeListen
	}
	return o.Listen
}

func (o ServeOptions) upstream() string {
	if o.Upstream == "" {
		return defaultServeUpstream
	}
	return o.Upstream
}

// isLoopbackListen 判断监听地址是否回环。host 为字面 "localhost" 或回环 IP 才放行；
// 域名一律拒绝且不做 DNS 解析（装配期同步校验 + 单元测试不联网）。
func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// nopCloser 是「不录制」装配形态的资源回收函数。
type nopCloser struct{}

func (nopCloser) Close() error { return nil }

// assembleServe 装配 serve 的 HTTP 处理链：Proxy（+ 请求级 hook）与录制器。
// listen 在装配期即校验回环——非法地址启动期显式失败，而不是绑定时才发现。
// 返回 handler 与资源回收函数（关闭录制文件）。
func assembleServe(opts ServeOptions) (http.Handler, io.Closer, error) {
	if !isLoopbackListen(opts.listen()) {
		return nil, nil, fmt.Errorf("serve: listen %s 不是回环地址——serve 默认只听本机（AGENTS 不可协商项 5），对外暴露请经反向代理", opts.listen())
	}
	u, err := url.Parse(opts.upstream())
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, nil, fmt.Errorf("serve: upstream %q 不是合法 URL: %v", opts.upstream(), err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, nil, fmt.Errorf("serve: upstream %q 只支持 http/https", opts.upstream())
	}
	proxy := core.NewProxy(u)
	var closer io.Closer = nopCloser{}
	if opts.RecordDir != "" {
		// --record-dir 是用户意图：目录不存在就建出来（含多级）。record.New 保持
		// T1.7 的「目录必须可用否则显式报错」语义不放宽——创建动作属于装配层
		// 把用户输入变成可用配置的职责（T1.8 runbook 首跑实测缺陷）。
		if err := os.MkdirAll(opts.RecordDir, 0o755); err != nil {
			return nil, nil, fmt.Errorf("serve: 创建录制目录 %s: %w", opts.RecordDir, err)
		}
		rec, err := record.New(record.Config{Dir: opts.RecordDir, Content: opts.RecordContent})
		if err != nil {
			return nil, nil, fmt.Errorf("serve: 打开录制目录 %s: %w", opts.RecordDir, err)
		}
		proxy.OnRequestDone = (&recordAdapter{rec: rec, content: opts.RecordContent}).done
		// 响应体捕获只在 content 模式开启：content:off 时录制器不需要正文，
		// 不为元数据付捕获的内存与拷贝成本（record.Config.Content 同口径）。
		proxy.CaptureResponse = opts.RecordContent
		closer = rec
	}
	return proxy, closer, nil
}

// recordAdapter 把 core.RequestInfo 映射进 record.RequestRecord（格式契约见
// internal/record/doc.go）。头只按白名单抽取（C12 全集 + prompt-id）——鉴权头
// 在结构上进不了 RequestRecord，密钥不落地（不可协商项 6）由映射面保证。
type recordAdapter struct {
	rec     *record.Recorder
	content bool
}

var serveHeaderWhitelist = map[string]func(string, *record.RequestRecord){
	"X-Claude-Code-Session-Id":      func(v string, rr *record.RequestRecord) { rr.SessionID = v },
	"X-Claude-Code-Agent-Id":        func(v string, rr *record.RequestRecord) { rr.AgentID = v },
	"X-Claude-Code-Parent-Agent-Id": func(v string, rr *record.RequestRecord) { rr.ParentAgentID = v },
	"X-Claude-Code-Prompt-Id":       func(v string, rr *record.RequestRecord) { rr.PromptID = v },
	"X-Claude-Code-Request-Class":   func(v string, rr *record.RequestRecord) { rr.RequestClass = v },
	"X-Client-Request-Id":           func(v string, rr *record.RequestRecord) { rr.ClientRequestID = v },
	"Traceparent":                   func(v string, rr *record.RequestRecord) { rr.Traceparent = v },
}

// done 是 Proxy.OnRequestDone 的录制适配。T1.8 的取证依赖此处的字段映射——
// 新增头/字段时同步本函数与 doc.go 的字段表。
func (a *recordAdapter) done(info core.RequestInfo) {
	rr := record.RequestRecord{
		Method:          info.Method,
		Path:            info.Path,
		Query:           info.RawQuery,
		Model:           info.Meta.Model,
		Stream:          info.Meta.Stream,
		MaxTokens:       info.Meta.MaxTokens,
		EstInputTokens:  info.Meta.EstInputTokens,
		RequestBytes:    int64(len(info.RequestBody)),
		Status:          info.Status,
		RespContentType: info.RespContentType,
		RespBytes:       info.RespBytes,
		Events:          info.Events,
		ParseErrs:       info.ParseErrs,
		Truncated:       info.Truncated,
		DurationMS:      info.DurationMS,
	}
	for key, set := range serveHeaderWhitelist {
		if v := info.Header.Get(key); v != "" {
			set(v, &rr)
		}
	}
	if a.content && (info.RequestBody != nil || info.ResponseBody != nil) {
		// 内容仍经录制器统一截断（≤32 MiB）与脱敏（五类密钥特征）后才落盘。
		rr.Content = &record.ContentRecord{RequestBody: info.RequestBody, ResponseBody: info.ResponseBody}
	}
	a.rec.Record(rr)
}

// newServeCmd 构造 serve 子命令：网关主入口（遥测中枢随 T2.x 接入同一命令）。
func newServeCmd() *cobra.Command {
	var opts ServeOptions
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "启动网关（默认 127.0.0.1:8787；ANTHROPIC_BASE_URL 指向它即可透传）",
		RunE: func(c *cobra.Command, _ []string) error {
			return runServe(c.Context(), c.OutOrStdout(), opts)
		},
	}
	cmd.Flags().StringVar(&opts.Listen, "listen", defaultServeListen, "监听地址（只允许回环）")
	cmd.Flags().StringVar(&opts.Upstream, "upstream", defaultServeUpstream, "上游 API 基址（只来自配置；凭据由客户端自带）")
	cmd.Flags().StringVar(&opts.RecordDir, "record-dir", "", "录制 JSONL 目录（缺省不录制）")
	cmd.Flags().BoolVar(&opts.RecordContent, "record-content", false, "录制请求/响应内容（默认不存内容；内容仍经脱敏）")
	return cmd
}

// runServe 装配、监听并优雅关闭：Ctrl-C → Shutdown（宽限 serveShutdownGrace）
// → closer（关闭录制文件）。仅生产路径使用；测试走 assembleServe + httptest，
// 不依赖信号（AGENTS：跨平台、测试不碰信号）。
func runServe(ctx context.Context, out io.Writer, opts ServeOptions) error {
	handler, closer, err := assembleServe(opts)
	if err != nil {
		return err
	}
	defer func() { _ = closer.Close() }()

	ln, err := net.Listen("tcp", opts.listen())
	if err != nil {
		return fmt.Errorf("serve: 监听 %s: %w", opts.listen(), err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	_, _ = fmt.Fprintf(out, "seakeep serve listening on %s -> %s (record-dir=%q content=%v)\n",
		opts.listen(), opts.upstream(), opts.RecordDir, opts.RecordContent)

	select {
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), serveShutdownGrace)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	select {
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve: 关闭期间: %w", err)
		}
	case <-time.After(serveShutdownGrace):
		// Shutdown 到点强制返回，Serve 尚未退出——如实收尾（在途请求由 http.Server 对策兜底）
	}
	return nil
}
