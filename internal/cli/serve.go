package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/wzxsdf/seakeep/internal/gateway/circuit"
	"github.com/wzxsdf/seakeep/internal/gateway/core"
	"github.com/wzxsdf/seakeep/internal/gateway/ratelimit"
	"github.com/wzxsdf/seakeep/internal/gateway/retry"
	"github.com/wzxsdf/seakeep/internal/gateway/route"
	"github.com/wzxsdf/seakeep/internal/hub/otlp"
	"github.com/wzxsdf/seakeep/internal/hub/store"
	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/record"
	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// serve 的默认值（T1.7b 计划口径，人已拍板）：
// 默认只听本机 8787（不可协商项 5）、上游默认官方 API（上游地址只来自配置）、
// 录制默认关（不可协商项 4）。关闭宽限期取「远短于一个流式请求」的量级——
// 在途流越多等待越久，完整「等在途流 + 上限」语义归 T2.x。
const (
	defaultServeListen   = "127.0.0.1:8787"
	defaultServeUpstream = "https://api.anthropic.com"
	defaultOTLPListen    = "127.0.0.1:4318" // 01 §配置示例同值
	serveShutdownGrace   = 10 * time.Second

	// maxOTLPBodyBytes 是 OTLP 请求体上限（与代理请求体上限同量级；超限 413）。
	maxOTLPBodyBytes = int64(32 << 20)
)

// ServeOptions 是 serve 的装配参数（flag → opts → assembleServe → runServe）。
// 全部有默认值：零值即「默认只听本机 8787、上游官方 API、不录制」。
type ServeOptions struct {
	Listen        string    // 默认 defaultServeListen；只允许回环
	Upstream      string    // 默认 defaultServeUpstream；上游地址只来自配置
	Upstreams     []string  // T3.5b：--upstream 重复出现即池化路由（≥2 启用；按出现序主→备）
	RecordDir     string    // 空 = 不录制
	RecordContent bool      // 默认 false（默认不存内容；开启后内容仍经录制器脱敏）
	DataDir       string    // 空 = 不落库（默认）；设置后事件经总线入 SQLite（T2.2）
	LogLevel      string    // 默认 "info"；非法值装配期显式失败
	LogOut        io.Writer // 日志输出；nil 取 os.Stderr（测试注入 buffer / io.Discard）

	// T3.2b 口径 6：重试装配。零值取默认（DefaultMaxAttempts / DefaultTotalBudget），
	// 非法值装配期显式失败；base/cap 按 01 §6.4 定死 500ms/32s 不暴露 flag。
	RetryAttempts int
	RetryBudget   time.Duration

	// T3.3a 口径 5/6：四段超时（零值取 01 §6.3 默认）与客户端看门狗（C11 校验基准；
	// 默认 300s——Claude Code 字节级/事件级看门狗实测值，flag 只服务其它客户端）。
	// T3.3b 口径 4：保活补发间隔（零值取默认 100s）。
	TTFTTimeout       time.Duration
	StreamIdleTimeout time.Duration
	MaxDuration       time.Duration
	ClientWatchdog    time.Duration
	KeepaliveGap      time.Duration

	// T3.6b 口径 6：准入与限流（默认全 0 = 不启用 = 现状零改动；排队超时取
	// ratelimit.Defaults() 的 10s，不进 flag——配置治理 #32 一并考虑）。
	MaxInflight        int
	PerSessionInflight int
	RPM                int
	TPM                int

	// T3.7b 口径 6：跨层重试治理，默认启用；--retry-govern=false 一键回退（单
	// flag；参数本体不进 flag——Defaults() 即生产值，随配置治理 #32）。
	RetryGovern bool

	// T4.1b：OTLP 接收监听地址（01 §配置示例同值 127.0.0.1:4318）；空串显式
	// 关闭；非回环装配期拒绝（AGENTS 不可协商项 5）。
	OTLPListen string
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

// parseUpstreams 把 --upstream 的重复值解析为 URL 列表（保序；非法项由调用方
// 决定语义——assembleServe 只按数量判断，非法 URL 在拨号时如实报错）。
func parseUpstreams(raw []string) []*url.URL {
	out := make([]*url.URL, 0, len(raw))
	for _, r := range raw {
		if u, err := url.Parse(r); err == nil && u.Host != "" {
			out = append(out, u)
		}
	}
	return out
}

// parseLogLevel 解析 --log-level（slog 级别名）；空取 info。
func parseLogLevel(s string) (slog.Level, error) {
	if s == "" {
		return slog.LevelInfo, nil
	}
	var l slog.Level
	if err := l.UnmarshalText([]byte(s)); err != nil {
		return 0, fmt.Errorf("serve: --log-level %q 不是合法级别（debug/info/warn/error）: %w", s, err)
	}
	return l, nil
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

// multiCloser 依次关闭资源（录制文件 → 总线）：总线 Close 会排空队列，
// 必须在录制器之后关（录制不走总线，但顺序表达依赖方向：先落盘后停遥测）。
type multiCloser []io.Closer

func (mc multiCloser) Close() error {
	var firstErr error
	for _, c := range mc {
		if err := c.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// serveLogHandler 返回总线订阅者：每请求一行 slog JSON（02 §T2.1「slog JSON 日志，
// 请求 ID 贯穿」）。上游失败（Err 非空或 5xx）升为 Warn——错误在日志里一眼可见。
func serveLogHandler(lg *slog.Logger) telemetry.Handler {
	return func(e telemetry.Event) {
		if e.Kind != telemetry.KindRequestDone {
			return
		}
		attrs := []any{
			"req_id", e.ReqID,
			"method", e.Method,
			"path", e.Path,
			"status", e.Status,
			"stream", e.Stream,
			"model", e.Model,
			"duration_ms", e.DurationMS,
			"ttft_ms", float64(e.FirstByte) / float64(time.Millisecond),
			"resp_bytes", e.RespBytes,
			"events", e.Events,
			"truncated", e.Truncated,
		}
		if e.RawQuery != "" {
			attrs = append(attrs, "query", e.RawQuery)
		}
		if e.Err != "" {
			attrs = append(attrs, "err", e.Err)
		}
		if len(e.Routes) > 0 {
			attrs = append(attrs, "routes", strings.Join(e.Routes, ",")) // T3.7b 口径 7
		}
		if e.Err != "" || e.Status >= 500 {
			lg.Warn("request_done", attrs...)
			return
		}
		lg.Info("request_done", attrs...)
	}
}

// assembleServe 装配 serve 的 HTTP 处理链：遥测（总线 + 指标 + 日志，T2.1 起常开）、
// Proxy（+ 请求级 hook）与录制器。listen 在装配期即校验回环——非法地址启动期显式
// 失败，而不是绑定时才发现。extraHandlers 追加总线订阅者（测试注入慢消费者用；
// 生产路径不传）。返回 mux（/metrics 本地 + / 转发）与资源回收函数。
// otlpSpanStatus 把 attempt 结果映射 OTLP Status 词表（口径 4：2xx=ok；其余含
// 未触上游的 0 一律 error）。
func otlpSpanStatus(httpStatus int) string {
	if httpStatus >= 200 && httpStatus < 300 {
		return "ok"
	}
	return "error"
}

func assembleServe(opts ServeOptions, extraHandlers ...telemetry.Handler) (http.Handler, io.Closer, error) {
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
	// T3.5b（口径 1/6）：--upstream 重复出现 ≥2 个即启用池化路由；circuit 参数不进
	// flag（Defaults 即生产值），装配期 Validate（结构占位——未来 flag 接入同点）。
	poolURLs := parseUpstreams(opts.Upstreams)
	if len(poolURLs) == 1 {
		// 单值等价于 --upstream（首个为主）
		u = poolURLs[0]
	}

	// T3.2b / T3.3a：配置解析与校验全部前置——任何装配失败都不得留下未关闭的资源
	//（Bus/Store 尚未创建；goleak 门实证过这条纪律）。
	retryAttempts := opts.RetryAttempts
	if retryAttempts <= 0 {
		retryAttempts = retry.DefaultMaxAttempts
	}
	retryBudget := opts.RetryBudget
	if retryBudget <= 0 {
		retryBudget = retry.DefaultTotalBudget
	}
	if _, err := newRetryController(retryAttempts, retryBudget, serveClock{}); err != nil {
		return nil, nil, fmt.Errorf("serve: 重试配置非法: %w", err)
	}
	// C11（口径 5）：网关空闲阈值必须短于客户端看门狗——否则客户端先断开、
	// 网关的超时与重试白做。
	timeouts := core.Timeouts{
		TTFT:         opts.TTFTTimeout,
		StreamIdle:   opts.StreamIdleTimeout,
		MaxDuration:  opts.MaxDuration,
		KeepaliveGap: opts.KeepaliveGap,
	}
	watchdog := opts.ClientWatchdog
	if watchdog <= 0 {
		watchdog = defaultClientWatchdog
	}
	if err := timeouts.Validate(watchdog); err != nil {
		return nil, nil, fmt.Errorf("serve: %w", err)
	}
	level, err := parseLogLevel(opts.LogLevel)
	if err != nil {
		return nil, nil, err
	}
	logOut := opts.LogOut
	if logOut == nil {
		logOut = os.Stderr
	}
	lg := slog.New(slog.NewJSONHandler(logOut, &slog.HandlerOptions{Level: level}))

	// 存储（T2.2）：默认关；--data-dir 开启后成为总线的订阅者（可容忍丢弃的
	// 消费者）。创建必须先于总线——订阅者先就绪，总线才能把投递给它。
	var dataStore *store.Store
	if opts.DataDir != "" {
		// --data-dir 是用户意图：目录不存在就建出来（record-dir 同款，装配层职责）。
		if err := os.MkdirAll(opts.DataDir, 0o755); err != nil {
			return nil, nil, fmt.Errorf("serve: 创建数据目录 %s: %w", opts.DataDir, err)
		}
		var err error
		dataStore, err = store.New(store.Config{Dir: opts.DataDir})
		if err != nil {
			return nil, nil, fmt.Errorf("serve: 打开数据目录 %s: %w", opts.DataDir, err)
		}
	}

	// 遥测装配（T2.1/T2.2）：无论录制与否常开。双路口径见 recordAdapter.done——
	// 录制同步直取（T1.7 不丢行契约），指标/日志/存储经总线（可丢弃不阻塞）。
	metrics := telemetry.NewMetrics()
	handlers := []telemetry.Handler{metrics.Handle, serveLogHandler(lg)}
	if dataStore != nil {
		handlers = append(handlers, dataStore.Handle)
	}
	handlers = append(handlers, extraHandlers...)
	bus := telemetry.NewBus(telemetry.DefaultBusCapacity, handlers...)
	bus.SetDropCounter(metrics.DroppedCounter())

	proxy := core.NewProxy(u)

	// T4.2：attempt Span → 总线（KindOtlpSpan 复用 T4.1b 管道落 otlp_spans；
	// service_name 区分网关侧与 Agent 自报侧，对账按键 trace_id 归 T4.4）。
	// 全元数据零内容；经有界总线——遥测绝不影响请求（ADR-0010）。
	proxy.SpanSink = func(sp core.AttemptSpan) {
		bus.Publish(telemetry.Event{
			Kind: telemetry.KindOtlpSpan,
			Time: time.Now(),
			OtlpSpan: &telemetry.OtlpSpanRecord{
				Ts:           sp.Start.UnixNano(),
				StartTs:      sp.Start.UnixNano(),
				EndTs:        sp.End.UnixNano(),
				TraceID:      sp.TraceID,
				SpanID:       sp.SpanID,
				ParentSpanID: sp.ParentSpanID,
				Name:         "seakeep.attempt",
				Kind:         "client",
				Status:       otlpSpanStatus(sp.HTTPStatus),
				Attrs: []telemetry.OtlpAttr{
					{Key: "upstream", Value: sp.Upstream},
					{Key: "attempt", Value: strconv.Itoa(sp.Attempt)},
					{Key: "reason", Value: sp.Reason},
					{Key: "http.status", Value: strconv.Itoa(sp.HTTPStatus)},
					{Key: "ttft.ms", Value: strconv.FormatInt(sp.TTFTMS, 10)},
					{Key: "class", Value: sp.Class},
				},
				ServiceName: "seakeep-gateway",
			},
		})
	}

	// T3.5b：装配层预建注册表并接遥测（每个粒度实例一次 WireTelemetry——
	// gauge/counter 同步更新 + KindCircuit 事件进总线）。
	if len(poolURLs) >= 2 {
		if err := route.Defaults().Validate(); err != nil {
			_ = bus.Close()
			if dataStore != nil {
				_ = dataStore.Close()
			}
			return nil, nil, fmt.Errorf("serve: %w", err)
		}
		reg := route.NewRegistry(poolURLs, route.Defaults(), nil)
		reg.Wire = func(b *circuit.Breaker, up *url.URL, model string) {
			circuit.WireTelemetry(b, up.Host, model, metrics, bus)
		}
		proxy.Upstreams = poolURLs
		proxy.Circuit = route.Defaults()
		proxy.Pool = reg
	}

	// T3.6b：准入与限流装配（口径 6）。默认全 0 = 组件全 nil = 现状零改动；
	// 非法值装配期显式失败（负值 / per-session > max-inflight——ratelimit.Validate）。
	// 会话键复用 T2.4a 三级回退（同一条链一个事实源）；拒绝观测接 counter+事件。
	if opts.MaxInflight != 0 || opts.PerSessionInflight != 0 || opts.RPM != 0 || opts.TPM != 0 {
		rlCfg := ratelimit.Config{
			MaxInflight:        opts.MaxInflight,
			PerSessionInflight: opts.PerSessionInflight,
			QueueTimeout:       ratelimit.Defaults().QueueTimeout,
			RPM:                opts.RPM,
			TPM:                opts.TPM,
		}
		if err := rlCfg.Validate(); err != nil {
			_ = bus.Close()
			if dataStore != nil {
				_ = dataStore.Close()
			}
			return nil, nil, fmt.Errorf("serve: %w", err)
		}
		proxy.Admitter = ratelimit.NewLimiter(rlCfg, nil)
		if opts.RPM > 0 {
			proxy.RPMLimiter = ratelimit.NewRPMLimiter(opts.RPM, nil)
		}
		if opts.TPM > 0 {
			proxy.TPMLedger = ratelimit.NewTPMLedger(opts.TPM, nil)
		}
		proxy.SessionKeyFunc = func(h http.Header, meta anthropic.RequestMeta) string {
			id, _ := resolveSessionFrom(h, meta)
			return id
		}
		proxy.OnRateLimited = func(kind, upstream string) {
			metrics.RateLimitRejected().Inc()
			bus.Publish(telemetry.Event{
				Kind:          telemetry.KindRateLimit,
				Time:          time.Now(),
				Upstream:      upstream,
				RateLimitKind: kind,
			})
		}
	}

	// T3.7b：跨层重试治理装配（口径 6：默认启用，--retry-govern=false 一键回退）。
	// 识别面（Tracker）+ 执行面（Storm 放行闸）+ 预算注入（RetryFactoryFor——同一
	// 配置只换总尝试数）+ 观测：识别走 counter+事件（OnClientRetry）、风暴转移走
	// gauge+事件（OnTransition 同步更新不经总线——总线会丢弃，指标必须准，
	// circuit.WireTelemetry 同款纪律）。会话键三级回退复用 SessionKeyFunc 一条链。
	if opts.RetryGovern {
		proxy.Tracker = retry.NewTracker(retry.TrackerConfig{}, nil)
		// 会话键独立于限流装配（识别的「同一会话」判据）——限流未启用时也要有。
		if proxy.SessionKeyFunc == nil {
			proxy.SessionKeyFunc = func(h http.Header, meta anthropic.RequestMeta) string {
				id, _ := resolveSessionFrom(h, meta)
				return id
			}
		}
		storm, err := ratelimit.NewStorm(ratelimit.DefaultStormConfig(), nil)
		if err != nil {
			_ = bus.Close()
			if dataStore != nil {
				_ = dataStore.Close()
			}
			return nil, nil, fmt.Errorf("serve: %w", err)
		}
		storm.OnTransition = func(up string, active bool) {
			if active {
				metrics.StormActive().Inc()
			} else {
				metrics.StormActive().Dec()
			}
			bus.Publish(telemetry.Event{
				Kind:        telemetry.KindStorm,
				Time:        time.Now(),
				Upstream:    up,
				StormActive: active,
			})
		}
		proxy.Storm = storm
		proxy.RetryBaseAttempts = retryAttempts
		proxy.RetryFactoryFor = func(maxAttempts int) core.RetryController {
			rc, err := newRetryController(maxAttempts, retryBudget, serveClock{})
			if err != nil {
				return nil // 同配置只换 attempts，装配期已校验（不可达）
			}
			return rc
		}
		proxy.OnClientRetry = func(sessionKey, fingerprint string, count int, lastFailed string) {
			metrics.ClientRetryDetected().Inc()
			bus.Publish(telemetry.Event{
				Kind:             telemetry.KindClientRetry,
				Time:             time.Now(),
				Fingerprint:      fingerprint,
				SessionID:        capKey(sessionKey),
				ClientRetryCount: count,
				Upstream:         capKey(lastFailed),
			})
		}
	}

	proxy.Timeouts = timeouts
	proxy.RetryFactory = func() core.RetryController {
		rc, err := newRetryController(retryAttempts, retryBudget, serveClock{})
		if err != nil {
			return nil // 装配期已校验，同配置不可达
		}
		return rc
	}
	var rec *record.Recorder
	var closers multiCloser
	if opts.RecordDir != "" {
		// --record-dir 是用户意图：目录不存在就建出来（含多级）。record.New 保持
		// T1.7 的「目录必须可用否则显式报错」语义不放宽——创建动作属于装配层
		// 把用户输入变成可用配置的职责（T1.8 runbook 首跑实测缺陷）。
		if err := os.MkdirAll(opts.RecordDir, 0o755); err != nil {
			_ = bus.Close()
			if dataStore != nil {
				_ = dataStore.Close()
			}
			return nil, nil, fmt.Errorf("serve: 创建录制目录 %s: %w", opts.RecordDir, err)
		}
		var err error
		rec, err = record.New(record.Config{Dir: opts.RecordDir, Content: opts.RecordContent})
		if err != nil {
			_ = bus.Close()
			if dataStore != nil {
				_ = dataStore.Close()
			}
			return nil, nil, fmt.Errorf("serve: 打开录制目录 %s: %w", opts.RecordDir, err)
		}
		closers = append(closers, rec)
	}
	adapter := &recordAdapter{rec: rec, content: opts.RecordContent, bus: bus}
	proxy.OnRequestDone = adapter.done
	// 响应体捕获只在 content 模式开启：content:off 时录制器不需要正文，
	// 不为元数据付捕获的内存与拷贝成本（record.Config.Content 同口径）。
	proxy.CaptureResponse = opts.RecordContent
	// closer 顺序 rec → bus → store 有讲究：bus 先关（排空投递给 store 队列），
	// store 后关（排空自己的队列落盘）——反了会在关停时丢尾批。
	closers = append(closers, bus)
	if dataStore != nil {
		closers = append(closers, dataStore)
	}

	mux := http.NewServeMux()
	mux.Handle("/metrics", metrics.Handler()) // 网关本地应答，不透传上游（验收 2）
	mux.Handle("/", proxy)

	// T4.1b：OTLP 接收端（默认 127.0.0.1:4318；空串关闭）。独立 handler——绝不挂
	// 主 mux（/v1/* 路径空间属于透传代理，OTLP 路径挂上去会被转发给上游）。启用时
	// 经总线消费（解码 → KindOtlpLog/Metric/Span → store v4 三表）。
	var otlpH http.Handler
	if opts.OTLPListen != "" {
		if !isLoopbackListen(opts.OTLPListen) {
			_ = bus.Close()
			if dataStore != nil {
				_ = dataStore.Close()
			}
			return nil, nil, fmt.Errorf("serve: otlp-listen %s 不是回环地址——OTLP 接收默认只听本机（AGENTS 不可协商项 5）", opts.OTLPListen)
		}
		otlpH = otlpMux(otlp.NewBusConsumer(bus))
	}
	return serveHandlers{proxy: mux, otlp: otlpH}, closers, nil
}

// serveHandlers 是装配产物：主 handler（mux）+ 可选的 OTLP 接收 handler（type
// assertion 取用——assembleServe 签名零变化）。ServeHTTP 只代理主面。
type serveHandlers struct {
	proxy http.Handler
	otlp  http.Handler // nil = OTLP 未启用
}

func (h serveHandlers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.proxy.ServeHTTP(w, r)
}

// OTLPHandler 返回 OTLP 接收 handler（nil = 未启用；runServe 据此起第二 server）。
func (h serveHandlers) OTLPHandler() http.Handler { return h.otlp }

// otlpMux 构造 OTLP 三端点（POST /v1/logs|metrics|traces）：解码错误面按 a 段
// 分层映射——ErrInvalid→400、ErrUnsupportedContentType→415、其余 500（bus 恒不
// 失败，500 是防御分支）；body 限长 32 MiB（超限 413）。
func otlpMux(c otlp.Consumer) http.Handler {
	mux := http.NewServeMux()
	handle := func(signal string, consume func(ctx context.Context, body []byte, ct string) error) {
		mux.HandleFunc(signal, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			body, err := io.ReadAll(io.LimitReader(r.Body, maxOTLPBodyBytes+1))
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if int64(len(body)) > maxOTLPBodyBytes {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			if err := consume(r.Context(), body, r.Header.Get("Content-Type")); err != nil {
				switch {
				case errors.Is(err, otlp.ErrUnsupportedContentType):
					w.WriteHeader(http.StatusUnsupportedMediaType)
				case errors.Is(err, otlp.ErrInvalid):
					w.WriteHeader(http.StatusBadRequest)
				default:
					w.WriteHeader(http.StatusInternalServerError)
				}
				return
			}
			w.WriteHeader(http.StatusOK)
		})
	}
	handle("/v1/logs", func(ctx context.Context, body []byte, ct string) error {
		req, err := otlp.DecodeLogs(body, ct)
		if err != nil {
			return err
		}
		return c.ConsumeLogs(ctx, req)
	})
	handle("/v1/metrics", func(ctx context.Context, body []byte, ct string) error {
		req, err := otlp.DecodeMetrics(body, ct)
		if err != nil {
			return err
		}
		return c.ConsumeMetrics(ctx, req)
	})
	handle("/v1/traces", func(ctx context.Context, body []byte, ct string) error {
		req, err := otlp.DecodeTraces(body, ct)
		if err != nil {
			return err
		}
		return c.ConsumeTraces(ctx, req)
	})
	return mux
}

// recordAdapter 是请求级 hook 的装配适配：同步录制 + 异步遥测（双路口径）。
//   - 录制（rec 非 nil 时）**同步直取**：T1.7 契约「不丢行」——总线必须元数据有界，
//     正文进不了总线，录制要正文只能在此同步拿（写失败仍丢弃计数自愈）；
//   - 遥测经**总线**发布（永不阻塞、满则丢弃计 bus_dropped_total）：指标与日志是
//     可容忍丢弃的旁路（AGENTS 不可协商项 3），正文不进 Event（内存上界 + 默认
//     不存内容防线，telemetry.Event 注释同口径）。
//
// 头只按白名单抽取（C12 全集 + prompt-id）——鉴权头在结构上进不了 RequestRecord
// 与 Event，密钥不落地（不可协商项 6）由映射面保证。
type recordAdapter struct {
	rec     *record.Recorder // nil = 不录制（Record 对 nil 安全）
	content bool
	bus     *telemetry.Bus
	seq     atomic.Uint64 // 进程内请求序号：日志与存储的关联键（上游 request-id 另入 Event.UpstreamRequestID）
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

// done 是 Proxy.OnRequestDone 的适配：每请求恰一次。先发总线（廉价异步），再同步
// 录制（可能落盘）。时间盖戳用 time.Now——与 core hookState 同源（testutil 迁移挂账 T3.1）。
func (a *recordAdapter) done(info core.RequestInfo) {
	reqID := a.seq.Add(1)
	sessionID, sessionSource := resolveSession(info)
	// 分层身份哈希（T2.5a）：从请求体快照旁路计算，失败/畸形→零值，遥测不碰请求
	//（封顶在协议层 MaxLayerFacts，装配层只搬运）。
	facts, _ := anthropic.ParseLayerFacts(info.RequestBody)
	a.bus.Publish(telemetry.Event{
		Kind:            telemetry.KindRequestDone,
		Time:            time.Now(),
		ReqID:           reqID,
		Method:          info.Method,
		Path:            info.Path,
		RawQuery:        info.RawQuery,
		Model:           info.Meta.Model,
		Stream:          info.Meta.Stream,
		Status:          info.Status,
		ReqBytes:        int64(len(info.RequestBody)),
		RespBytes:       info.RespBytes,
		RespContentType: info.RespContentType,
		EstInputTokens:  info.Meta.EstInputTokens,
		Events:          info.Events,
		ParseErrs:       info.ParseErrs,
		Truncated:       info.Truncated,
		DurationMS:      info.DurationMS,
		FirstByte:       info.FirstByte,
		Attempts:        info.Attempts,
		RetryWaitMS:     info.RetryWaitMS,
		Err:             errSummary(info.Err),
		// §8.2 关联键 + 响应元事实（T2.4a）：头与上游给的值一律当不可信输入——
		// 装配层封顶后才进事件（见 capKey / capToolUses）。Header 在读请求失败的
		// 路径（413/400）为 nil，http.Header.Get 对 nil 安全。
		UpstreamRequestID:  capKey(info.UpstreamRequestID),
		ClientRequestID:    capKey(info.Header.Get("X-Client-Request-Id")),
		SessionID:          capKey(sessionID),
		SessionSource:      sessionSource,
		AgentID:            capKey(info.Header.Get("X-Claude-Code-Agent-Id")),
		ParentAgentID:      capKey(info.Header.Get("X-Claude-Code-Parent-Agent-Id")),
		PromptID:           capKey(info.Header.Get("X-Claude-Code-Prompt-Id")),
		RequestClass:       capKey(info.Header.Get("X-Claude-Code-Request-Class")),
		Traceparent:        capKey(info.Header.Get("Traceparent")),
		InputTokens:        info.Usage.InputTokens,
		OutputTokens:       info.Usage.OutputTokens,
		CacheReadTokens:    info.Usage.CacheReadTokens,
		CacheWrite5mTokens: info.Usage.CacheWrite5m,
		CacheWrite1hTokens: info.Usage.CacheWrite1h,
		ToolUses:           capToolUses(info.ToolUses),
		ToolResultIDs:      capToolResultIDs(info.Meta.Messages.ToolResultIDs),
		SystemHashes:       facts.System.Hashes,
		SystemTotal:        facts.System.Total,
		ToolsHashes:        facts.Tools.Hashes,
		ToolsTotal:         facts.Tools.Total,
		MessageHashes:      facts.Messages.Hashes,
		MessageTotal:       facts.Messages.Total,
		Routes:             attemptRouteStrings(info.Routes), // T3.7b 口径 7：进事件与日志字段，不进库列
	})
	if a.rec == nil {
		return
	}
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

// errSummary 把网关侧错误压成日志/事件用的字符串摘要（网关自身生成的消息，
// 不含密钥——writeGatewayError 的消息面即边界）。
func errSummary(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// attemptRouteStrings 把逐 attempt 路由压成 "host:reason" 字符串列表（T3.7b 口径 7）：
// 事件与日志字段承载（高基数不进标签；store 不消费——不进库列）。nil 安全。
func attemptRouteStrings(rs []core.AttemptRoute) []string {
	if len(rs) == 0 {
		return nil
	}
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Upstream+":"+r.Reason)
	}
	return out
}

// 装配层封顶（T2.4a）：键 256 字节、工具引用列表各 256 项。头与上游响应都是不可信
// 输入（AGENTS 安全节）——超长键与海量工具块不得无界地进事件、总线与库。真实流量
// 远达不到；超出部分静默丢弃、不计数（任务包已知风险：需要时再加「截断」计数）。
const (
	maxKeyBytes = 256
	maxToolRefs = 256
)

// capKey 把键截到 maxKeyBytes 字节（按 UTF-8 边界收尾：截断点落在多字节序列中间
// 时去掉残片）。
func capKey(s string) string {
	if len(s) <= maxKeyBytes {
		return s
	}
	return strings.ToValidUTF8(s[:maxKeyBytes], "")
}

// capToolUses 把 tool_use 身份列表截到 maxToolRefs 项（每项的 id / name 再按键封顶）。
func capToolUses(us []anthropic.ToolUseRef) []telemetry.ToolUse {
	if len(us) == 0 {
		return nil
	}
	out := make([]telemetry.ToolUse, 0, min(len(us), maxToolRefs))
	for _, u := range us[:min(len(us), maxToolRefs)] {
		out = append(out, telemetry.ToolUse{
			Index: u.Index, ToolUseID: capKey(u.ToolUseID), ToolName: capKey(u.ToolName),
		})
	}
	return out
}

// capToolResultIDs 把 tool_result 引用列表截到 maxToolRefs 项，每个引用按键封顶
// （它们不落库，只用于回链匹配——但会经总线，内存必须有界）。
func capToolResultIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(ids), maxToolRefs))
	for _, id := range ids[:min(len(ids), maxToolRefs)] {
		out = append(out, capKey(id))
	}
	return out
}

// resolveSession 是会话键的三级回退（T2.4a 拍板 ③）：入站请求头 → 请求体
// metadata.session_id → metadata.user_id 的 `_session_<uuid>` 段。返回键与来源
// 标注——M4 对账时要能分辨哪些会话键来自推断；都取不到时两者皆空（不猜）。
// 录制 JSONL 的 session_id 仍只认请求头（record 包零改动）——两个数据面的口径
// 暂不一致，任务包非目标，M4 前统一。
func resolveSession(info core.RequestInfo) (id, source string) {
	return resolveSessionFrom(info.Header, info.Meta)
}

// resolveSessionFrom 是三级回退的纯函数形态（T3.6b：dispatch 前的每会话分桶同用
// 此链——一条回退链一个事实源）。
func resolveSessionFrom(header http.Header, meta anthropic.RequestMeta) (id, source string) {
	if v := header.Get("X-Claude-Code-Session-Id"); v != "" {
		return v, telemetry.SessionSourceHeader
	}
	if meta.SessionID != "" {
		return meta.SessionID, telemetry.SessionSourceMetadataSessionID
	}
	if v := anthropic.SessionIDFromUserID(meta.UserID); v != "" {
		return v, telemetry.SessionSourceMetadataUserID
	}
	return "", ""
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
	cmd.Flags().StringArrayVar(&opts.Upstreams, "upstream", []string{defaultServeUpstream}, "上游 API 基址（可重复；≥2 个启用主备路由，按出现序优先；单值即现状语义；凭据由客户端自带）")
	cmd.Flags().StringVar(&opts.RecordDir, "record-dir", "", "录制 JSONL 目录（缺省不录制）")
	cmd.Flags().BoolVar(&opts.RecordContent, "record-content", false, "录制请求/响应内容（默认不存内容；内容仍经脱敏）")
	cmd.Flags().StringVar(&opts.LogLevel, "log-level", "info", "日志级别（debug/info/warn/error；JSON 到 stderr）")
	cmd.Flags().StringVar(&opts.DataDir, "data-dir", "", "SQLite 数据目录（缺省不落库；元数据入库，正文永不入）")
	cmd.Flags().IntVar(&opts.RetryAttempts, "retry-attempts", 0, "窗口内重试的总尝试数上限（0 = 默认 4；T3.2b）")
	cmd.Flags().DurationVar(&opts.RetryBudget, "retry-budget", 0, "重试总时长预算（0 = 默认 120s；T3.2b）")
	cmd.Flags().DurationVar(&opts.TTFTTimeout, "ttft-timeout", 0, "上游首事件超时（0 = 默认 120s；T3.3a）")
	cmd.Flags().DurationVar(&opts.StreamIdleTimeout, "stream-idle-timeout", 0, "流内两事件最大间隔（0 = 默认 150s；T3.3a）")
	cmd.Flags().DurationVar(&opts.MaxDuration, "max-duration", 0, "单 attempt 总时长兜底（0 = 默认 30m；T3.3a）")
	cmd.Flags().DurationVar(&opts.ClientWatchdog, "client-watchdog", 0, "客户端看门狗（C11 校验基准，0 = 默认 300s）")
	cmd.Flags().DurationVar(&opts.KeepaliveGap, "keepalive-gap", 0, "保活补发 ping 间隔（0 = 默认 100s；T3.3b）")
	cmd.Flags().IntVar(&opts.MaxInflight, "max-inflight", 0, "全局并发上限（0 = 不启用；排队超时 10s 返回 429；T3.6b）")
	cmd.Flags().IntVar(&opts.PerSessionInflight, "per-session-inflight", 0, "每会话并发上限（0 = 不启用；防单 Agent 饿死其它 Agent；T3.6b）")
	cmd.Flags().IntVar(&opts.RPM, "rpm", 0, "每上游×密钥每分钟请求数（0 = 不启用；令牌桶；T3.6b）")
	cmd.Flags().IntVar(&opts.TPM, "tpm", 0, "每上游每分钟 token 预算（0 = 不启用；预扣-结算冲正；T3.6b）")
	cmd.Flags().BoolVar(&opts.RetryGovern, "retry-govern", true, "跨层重试治理（客户端重试识别→attempt 预算衰减 + 优先换上游 + 429 风暴抑制排队放行；--retry-govern=false 一键回退；T3.7b）")
	cmd.Flags().StringVar(&opts.OTLPListen, "otlp-listen", defaultOTLPListen, "OTLP 接收监听地址（默认 127.0.0.1:4318；置空关闭；只允许回环；T4.1b）")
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

	// T4.1b：OTLP 接收第二 server（未启用即无此 server——零改动形态）。与主面
	// 同生命周期：同启同停（Shutdown 宽限共享）。
	var otlpSrv *http.Server
	if op, ok := handler.(interface{ OTLPHandler() http.Handler }); ok {
		if oh := op.OTLPHandler(); oh != nil {
			oln, lerr := net.Listen("tcp", opts.OTLPListen)
			if lerr != nil {
				return fmt.Errorf("serve: 监听 OTLP %s: %w", opts.OTLPListen, lerr)
			}
			otlpSrv = &http.Server{Handler: oh, ReadHeaderTimeout: 10 * time.Second}
			go func() { _ = otlpSrv.Serve(oln) }()
			defer func() { _ = otlpSrv.Close() }()
		}
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	_, _ = fmt.Fprintf(out, "seakeep serve listening on %s -> %s (record-dir=%q content=%v data-dir=%q)\n",
		opts.listen(), opts.upstream(), opts.RecordDir, opts.RecordContent, opts.DataDir)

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
