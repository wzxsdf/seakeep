package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"github.com/wzxsdf/seakeep/internal/sse"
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
	if hs != nil {
		hs.header, hs.meta, hs.metaErr, hs.body = req.Header, req.Meta, req.MetaErr, req.Body
	}
	resp, err := p.attempt(r.Context(), req)
	if err != nil {
		// 上游不可达/被取消：此刻尚未向客户端写过任何字节，可以安全报错。
		if hs != nil {
			hs.err = err
		}
		writeGatewayError(w, http.StatusBadGateway, "api_error",
			fmt.Sprintf("上游连接失败：%v", err), true)
		return
	}
	defer func() { _ = resp.Body.Close() }() // 所有路径都要归还连接（手册 §7 资源项）
	if hs != nil {
		hs.status = resp.StatusCode
		hs.ct = resp.Header.Get("Content-Type")
		hs.upstreamRequestID = resp.Header.Get("Request-Id")
		if p.CaptureResponse {
			hs.respBody = &bytes.Buffer{}
			resp.Body = &captureReader{rc: resp.Body, buf: hs.respBody, limit: p.captureLimit(), full: &hs.respFull}
		}
		// FirstByte 记点包在最外层：无论流式（泵读）还是非流式（缓冲拷贝），
		// 首个 n>0 的 Read 都经过这里。仅 hook 路径有此包装——零 hook 零包装（T1.7b 口径）。
		resp.Body = &firstByteReader{rc: resp.Body, start: hs.start, dst: &hs.firstByte}
	}

	if isEventStream(resp.Header.Get("Content-Type")) {
		// SSE：头透传（剥 Content-Length——流式无定长，§6.1 兑现 T1.4 挂账）后进泵。
		copyResponseHeader(w, resp, 1, true)
		w.WriteHeader(resp.StatusCode)
		res := pumpStream(r.Context(), w, resp, p.writeTimeout(), p.streamTap(hs))
		if hs != nil {
			hs.respBytes, hs.events, hs.parseErrs, hs.truncated = res.Bytes, res.Events, res.ParseErrs, res.Truncated
			if res.Err != nil {
				hs.err = res.Err
			}
		}
		if p.OnPumpDone != nil {
			p.OnPumpDone(res)
		}
		return
	}
	// 非流式：限长缓冲后转发。缓冲阶段头未发出，失败仍可给网关形状的错误。
	n, body, err := p.copyBuffered(w, resp)
	if hs != nil {
		hs.respBytes = n
		hs.observeBody(body) // 体已写给客户端，解析在交付之后
	}
	if err != nil {
		if hs != nil && !errors.Is(err, errClientWriteFailed) {
			// 非流式写客户端失败不进 Err（审查 minor-2）：头已发出，客户端视角是断流，
			// 静默收尾与响应行为一致；「写客户端失败」的 Err 语义由流式路径的
			// res.Err 承担——两侧语义不对称是有意的，注释即契约。
			hs.err = err
		}
		switch {
		case errors.Is(err, errNonStreamTooLarge):
			writeGatewayError(w, http.StatusBadGateway, "api_error",
				fmt.Sprintf("上游响应超过 %d 字节缓冲上限", p.nonStreamLimit()), false)
		case errors.Is(err, errClientWriteFailed):
			// 头已发出：与泵同语义，静默收尾——绝不再往已坏的响应上追加错误体（审查 minor-2）
		default:
			writeGatewayError(w, http.StatusBadGateway, "api_error",
				fmt.Sprintf("上游响应读取失败：%v", err), true)
		}
	}
}

// streamTap 返回喂给泵的事件回调。零 hook（hs == nil）时就是 Proxy.OnStreamEvent 本身
// ——零包装口径不变（T1.7b）。hook 路径下包一层按请求的采集：先调原 tap（保持既有
// tap 的时序语义——两者都在泵「写 + Flush 给客户端」之后的同一旁路上，不推迟字节），
// 再把事件交给元事实采集。hs.facts 只在请求 goroutine 的泵里读写，无需同步。
func (p *Proxy) streamTap(hs *hookState) func(sse.Event) {
	orig := p.OnStreamEvent
	if hs == nil {
		return orig
	}
	return func(ev sse.Event) {
		if orig != nil {
			orig(ev)
		}
		hs.facts.ObserveStream(ev)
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
var errClientWriteFailed = errors.New("gateway: 写客户端失败（头已发出）")

// copyBuffered 是非流式响应的路径：限长缓冲后转发（设计 §6.1）。
// 返回写给客户端的字节数（T1.7b：RequestInfo.RespBytes 的来源）与缓冲的体
// （T2.4a：hook 路径据此解析元事实；读取失败或超限时为 nil）。
func (p *Proxy) copyBuffered(w http.ResponseWriter, resp *http.Response) (int64, []byte, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, p.nonStreamLimit()+1))
	if err != nil {
		return 0, nil, fmt.Errorf("gateway: 读取上游响应: %w", err)
	}
	if int64(len(body)) > p.nonStreamLimit() {
		return 0, nil, errNonStreamTooLarge
	}
	copyResponseHeader(w, resp, 1, false) // 非流式有定长，Content-Length 原样保留
	w.WriteHeader(resp.StatusCode)
	n, err := w.Write(body)
	return int64(n), body, err
}

// attempt 发起单次上游请求。T1.4 只有这一次调用；attempt 循环在 T3.x 接管时，
// 这里已经是「同一份字节、可重放」的形态。
func (p *Proxy) attempt(ctx context.Context, req *Request) (*http.Response, error) {
	out, err := buildUpstreamRequest(ctx, p, req)
	if err != nil {
		return nil, err
	}
	return p.Client.Do(out)
}

// buildUpstreamRequest 从不可变快照重建上游请求：同一份字节（GetBody 可重放）、
// Host 换成上游、去逐跳头、Accept-Encoding 改写为 identity（§6.1：它不在
// 「必须原样转发」清单内，改写是为了 T1.5 泵能看到未压缩字节）。
func buildUpstreamRequest(ctx context.Context, p *Proxy, snap *Request) (*http.Request, error) {
	u := *p.Upstream // 复制值：绝不改写配置里的原对象
	// 路径的两种形式都要设置：解码形式进 Path，转义形式进 RawPath（审查 major-1）——
	// 只设 Path 会把快照里的 %2F 再转义一次成 %252F；RawPath 是 Path 的合法编码时
	// u.String() 原样使用它，转义形式逐字节保留。
	u.Path = joinPath(p.Upstream.Path, snap.Path)
	u.RawPath = joinPath(p.Upstream.EscapedPath(), snap.RawPath)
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

// copyResponseHeader 复制上游响应头（去逐跳头与 Connection 列名）并追加诊断头。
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
