package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wzxsdf/seakeep/internal/gateway/ratelimit"
	"github.com/wzxsdf/seakeep/internal/gateway/retry"
	"github.com/wzxsdf/seakeep/internal/gateway/route"
	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/sse"
	"github.com/wzxsdf/seakeep/internal/testutil"
)

// Proxy 是单上游的代理核心（T1.4 只有单次 attempt；attempt 循环与重试在 T3.x）。
type Proxy struct {
	Upstream *url.URL
	Client   *http.Client
	Limit    int64

	// T1.5 起的可观测与可调参数（nil/零值安全）。
	OnStreamEvent  func(sse.Event)  // 每个解析出的完整 SSE 事件回调（遥测 tap 接驳点）
	OnPumpDone     func(PumpResult) // 流式泵收尾回调（截断/错误信息在此）
	WriteTimeout   time.Duration    // 泵向客户端单次写的超时；<=0 取 DefaultWriteTimeout
	NonStreamLimit int64            // 非流式响应缓冲上限；<=0 取 DefaultNonStreamLimit

	// T1.7b 起的请求级 hook（serve 录制适配层的接驳点；core 不 import record）。
	OnRequestDone        func(RequestInfo) // 每请求收尾恰好一次；与 CaptureResponse 搭配
	CaptureResponse      bool              // true 时捕获响应体进 RequestInfo.ResponseBody（content 模式才开，省内存）
	CaptureResponseLimit int64             // 捕获上限；<=0 取 DefaultNonStreamLimit

	// T3.2a 起的安全重试窗口（ADR-0004）：RetryFactory 每请求调用一次取得决策器
	//（retry.Policy 是单请求对象，并发请求各持各的）；nil = 现状单次 attempt 语义
	//（契约测试黑盒直打的路径零改动）。PreambleLimit 是前导缓冲上限，<=0 取默认。
	RetryFactory  func() RetryController
	PreambleLimit int64

	// T3.3a：四段超时（零值取默认，Timeouts.fill）与时间注入面（nil = wallClock）。
	Timeouts Timeouts
	Clock    testutil.Clock

	// T3.5b：上游池（口径 1）。Upstreams nil/单值 = 现状单上游语义（无熔断、契约
	// 路径零改动）；≥2 启用路由（按序主→备）。Circuit 是池化熔断参数（装配期经
	// route 校验；口径 6：参数不进 flag）。Pool 是装配层预建的注册表（serve 接好
	// WireTelemetry 后注入；nil 时 core 按 Upstreams 惰性自建——库内/测试形态）。
	Upstreams []*url.URL
	Circuit   route.Config
	Pool      *route.Registry

	// T3.6b：准入与限流（口径 1/4/5/6）。全 nil = 现状零改动（默认配置不加准入）。
	// Admitter 双层并发信号量（attempt 循环之前、请求级恰一次 acquire）；RPMLimiter/
	// TPMLedger 按上游桶（attempt 头部 Pick 之后、circuit.Allow 之前扣，请求级一次）；
	// Estimator 供 TPM 预扣（nil 取启发式）；SessionKeyFunc 供每会话层分桶（nil 时
	// 全部落 "" 单桶）；OnRateLimited 是拒绝观测回调（serve 接 counter+事件）。
	Admitter       *ratelimit.Limiter
	RPMLimiter     *ratelimit.RPMLimiter
	TPMLedger      *ratelimit.TPMLedger
	Estimator      ratelimit.Estimator
	SessionKeyFunc func(http.Header, anthropic.RequestMeta) string
	OnRateLimited  func(kind, upstream string)

	// T3.7b：跨层重试治理（01 §6.4，口径 4/6）。Tracker/Storm 双 nil = 现状零改动
	//（--retry-govern=false 回退形态）。Tracker 识别客户端重试（同会话同指纹窗口内
	// 重复到达）：每请求恰一次 Arrive（dispatch 入口）/Depart（收尾，failedUpstream
	// = 最近失败上游）。识别命中（RetryCount ≥ 1）且装配了 RetryFactoryFor 时，本
	// 请求总尝试数 = max(1, 基准 − count)（RetryBaseAttempts 为基准，0 取
	// retry.DefaultMaxAttempts），且池化时 Pick 跳过 lastFailedUpstream（优先换上游，
	// 不改退避语义）；未识别走既有 RetryFactory 不变。Storm 在 attempt 头部过放行
	// 闸、响应出口喂 429 观察窗。OnClientRetry 是识别观测回调（serve 接 counter+事件）。
	Tracker           *retry.Tracker
	Storm             *ratelimit.Storm
	RetryFactoryFor   func(maxAttempts int) RetryController
	RetryBaseAttempts int
	OnClientRetry     func(sessionKey, fingerprint string, count int, lastFailed string)

	// T4.2：attempt Span 下行接驳点（口径 1 方案 B——core 手写最小 span，遥测转换
	// 在装配层）。nil = 现状零改动；非 nil 时到达 Pick 之后的每个 attempt 恰一回调
	//（口径 4：限流拒/熔断拒等未触上游的 attempt 也成 span）。
	SpanSink func(AttemptSpan)

	poolOnce sync.Once
	pool     *route.Registry
}

func (p *Proxy) clockOrWall() testutil.Clock {
	if p.Clock == nil {
		return wallClock{}
	}
	return p.Clock
}

// poolOrNil 返回池化注册表：装配层预建（Pool）优先；否则按 Upstreams 惰性自建
// （≤1 上游 = nil，单上游语义零改动——含熔断跳过，T3.5 口径 1）。
func (p *Proxy) poolOrNil() *route.Registry {
	if p.Pool != nil {
		return p.Pool
	}
	if len(p.Upstreams) < 2 {
		return nil
	}
	p.poolOnce.Do(func() {
		p.pool = route.NewRegistry(p.Upstreams, p.Circuit, p.clockOrWall())
	})
	return p.pool
}

// recordAttempt 把一次 attempt 的结果类喂给对应粒度的熔断器（口径 2：只有
// Transient/Capacity 计失败；nil 池 = 单上游语义，零操作）。
func (p *Proxy) recordAttempt(pool *route.Registry, up *url.URL, model string, class anthropic.Class) {
	if pool == nil {
		return
	}
	pool.Breaker(up, model).Record(class)
}

// DefaultPreambleLimit 是前导缓冲上限默认值：1 MiB。合法前导（message_start、ping）
// 远小于此；超限即病态上游——中止而非膨胀内存（AGENTS：无上限缓冲禁止）。
const DefaultPreambleLimit = 1 << 20

// RetryController 是窗口内失败后的决策与等待（T3.1 retry.Policy 的行为面 + 等待）。
// core 不构造它：决策与等待的具体实现由装配层注入，等待被取消（客户端断开等）
// 返回 false，attempt 循环随即如实失败。
type RetryController interface {
	Decide(f retry.Facts) retry.Decision
	Wait(ctx context.Context, d time.Duration) bool
}

func (p *Proxy) preambleLimit() int64 {
	if p.PreambleLimit <= 0 {
		return DefaultPreambleLimit
	}
	return p.PreambleLimit
}

// RequestInfo 是一次请求收尾的摘要快照（T1.7b）。core 不 import record：这里只给
// 核心已知事实的开放集合，映射到 record.RequestRecord 在 cli 适配层完成。
// Header 是请求头快照引用（含鉴权头）——消费方只允许按白名单抽取字段，
// 整体序列化即违反「密钥不落地」（AGENTS 不可协商项 6）。
type RequestInfo struct {
	Method            string
	Path              string
	RawQuery          string
	Header            http.Header // ReadRequest 时的 Clone 快照
	Meta              anthropic.RequestMeta
	MetaErr           error
	RequestBody       []byte // 请求体快照引用（零拷贝）；超限拒绝路径为 nil
	Status            int    // 上游状态码；0 = 未到达上游（网关自身错误）
	RespContentType   string
	RespBytes         int64
	ResponseBody      []byte // 捕获的响应体（CaptureResponse=true 时；上限内）
	RespBodyTruncated bool   // 响应捕获达到上限被截断
	Events            int    // 流式 PumpResult 元数据；非流式为 0
	ParseErrs         int
	Truncated         bool
	DurationMS        int64
	FirstByte         time.Duration // 首个上游响应体字节的时延；0 = 无响应体字节（上游未达、纯头响应——Read 返回 n>0 至少跨越一次系统调用，真实到达不可能为 0）
	Err               error         // 上游不可达/读上游失败/流式写客户端失败（经 PumpResult.Err）/请求体超限；非流式写客户端失败不进（头已发出，客户端视角为断流）；正常收尾为 nil

	// 响应元事实（T2.4a）：上游 request-id、真实 usage（流式跨事件合并）、tool_use 身份。
	// 只在 hook 路径采集，全部在「字节已交付客户端」之后的旁路上得出；解析失败
	// 只是零值，不进 Err。畸形/截断的流如实给出「已拿到的部分」。
	UpstreamRequestID string                 // 上游响应头 request-id；未达上游或无此头为空
	Usage             anthropic.Usage        // 上游 usage；非 Messages 响应（如错误体）为零值
	ToolUses          []anthropic.ToolUseRef // tool_use 块身份（不累积入参）

	// T3.2b：重试观测（验收 3 的数据源）。Attempts 含失败 attempt，≥1；
	// RetryWaitMS 是各次重试决策等待之和（进入等待即计，不含上游自身耗时）。
	Attempts    int
	RetryWaitMS int64

	// T3.3a：网关主动中止（stream_idle/max_duration 超时）且未见 message_stop。
	// 与 Truncated 的分界：上游 EOF = truncated；网关超时 = stalled。经事件与日志
	// 承载（拍板口径 3：不进库列，无迁移）。
	Stalled bool

	// T3.5b：每个 attempt 的路由记录（验收 4；不进库列——Stalled 同款）。仅池化
	// 启用时承载（口径 1：单上游语义零改动）；封顶 8 条（=retry 上限）。
	Routes []AttemptRoute
}

// AttemptRoute 是一个 attempt 的路由记录：Upstream 为上游 host（host:port），
// Reason 取 route.Reason 小集合（primary/failover_open/failover_probe/all_open）。
type AttemptRoute struct {
	Upstream string
	Reason   string
}

// NewProxy 装配代理：上游地址只来自配置，请求中任何字段都不能影响目标 URL
// （AGENTS.md 安全项、验收 5）。
func NewProxy(upstream *url.URL) *Proxy {
	return &Proxy{
		Upstream: upstream,
		Client:   newClient(NewTransport(TransportConfig{})),
		Limit:    DefaultMaxRequestBody,
	}
}

// newClient 包上「不跟随重定向」的策略：重定向响应原样回到客户端（§6.1），
// 是否跟随、跟去哪，是客户端自己的决定。
func newClient(tr *http.Transport) *http.Client {
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (p *Proxy) limit() int64 {
	if p.Limit <= 0 {
		return DefaultMaxRequestBody
	}
	return p.Limit
}

// ServeHTTP 实现 http.Handler：读请求 → 单次 attempt → 原样回写。
// 网关自身产生的错误一律 Anthropic 形状 JSON（C10），x-should-retry 标注重试语义。
// 装配了 OnRequestDone 时按请求作用域跟踪并在收尾恰好回调一次（T1.7b）。
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.OnRequestDone == nil {
		p.dispatch(w, r, nil)
		return
	}
	hs := &hookState{start: time.Now()}
	p.dispatch(w, r, hs)
	hs.settleTPM(p) // T3.6b 口径 5：TPM 结算挂 OnRequestDone 路径，恰一次
	hs.fire(p)
}

// hookState 是请求作用域内的跟踪状态（OnRequestDone 的数据来源）。
type hookState struct {
	start     time.Time
	method    string
	path      string
	rawQuery  string
	header    http.Header
	meta      anthropic.RequestMeta
	metaErr   error
	body      []byte
	status    int
	ct        string
	respBytes int64
	firstByte time.Duration // 首个上游响应体字节时延（firstByteReader 写入）
	respBody  *bytes.Buffer // CaptureResponse 时的有界捕获缓冲
	respFull  bool
	events    int
	parseErrs int
	truncated bool
	err       error

	upstreamRequestID string                  // 上游响应头 request-id（dispatch 取）
	facts             anthropic.ResponseFacts // 响应元事实（流式逐事件 / 非流式整解；单请求 goroutine）

	// T3.2b：重试观测（交付时回填；与 fb/facts 同归属——最终交付 attempt 的事实）。
	attempts    int
	retryWaitMS int64
	stalled     bool           // T3.3a：网关超时中止（交付 attempt 的 PumpResult.Stalled）
	routes      []AttemptRoute // T3.5b：逐 attempt 路由（封顶 8，池化启用才承载）

	reservation *ratelimit.Reservation // T3.6b：TPM 预扣凭据（首个扣桶 attempt 的桶；settleTPM 冲正）
}

// fire 组装 RequestInfo 并回调。每请求恰一次（ServeHTTP 保证单调用点）。
// DurationMS 用 time.Now 计——testutil 迁移挂账（T3.1），与泵写截止同源。
func (hs *hookState) fire(p *Proxy) {
	info := RequestInfo{
		Method:            hs.method,
		Path:              hs.path,
		RawQuery:          hs.rawQuery,
		Header:            hs.header,
		Meta:              hs.meta,
		MetaErr:           hs.metaErr,
		RequestBody:       hs.body,
		Status:            hs.status,
		RespContentType:   hs.ct,
		RespBytes:         hs.respBytes,
		Events:            hs.events,
		ParseErrs:         hs.parseErrs,
		Truncated:         hs.truncated,
		FirstByte:         hs.firstByte,
		Err:               hs.err,
		UpstreamRequestID: hs.upstreamRequestID,
		Usage:             hs.facts.Usage,
		ToolUses:          hs.facts.ToolUses,
	}
	if hs.respBody != nil {
		info.ResponseBody = hs.respBody.Bytes()
		info.RespBodyTruncated = hs.respFull
	}
	info.DurationMS = time.Since(hs.start).Milliseconds()
	info.Attempts, info.RetryWaitMS = hs.attempts, hs.retryWaitMS
	info.Stalled = hs.stalled
	info.Routes = hs.routes
	p.OnRequestDone(info)
}

// dispatch 是转发主体：hs == nil 时不做任何跟踪（零开销路径）。
func (p *Proxy) dispatch(w http.ResponseWriter, r *http.Request, hs *hookState) {
	if hs != nil {
		hs.method, hs.path, hs.rawQuery = r.Method, r.URL.EscapedPath(), r.URL.RawQuery
	}
	req, err := ReadRequest(r, p.limit())
	if err != nil {
		if hs != nil {
			if errors.Is(err, ErrBodyTooLarge) {
				hs.err = ErrBodyTooLarge // 请求体不保留：防超限缓冲进录制副本
			} else {
				hs.err = err
			}
		}
		if errors.Is(err, ErrBodyTooLarge) {
			writeGatewayError(w, http.StatusRequestEntityTooLarge, "request_too_large",
				fmt.Sprintf("请求体超过 %d 字节上限", p.limit()), false)
			return
		}
		writeGatewayError(w, http.StatusBadRequest, "invalid_request_error", "读取请求体失败", false)
		return
	}
	// T4.2：入站 traceparent 解析（C12 只读——头原样透传给上游是客户端自己的传播
	// 决策，网关不改不剥）。缺失/畸形 → 请求级 root（口径 3）；各 attempt 共享。
	tpc := resolveTraceContext(req.Header.Get("Traceparent"))
	if hs != nil {
		hs.header, hs.meta, hs.metaErr, hs.body = req.Header, req.Meta, req.MetaErr, req.Body
	}

	// T3.6b 口径 1：并发准入——请求级恰一次 acquire（重试 attempt 不重复计），在
	// attempt 循环之前。排队至多 QueueTimeout（ADR-0010：超时即 429 不无限等）；
	// 放在 ReadRequest 之后是因为会话键需要 req.Meta。客户端取消原样返回（无应答）。
	// admission 拒绝路径 hs.attempts=0：总线 Event.Attempts 零值按 1 计
	//（metrics.Handle 防御），事件/存储面呈现为 1——口径声明（自审 nit-2）。
	if p.Admitter != nil {
		key := ""
		if p.SessionKeyFunc != nil {
			key = p.SessionKeyFunc(r.Header, req.Meta)
		}
		rel, aerr := p.Admitter.Acquire(r.Context(), key)
		if aerr != nil {
			if !errors.Is(aerr, ratelimit.ErrQueueTimeout) {
				return // ctx 取消等客户端侧原因：连接已断，应答无处可去
			}
			p.rateLimitReject(w, hs, 0, "admission", "", 0)
			return
		}
		defer rel()
	}

	// T3.7b 口径 3：客户端重试识别——每请求恰一次 Arrive（准入之后、决策器构造
	// 之前，会话键与指纹此处都已可得）。Depart 挂 defer 覆盖全部退出路径，
	// failedUpstream 是「本请求最后一次失败所在的上游」（成功交付清空）。请求
	// 作用域单 goroutine，无同步。
	var gov *governState
	if p.Tracker != nil {
		sk := ""
		if p.SessionKeyFunc != nil {
			sk = p.SessionKeyFunc(r.Header, req.Meta)
		}
		gov = &governState{key: sk, fp: retry.Fingerprint(req.Body)}
		gov.arrival = p.Tracker.Arrive(gov.key, gov.fp)
		if gov.arrival.RetryCount > 0 && p.OnClientRetry != nil {
			p.OnClientRetry(gov.key, gov.fp, gov.arrival.RetryCount, gov.arrival.LastFailedUpstream)
		}
		key, fp := gov.key, gov.fp
		defer func() { p.Tracker.Depart(key, fp, gov.failedUp) }() // 闭包取收尾值：defer 参数会在注册时求值
	}

	// 每请求一个决策器（retry.Policy 是单请求对象，经工厂取得；并发请求各持各的）。
	// nil = 现状单次 attempt 语义（T3.2a 口径 1：契约测试黑盒路径零改动）。
	// T3.7b 口径 4：装配了预算注入工厂（且 Tracker 启用）时，本请求总尝试数 =
	// max(1, 基准 − count)——count=0 即基准（E3 序列 4,3,2,… 的逐步形态）；
	// 未装配走既有 RetryFactory 不变。
	var rc RetryController
	if p.Tracker != nil && p.RetryFactoryFor != nil {
		rc = p.RetryFactoryFor(retry.AttemptBudget(p.retryBaseAttempts(), gov.arrival.RetryCount))
	} else if p.RetryFactory != nil {
		rc = p.RetryFactory()
	}

	// T3.5b minor-1 兜底（口径 7 并入）：attempt 内 panic 不再仅靠 net/http 的逐连接
	// recover——dispatch 尾部 recover 记账（熔断 Fatal：完成半开转移，探测名额不滞留）、
	// 关闭上游连接（防泄漏），头未写出回 502、已写出只断流（绝不伪造完成事件）。
	// pw 只记录「头是否已写出」一个位，其余逐字节透传；此后本函数一律经 pw 写客户端。
	pw := &panicGuardWriter{ResponseWriter: w}
	if fl, ok := w.(http.Flusher); ok {
		pw.flusher = fl
	}
	w = pw
	curPool, curUp := (*route.Registry)(nil), (*url.URL)(nil)
	var curBody io.Closer

	// T3.3b：保活补发器随请求构造，但只在窗口出口（响应头已写出）才 start——
	// 未交付的 attempt 与前导期绝不生成（ADR-0004）。
	ka := newKeepalive(w, p.Timeouts.KeepaliveGap, p.clockOrWall(), p.writeTimeout())

	model := req.Meta.Model // 熔断粒度键的模型半边（01 §6.5：上游 × 模型）
	attemptNo := 0
	var waitTotal int64
	var charge rateCharge // T3.6b：请求级一次的限流记账状态（重试不重复计）
	defer func() {
		if rec := recover(); rec != nil {
			p.panicRecovered(pw, hs, attemptNo, curPool, curUp, model, curBody, rec)
		}
	}()
	for {
		attemptNo++
		// 每个 attempt 一个看门狗（T3.3a）：ttft/stream_idle/max_duration 到点 cancel
		// actx 使阻塞 Read 立即返回；defer 不可用于循环体——每条退出路径显式 cancelGuard。
		guard, actx, cancelGuard := newAttemptGuard(r.Context(), p.Timeouts, p.clockOrWall())
		// T3.5b：池化路由——attempt 头部选上游（主优先、跳过 open；验收 1/2）。
		// nil 池（≤1 上游）零改动：up 恒为配置主上游，后续 recordAttempt 全空操作。
		up := p.Upstream
		pool := p.poolOrNil()
		curPool, curUp = pool, up
		// T4.2：attempt Span 数据（每迭代一组的局部值；emitSpan 与 recordAttempt 同址
		// 发射——每 attempt 恰一，见各退出路径）。fb 提升到迭代作用域供闭包读取（hook
		// 路径的 hs 回填纪律不变）。
		spanStart := p.clockOrWall().Now()
		spanUpstream := up.Host // 选中/将选的上游；all_open 等未选形态显式清空
		attemptReason := ""
		var fb time.Duration
		emitSpan := func(status int, class string) {
			if p.SpanSink == nil {
				return
			}
			sp := p.newAttemptSpan(tpc, attemptNo, spanUpstream, attemptReason, status, fb, class, spanStart, p.clockOrWall().Now())
			if sp.SpanID == "" || sp.TraceID == "" {
				return // crypto/rand 熵源故障时降级为不产（口径 5）——绝不阻塞 attempt
			}
			p.SpanSink(sp)
		}
		if pool != nil {
			var u *url.URL
			var reason route.Reason
			var perr error
			if gov != nil && gov.arrival.RetryCount > 0 && gov.arrival.LastFailedUpstream != "" {
				// 口径 4「优先换上游」：识别为客户端重试的请求不撞同一个刚失败的
				// 上游（偏好不是硬约束——避免项之外全不可用时 PickAvoid 退化放行）。
				u, reason, perr = pool.PickAvoid(model, gov.arrival.LastFailedUpstream)
			} else {
				u, reason, perr = pool.Pick(model)
			}
			if perr != nil {
				// 全开（口径 5）：503 + Retry-After（min hint 整秒向上取整）+ x-should-retry
				cancelGuard()
				var eo *route.ErrAllOpen
				ra := 0
				if errors.As(perr, &eo) {
					ra = int(math.Ceil(eo.RetryAfter.Seconds()))
				}
				if hs != nil {
					hs.appendRoute("", "all_open")
					// T3.5b nit-1 观测回填：拒绝路径也设置 status/attempts，
					// request_done 不再记 code="0"（429 限流路径同款先例）。
					hs.status, hs.attempts = http.StatusServiceUnavailable, attemptNo
				}
				spanUpstream = ""
				attemptReason = "all_open"
				emitSpan(0, "all_open")
				w.Header().Set("Retry-After", strconv.Itoa(ra))
				writeGatewayError(w, http.StatusServiceUnavailable, "api_error",
					"全部上游熔断打开（池内无可服务上游）", true)
				return
			}
			up = u
			curUp = u
			spanUpstream = u.Host
			attemptReason = string(reason)
			if hs != nil {
				hs.appendRoute(u.Host, string(reason))
			}
			// T3.6b 口径 4：Pick 之后、circuit.Allow 之前扣上游桶（限流在熔断之前——
			// 半开探测名额不浪费在注定被限流的请求上）。拒绝不换上游（配额≠故障）。
			if !charge.done {
				if !p.chargeRateLimits(w, r, up, req.Body, hs, attemptNo, &charge) {
					emitSpan(0, "rate_limit")
					cancelGuard()
					return
				}
			}
			// Allow：Pick 到 Allow 的竞态窗口在此落定（半开探测恰一次名额）。
			// nit-1 契约的「放行」点：自此每个退出路径恰一次 Record（见各分支）。
			if err := pool.Breaker(u, model).Allow(); err != nil {
				// Pick 后瞬间变 open：本 attempt 未触上游，按 Transient 交决策层。
				p.recordAttempt(pool, u, model, anthropic.ClassTransient)
				emitSpan(0, "circuit")
				gov.noteFail(u.Host)
				if retryWindow(rc, r.Context(), retry.FactsFromResponse(0, nil, nil, time.Now()), &waitTotal) {
					cancelGuard()
					continue
				}
				cancelGuard()
				if hs != nil {
					hs.err = fmt.Errorf("gateway: 上游熔断打开: %w", err)
					hs.attempts, hs.retryWaitMS = attemptNo, waitTotal
				}
				writeGatewayError(w, http.StatusBadGateway, "api_error",
					fmt.Sprintf("上游熔断打开：%v", err), true)
				return
			}
		}
		// 单上游（nil 池）同样过限流桶——准入按「这把密钥还能不能发」判断，不依赖池（01）。
		if !charge.done {
			if !p.chargeRateLimits(w, r, up, req.Body, hs, attemptNo, &charge) {
				emitSpan(0, "rate_limit")
				cancelGuard()
				return
			}
		}
		// T3.7b 口径 5：风暴放行闸——attempt 头部过闸（方案 A：串行放行，间隔取窗口
		// 内 429 retry-after 最小值；未风暴/未启用即时直通）。排队超时 → 429
		//（ADR-0010），不换上游、不喂熔断——网关的节奏控制，非上游故障。
		if p.Storm != nil {
			hint, gerr := p.Storm.Acquire(actx, up.Host)
			if gerr != nil {
				if !errors.Is(gerr, ratelimit.ErrQueueTimeout) {
					emitSpan(0, "client_cancel")
					cancelGuard()
					return // ctx 取消：连接已断，应答无处可去
				}
				emitSpan(0, "rate_limit")
				p.rateLimitReject(w, hs, attemptNo, "storm", up.Host, hint)
				cancelGuard()
				return
			}
		}
		resp, err := p.attempt(actx, req, up)
		if err != nil {
			// 传输失败：从未向客户端写过任何字节。看门狗触发（如 ttft）时如实命名。
			err = guardNamedErr(guard, err)
			p.recordAttempt(pool, up, model, retry.FactsFromResponse(0, nil, nil, time.Now()).Class)
			emitSpan(0, string(retry.FactsFromResponse(0, nil, nil, time.Now()).Class))
			gov.noteFail(up.Host)
			if retryWindow(rc, r.Context(), retry.FactsFromResponse(0, nil, nil, time.Now()), &waitTotal) {
				cancelGuard()
				continue
			}
			if hs != nil {
				hs.err = err
				hs.attempts, hs.retryWaitMS = attemptNo, waitTotal
			}
			cancelGuard()
			writeGatewayError(w, http.StatusBadGateway, "api_error",
				fmt.Sprintf("上游连接失败：%v", err), true)
			return
		}

		curBody = resp.Body // recover 兜底的泄漏防线：panic 时关闭上游连接

		// 每个 attempt 的观测视图：交付时才回填 hs（跨 attempt 事实归属 = 最终交付方）。
		// 仅 hook 路径有包装——零 hook 零包装（T1.7b 口径不变）。
		var (
			facts   anthropic.ResponseFacts
			capBuf  *bytes.Buffer
			capFull bool
		)
		if hs != nil {
			resp.Body = &firstByteReader{rc: resp.Body, start: hs.start, dst: &fb}
			if p.CaptureResponse {
				capBuf = &bytes.Buffer{}
				resp.Body = &captureReader{rc: resp.Body, buf: capBuf, limit: p.captureLimit(), full: &capFull}
			}
		}

		if isEventStream(resp.Header.Get("Content-Type")) {
			// SSE：头在窗口出口才写（T3.2a 核心改动——头一发出就无法重试）。
			delivered, res, wfail := pumpWindowed(actx, w, resp, p.writeTimeout(), p.tapFor(hs, &facts), p.preambleLimit(), attemptNo, &fb, guard, ka)
			if delivered {
				_ = resp.Body.Close() // 每条路径显式归还连接（手册 §7 资源项）
				cancelGuard()
				if hs != nil {
					hs.status = resp.StatusCode
					hs.ct = resp.Header.Get("Content-Type")
					hs.upstreamRequestID = resp.Header.Get("Request-Id")
					hs.respBytes, hs.events, hs.parseErrs, hs.truncated = res.Bytes, res.Events, res.ParseErrs, res.Truncated
					hs.stalled = res.Stalled
					hs.firstByte, hs.facts = fb, facts
					hs.attempts, hs.retryWaitMS = attemptNo, waitTotal
					hs.respBody, hs.respFull = capBuf, capFull
					if res.Err != nil {
						hs.err = res.Err
					}
				}
				if p.OnPumpDone != nil {
					p.OnPumpDone(res)
				}
				// 交付 attempt 的熔断记账（口径 2）：干净交付=None；流断了/被中止=
				// 上游不健康的证据 → Transient（喂给后续请求的 failover 决策）。
				cls := anthropic.ClassNone
				if res.Err != nil || res.Stalled || res.Truncated {
					cls = anthropic.ClassTransient
				}
				p.recordAttempt(pool, up, model, cls)
				emitSpan(resp.StatusCode, string(cls))
				if cls == anthropic.ClassNone {
					gov.noteOK() // 干净交付：无失败上游可记
				} else {
					gov.noteFail(up.Host) // 断流/中止：客户端会重试，记下该回避的上游
				}
				p.observeStorm(up.Host, false, 0) // 成功交付喂非 429 样本（占比的退出面）
				return
			}
			// 窗口内失败：客户端零字节。归还连接后交决策器。
			_ = resp.Body.Close()
			cancelGuard()
			if wfail.kind != windowAbort {
				f := retry.FactsFromResponse(0, nil, nil, time.Now())
				if wfail.kind == windowStreamError {
					// 流内 error 分类（b 段口径 3）：按 error.type 经 protocol 映射，
					// unknown → Fatal 不重试（保守透传）。
					f = retry.Facts{Class: anthropic.StreamErrorClass(wfail.errType)}
				}
				gov.noteFail(up.Host)
				p.observeStorm(up.Host, f.Class == anthropic.ClassThrottle, f.RetryAfter)
				p.recordAttempt(pool, up, model, f.Class)
				emitSpan(resp.StatusCode, string(f.Class))
				if retryWindow(rc, r.Context(), f, &waitTotal) {
					cancelGuard()
					continue
				}
			}
			cancelGuard()
			if wfail.kind == windowStreamError {
				// 耗尽/不可重试：透传上游的 error 流原文（含 error 事件字节）——如实不伪造。
				gov.noteFail(up.Host)
				p.observeStorm(up.Host, anthropic.StreamErrorClass(wfail.errType) == anthropic.ClassThrottle, 0)
				setTTFTHeader(w, fb)
				copyResponseHeader(w, resp, attemptNo, true)
				w.WriteHeader(resp.StatusCode)
				_, _ = w.Write(wfail.preamble)
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				if hs != nil {
					hs.status = resp.StatusCode
					hs.ct = resp.Header.Get("Content-Type")
					hs.upstreamRequestID = resp.Header.Get("Request-Id")
					hs.respBytes = int64(len(wfail.preamble))
					hs.events, hs.parseErrs = res.Events, res.ParseErrs
					hs.truncated = true // 未见 message_stop，如实标记
					hs.firstByte, hs.facts = fb, facts
					hs.attempts, hs.retryWaitMS = attemptNo, waitTotal
					hs.respBody, hs.respFull = capBuf, capFull
				}
				return
			}
			// 传输失败 / 前导超限：客户端零字节 → 网关形状错误（C10）。
			gov.noteFail(up.Host)
			if hs != nil {
				hs.err = wfail.err
				hs.attempts, hs.retryWaitMS = attemptNo, waitTotal
			}
			cancelGuard()
			if wfail.kind == windowAbort {
				// 前导超限是网关侧限制：Fatal 不计熔断失败（口径 2）。
				p.recordAttempt(pool, up, model, anthropic.ClassFatal)
				emitSpan(resp.StatusCode, string(anthropic.ClassFatal))
				writeGatewayError(w, http.StatusBadGateway, "api_error",
					fmt.Sprintf("上游前导超过 %d 字节缓冲上限", p.preambleLimit()), false)
				return
			}
			writeGatewayError(w, http.StatusBadGateway, "api_error",
				fmt.Sprintf("上游连接失败：%v", wfail.err), true)
			return
		}

		// 非流式：整响应缓冲（此刻头未写——天然窗口）→ 分类决策 → 交付。
		body, rerr := p.readNonStream(resp)
		_ = resp.Body.Close()
		cancelGuard()
		if rerr != nil && !errors.Is(rerr, errNonStreamTooLarge) {
			// 读失败：同传输失败，可重试（非流式的响应头超时由 Transport 既有
			// ResponseHeaderTimeout 承载——T1.5 先例，本任务不重复建）。
			gov.noteFail(up.Host)
			p.recordAttempt(pool, up, model, retry.FactsFromResponse(0, nil, nil, time.Now()).Class)
			emitSpan(resp.StatusCode, string(retry.FactsFromResponse(0, nil, nil, time.Now()).Class))
			if retryWindow(rc, r.Context(), retry.FactsFromResponse(0, nil, nil, time.Now()), &waitTotal) {
				continue
			}
			if hs != nil {
				hs.err = rerr
				hs.attempts, hs.retryWaitMS = attemptNo, waitTotal
			}
			writeGatewayError(w, http.StatusBadGateway, "api_error",
				fmt.Sprintf("上游响应读取失败：%v", rerr), true)
			return
		}
		if rerr != nil { // errNonStreamTooLarge：中止（现状语义，不可重试）
			gov.noteFail(up.Host)
			p.recordAttempt(pool, up, model, anthropic.ClassFatal) // 网关侧限制，不计熔断失败
			emitSpan(resp.StatusCode, string(anthropic.ClassFatal))
			if hs != nil {
				hs.err = rerr
			}
			writeGatewayError(w, http.StatusBadGateway, "api_error",
				fmt.Sprintf("上游响应超过 %d 字节缓冲上限", p.nonStreamLimit()), false)
			return
		}
		// 响应观察（口径 5）：全部上游响应喂风暴窗（含成功——退出占比需要成功样本）；
		// ≥400 的决策事实只解析一次，决策与观察共用同一份 Facts。
		f := retry.FactsFromResponse(resp.StatusCode, resp.Header, body, time.Now())
		p.observeStorm(up.Host, f.Class == anthropic.ClassThrottle, f.RetryAfter)
		if resp.StatusCode >= 400 {
			p.recordAttempt(pool, up, model, f.Class)
			emitSpan(resp.StatusCode, string(f.Class))
			if retryWindow(rc, r.Context(), f, &waitTotal) {
				continue
			}
			gov.noteFail(up.Host) // 耗尽/不可重试：本请求在该上游失败收尾
		}
		// 交付：成功 / 耗尽 / 不可重试——原样（C7 在耗尽分支同样成立）。
		// ≥400 已在决策出口记账——交付出口只补「成功交付」的 total（防双记账）。
		if resp.StatusCode < 400 {
			p.recordAttempt(pool, up, model, anthropic.ClassNone)
			emitSpan(resp.StatusCode, string(anthropic.ClassNone))
			gov.noteOK()
		}
		n, werr := deliverBuffered(w, resp, body, attemptNo)
		if hs != nil {
			hs.status = resp.StatusCode
			hs.ct = resp.Header.Get("Content-Type")
			hs.upstreamRequestID = resp.Header.Get("Request-Id")
			hs.respBytes = n
			hs.firstByte, hs.respBody, hs.respFull = fb, capBuf, capFull
			hs.attempts, hs.retryWaitMS = attemptNo, waitTotal
			hs.observeBody(body) // 体已交付客户端，元事实解析在交付之后（旁路）
		}
		_ = werr // 非流式写客户端失败不进 Err（审查 minor-2）：头已发出，客户端视角是断流
		return
	}
}

// appendRoute 记一条 attempt 路由（封顶 8 = retry 上限；池化启用才调用）。
func (hs *hookState) appendRoute(up, reason string) {
	if len(hs.routes) >= 8 {
		return
	}
	hs.routes = append(hs.routes, AttemptRoute{Upstream: up, Reason: reason})
}

// rateCharge 承载请求级一次的限流记账状态（跨 attempt 保留——重试 attempt 不重复计）。
type rateCharge struct {
	done        bool
	reservation *ratelimit.Reservation // TPM 预扣凭据（请求收尾结算，口径 5）
}

// governState 是请求作用域的治理状态（T3.7b：Tracker 的 Arrive/Depart 数据与本请求
// 的失败上游）。单请求单 goroutine，无同步；gov == nil = 治理未启用（全空操作）。
type governState struct {
	key      string
	fp       string
	arrival  retry.Arrival
	failedUp string // 最近一次失败 attempt 的上游 host；成功交付清空
}

func (gov *governState) noteFail(host string) {
	if gov != nil {
		gov.failedUp = host
	}
}

func (gov *governState) noteOK() {
	if gov != nil {
		gov.failedUp = ""
	}
}

func (p *Proxy) retryBaseAttempts() int {
	if p.RetryBaseAttempts <= 0 {
		return retry.DefaultMaxAttempts
	}
	return p.RetryBaseAttempts
}

// observeStorm 把一次上游响应观察喂给风暴窗（口径 5）。nil = 未启用。样本 = 全部
// 上游响应（含成功——占比的分子是 429，分母需要成功样本才能跌破退出线）。
func (p *Proxy) observeStorm(upstream string, throttle bool, retryAfter time.Duration) {
	if p.Storm == nil {
		return
	}
	p.Storm.Record(upstream, ratelimit.StormOutcome{Throttle: throttle, RetryAfter: retryAfter})
}

// panicGuardWriter 只记录「响应头是否已写出」的透传包装（recover 兜底的判定位）。
// Header/Set/Write/WriteHeader/Flush 全部原样委托——转发语义逐字节不变。
type panicGuardWriter struct {
	http.ResponseWriter
	flusher       http.Flusher
	headerWritten bool
}

func (pw *panicGuardWriter) WriteHeader(code int) {
	pw.headerWritten = true
	pw.ResponseWriter.WriteHeader(code)
}

func (pw *panicGuardWriter) Write(b []byte) (int, error) {
	pw.headerWritten = true
	return pw.ResponseWriter.Write(b)
}

func (pw *panicGuardWriter) Flush() {
	if pw.flusher != nil {
		pw.flusher.Flush()
	}
}

// panicRecovered recover 兜底（口径 7 并入 T3.5b minor-1）：attempt 中途 panic 时
// net/http 的逐连接 recover 保住了进程，但熔断 Record 漏记会让半开探测名额滞留。
// 此处：① 关闭上游连接（防泄漏）；② Record(Fatal)——完成半开转移（Fatal 计请求
// 不计失败，T3.4 口径），nil 池零操作；③ 头未写出回 502 网关形状，已写出只断流
// （绝不伪造完成事件——AGENTS 不可协商项 2）。
func (p *Proxy) panicRecovered(pw *panicGuardWriter, hs *hookState, attemptNo int, pool *route.Registry, up *url.URL, model string, body io.Closer, rec any) {
	if body != nil {
		_ = body.Close()
	}
	p.recordAttempt(pool, up, model, anthropic.ClassFatal)
	if hs != nil {
		hs.err = fmt.Errorf("gateway: attempt panic: %v", rec)
		hs.attempts = attemptNo
	}
	if pw.headerWritten {
		return // 头已写出：只能断流
	}
	if hs != nil {
		hs.status = http.StatusBadGateway
	}
	writeGatewayError(pw, http.StatusBadGateway, "api_error", "网关内部错误（已兜底，未送达上游响应）", true)
}

// chargeRateLimits 请求级一次的 RPM/TPM 记账（口径 4：Pick 之后、Allow 之前扣上游桶）。
// 拒绝时写出 429 应答并返回 false（调用方直接 return——限流不换上游、不进重试决策）。
// TPM 预扣凭据同时挂到 hs（OnRequestDone 路径收尾结算）；批准顺序下 Allow 拒的 attempt
// 已扣额度不迁移（保守方向，重试不重复扣）。RPM 先于 TPM：TPM 拒绝时已扣的 RPM
// token 不迁移（令牌桶惯常语义；Allow 拒的 attempt 同样不迁移——自审 nit-1 口径声明）。
func (p *Proxy) chargeRateLimits(w http.ResponseWriter, r *http.Request, up *url.URL, body []byte, hs *hookState, attemptNo int, charge *rateCharge) bool {
	charge.done = true
	if p.RPMLimiter != nil {
		if ok, hint := p.RPMLimiter.Allow(up.Host, apiKeyHash(r.Header)); !ok {
			p.rateLimitReject(w, hs, attemptNo, "rpm", up.Host, hint)
			return false
		}
	}
	if p.TPMLedger != nil {
		rsv, ok, hint := p.TPMLedger.Reserve(up.Host, p.estimatorOr().Estimate(body))
		if !ok {
			p.rateLimitReject(w, hs, attemptNo, "tpm", up.Host, hint)
			return false
		}
		charge.reservation = rsv
		if hs != nil {
			hs.reservation = rsv
		}
	}
	return true
}

// rateLimitReject 统一 429 面（口径 4/验收 4）：Retry-After 整秒向上取整（hint 为 0 的
// 排队超时给 1s——名额释放节奏的最短可感知提示）+ x-should-retry: true + C10 形状；
// 观测回填（T3.5b nit-1 教训）：hs.status/hs.attempts 在拒绝路径即设置。
func (p *Proxy) rateLimitReject(w http.ResponseWriter, hs *hookState, attemptNo int, kind, upstream string, hint time.Duration) {
	if hs != nil {
		hs.status, hs.attempts = http.StatusTooManyRequests, attemptNo
	}
	p.notifyRateLimited(kind, upstream)
	ra := int(math.Ceil(hint.Seconds()))
	if ra < 1 {
		ra = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(ra))
	writeGatewayError(w, http.StatusTooManyRequests, "rate_limit_error", rateLimitMsg(kind), true)
}

func rateLimitMsg(kind string) string {
	switch kind {
	case "admission":
		return "并发配额排队超时（max_inflight 满）"
	case "tpm":
		return "上游 token 预算超限（TPM）"
	case "storm":
		return "上游 429 风暴抑制：放行间隔排队超时"
	default:
		return "上游请求频率超限（RPM）"
	}
}

func (p *Proxy) notifyRateLimited(kind, upstream string) {
	if p.OnRateLimited != nil {
		p.OnRateLimited(kind, upstream)
	}
}

func (p *Proxy) estimatorOr() ratelimit.Estimator {
	if p.Estimator != nil {
		return p.Estimator
	}
	return ratelimit.HeuristicEstimator{}
}

// apiKeyHash 上游密钥的 SHA-256 截短 hex——RPM 桶键只用哈希（「密钥不落地」的精神
// 延伸：内存态也不持明文）。缺头时全空串共享一个桶（单机网关无密钥形态仍可用）。
func apiKeyHash(h http.Header) string {
	key := h.Get("X-Api-Key")
	if key == "" {
		if auth := h.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			key = strings.TrimPrefix(auth, "Bearer ")
		}
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

// settleTPM TPM 结算（口径 5）：usage 五类合计冲正（预扣偏高补回、偏低多扣）；无 usage
// （错误响应/未采集）凭据按预扣额留存不冲正——宁可高估不低估的保守方向。挂 OnRequestDone
// 路径恰一次；hs == nil（无 hook）时凭据留存。
func (hs *hookState) settleTPM(p *Proxy) {
	if hs.reservation == nil || p.TPMLedger == nil {
		return
	}
	u := hs.facts.Usage
	total := u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWrite5m + u.CacheWrite1h
	if total <= 0 {
		return
	}
	p.TPMLedger.Settle(hs.reservation, int(total))
}

// retryWindow 统一「决策 + 等待 + 计数」（nit-1：nil 守卫只在这一处，各调用点风格统一）。
// 等待时长进入等待即计入 waitTotal——等待被取消不影响已决策时长的观测记录。
func retryWindow(rc RetryController, ctx context.Context, f retry.Facts, waitTotal *int64) bool {
	if rc == nil {
		return false
	}
	d := rc.Decide(f)
	if !d.Retry {
		return false
	}
	if waitTotal != nil {
		*waitTotal += d.Wait.Milliseconds()
	}
	return rc.Wait(ctx, d.Wait)
}

// setTTFTHeader 追加网关诊断头 x-seakeep-ttft-ms（01 §6.1）。x-seakeep-attempts
// 由 copyResponseHeader 写入（v0.1 既有——核查漏项，T3.2b 起传真实 attempt 数）。
// 必须在 WriteHeader 之前调用；fb 为 0（无响应体字节）时如实写 0.000。
func setTTFTHeader(w http.ResponseWriter, fb time.Duration) {
	w.Header().Set("x-seakeep-ttft-ms", strconv.FormatFloat(float64(fb)/float64(time.Millisecond), 'f', 3, 64))
}

// tapFor 返回喂给泵的事件回调。零 hook（hs == nil）时就是 Proxy.OnStreamEvent 本身
// ——零包装口径不变（T1.7b）。hook 路径下包一层按 attempt 的采集：先调原 tap（保持
// 既有 tap 的时序语义——两者都在泵「写 + Flush 给客户端」之后的同一旁路上，不推迟
// 字节），再把事件交给本 attempt 的元事实采集；交付时才回填 hs.facts（T3.2a：失败
// attempt 的事件不污染最终事实）。
//
// 跨 attempt 口径（T3.2b nit-2）：tap 收到**所有** attempt 的事件——它是「网关看到的
// 事件流」的旁路，重试事件正是要观测的对象；RequestInfo.Events/Usage/facts 则只算
// 最终交付的 attempt（口径已对齐）。两者职责不同，注释即契约。
func (p *Proxy) tapFor(hs *hookState, facts *anthropic.ResponseFacts) func(sse.Event) {
	orig := p.OnStreamEvent
	if hs == nil {
		return orig
	}
	return func(ev sse.Event) {
		if orig != nil {
			orig(ev)
		}
		facts.ObserveStream(ev)
	}
}

// observeBody 解析非流式响应体的元事实：copyBuffered 本来就把整个体读进了内存，
// 把 body 交回即可——零额外内存。解析失败只影响遥测侧（畸形体照常转发，
// RequestInfo 里就是零 usage），不进 hs.err。
func (hs *hookState) observeBody(body []byte) {
	f, err := anthropic.ParseResponse(body)
	if err != nil {
		return
	}
	hs.facts = f
}

func (p *Proxy) captureLimit() int64 {
	if p.CaptureResponseLimit <= 0 {
		return DefaultNonStreamLimit
	}
	return p.CaptureResponseLimit
}

// captureReader 在读取上游响应体时同步捕获有界副本（T1.7b）：
// 转发路径读到的字节原样透传，捕获只是旁路；到顶后丢弃剩余字节并置 full。
// 请求作用域内创建、随请求消亡——并发归属天然正确（无需全局回调）。
type captureReader struct {
	rc    io.Reader
	buf   *bytes.Buffer
	limit int64
	full  *bool
}

func (c *captureReader) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	if n > 0 && !*c.full {
		if room := c.limit - int64(c.buf.Len()); room > 0 {
			if int64(n) <= room {
				c.buf.Write(p[:n])
			} else {
				c.buf.Write(p[:room])
				*c.full = true
			}
		} else {
			*c.full = true
		}
	}
	return n, err
}

// Close 委托给底层读源（上游 Body 的关闭仍由 ServeHTTP 的 defer 负责——本方法
// 只为满足 resp.Body 的 io.ReadCloser 形状；委托语义保持单一关闭点不变）。
func (c *captureReader) Close() error {
	type closer interface{ Close() error }
	if cl, ok := c.rc.(closer); ok {
		return cl.Close()
	}
	return nil
}

// firstByteReader 在首次读到上游响应体字节（n>0）时记点（T2.1：RequestInfo.FirstByte
// 的来源）。单请求单 goroutine 读取（泵与缓冲拷贝都串行），无同步；dst 只写一次，
// 与 hookState 同生命周期。
type firstByteReader struct {
	rc    io.Reader
	start time.Time
	dst   *time.Duration
}

func (f *firstByteReader) Read(p []byte) (int, error) {
	n, err := f.rc.Read(p)
	if n > 0 && *f.dst == 0 {
		*f.dst = time.Since(f.start)
	}
	return n, err
}

// Close 委托给底层读源（同 captureReader.Close：单一关闭点仍是 ServeHTTP 的 defer）。
func (f *firstByteReader) Close() error {
	type closer interface{ Close() error }
	if cl, ok := f.rc.(closer); ok {
		return cl.Close()
	}
	return nil
}

func (p *Proxy) writeTimeout() time.Duration {
	if p.WriteTimeout <= 0 {
		return DefaultWriteTimeout
	}
	return p.WriteTimeout
}

func (p *Proxy) nonStreamLimit() int64 {
	if p.NonStreamLimit <= 0 {
		return DefaultNonStreamLimit
	}
	return p.NonStreamLimit
}

// errClientWriteFailed 标记「响应头已发出后的写客户端失败」：ServeHTTP 据此
// 静默收尾（与 pumpStream 同语义），不再写网关错误体（审查 minor-2）。

// copyBuffered 是非流式响应的路径：限长缓冲后转发（设计 §6.1）。
// readNonStream 把非流式响应体限长读入。此刻头未写出——缓冲阶段天然是重试窗口
// （T3.2a：读到一半失败同传输失败处理）。读取失败或超限时返回 error，头未写。
func (p *Proxy) readNonStream(resp *http.Response) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, p.nonStreamLimit()+1))
	if err != nil {
		return nil, fmt.Errorf("gateway: 读取上游响应: %w", err)
	}
	if int64(len(body)) > p.nonStreamLimit() {
		return nil, errNonStreamTooLarge
	}
	return body, nil
}

// deliverBuffered 把已缓冲的非流式响应原样交付（头透传 + 状态码 + 体 + 诊断头）。
// ttft 头在此写 0.000（缓冲路径的首字节时延另由 firstByte 观测位承载——01 §6.1 的
// 该诊断头面向流式 TTFT；非流式的取值语义如实为 0）。
func deliverBuffered(w http.ResponseWriter, resp *http.Response, body []byte, attempts int) (int64, error) {
	copyResponseHeader(w, resp, attempts, false) // 非流式有定长，Content-Length 原样保留
	w.WriteHeader(resp.StatusCode)
	n, err := w.Write(body)
	return int64(n), err
}

// attempt 发起单次上游请求。T1.4 只有这一次调用；attempt 循环在 T3.x 接管时，
// 这里已经是「同一份字节、可重放」的形态。
func (p *Proxy) attempt(ctx context.Context, req *Request, up *url.URL) (*http.Response, error) {
	out, err := buildUpstreamRequestTo(ctx, p, up, req)
	if err != nil {
		return nil, err
	}
	return p.Client.Do(out)
}

// buildUpstreamRequest 从不可变快照重建上游请求：同一份字节（GetBody 可重放）、
// Host 换成上游、去逐跳头、Accept-Encoding 改写为 identity（§6.1：它不在
// 「必须原样转发」清单内，改写是为了 T1.5 泵能看到未压缩字节）。
func buildUpstreamRequest(ctx context.Context, p *Proxy, snap *Request) (*http.Request, error) {
	return buildUpstreamRequestTo(ctx, p, p.Upstream, snap)
}

// buildUpstreamRequestTo 与 buildUpstreamRequest 同构，上游地址由调用方给出
// （T3.5b 池化：每个 attempt 的上游来自 Pick）。
func buildUpstreamRequestTo(ctx context.Context, p *Proxy, up *url.URL, snap *Request) (*http.Request, error) {
	u := *up // 复制值：绝不改写配置里的原对象
	// 路径的两种形式都要设置：解码形式进 Path，转义形式进 RawPath（审查 major-1）——
	// 只设 Path 会把快照里的 %2F 再转义一次成 %252F；RawPath 是 Path 的合法编码时
	// u.String() 原样使用它，转义形式逐字节保留。
	u.Path = joinPath(up.Path, snap.Path)
	u.RawPath = joinPath(up.EscapedPath(), snap.RawPath)
	u.RawQuery = snap.RawQuery
	out, err := http.NewRequestWithContext(ctx, snap.Method, u.String(), bytes.NewReader(snap.Body))
	if err != nil {
		return nil, fmt.Errorf("gateway: 构造上游请求: %w", err)
	}
	out.Header = snap.Header.Clone() // 再克隆一层：Transport 的内部改动不得污染快照
	stripHopByHop(out.Header)
	out.Header.Set("Accept-Encoding", "identity")
	out.Host = u.Host // Host 不取自请求（Go 服务端已剥离），一律是配置的上游地址
	return out, nil
}

// joinPath 拼上游基址路径与客户端路径：/api + /v1/messages → /api/v1/messages。
// 注意：上游配置 URL 自带的 query 会被丢弃——u.RawQuery 一律取自请求快照
// （审查 nit-2 记录）；当前配置形态没有带 query 的基址，若未来需要改为拼接。
func joinPath(base, path string) string {
	if base == "" {
		return path
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return base + strings.TrimPrefix(path, "/")
}

// hopByHopHeaders 是 RFC 7230 §6.1 的逐跳头集合；Connection 里列出的名字一并算逐跳。
var hopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Proxy-Connection":    true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

// stripHopByHop 原地删除逐跳头与 Connection 中列出的头。
func stripHopByHop(h http.Header) {
	tokens := connectionTokens(h.Get("Connection"))
	for k := range h {
		ck := http.CanonicalHeaderKey(k)
		if hopByHopHeaders[ck] || tokens[ck] {
			h.Del(k) // range 中删除 map 条目是 Go 定义的安全操作
		}
	}
}

func connectionTokens(v string) map[string]bool {
	tokens := map[string]bool{}
	for _, tok := range strings.Split(v, ",") {
		if tok = strings.TrimSpace(tok); tok != "" {
			tokens[http.CanonicalHeaderKey(tok)] = true
		}
	}
	return tokens
}

// copyResponseHeader 复制上游响应头（去逐跳头与 Connection 列名）并追加诊断头
// x-seakeep-attempts（T3.2b 起传真实 attempt 数；v0.1 恒为 1）。
// 不写状态码——时机由调用方定（copyBuffered 缓冲路径 / pumpStream 流式路径）。
// dropCL 用于流式路径：SSE 无定长，剥掉 Content-Length（§6.1）。
func copyResponseHeader(w http.ResponseWriter, resp *http.Response, attempts int, dropCL bool) {
	h := w.Header()
	tokens := connectionTokens(resp.Header.Get("Connection"))
	for k, vv := range resp.Header {
		ck := http.CanonicalHeaderKey(k)
		if hopByHopHeaders[ck] || tokens[ck] {
			continue
		}
		if dropCL && ck == "Content-Length" {
			continue
		}
		for _, v := range vv {
			h.Add(k, v)
		}
	}
	h.Set("X-Seakeep-Attempts", strconv.Itoa(attempts))
}
