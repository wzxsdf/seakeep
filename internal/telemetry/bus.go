package telemetry

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Kind 标记事件类别（开放集合：M3 随重试/熔断增加 attempt、circuit 等类别；
// 消费方对未知类别只忽略不报错——设计 §5「中间件对未知事件只记录不报错」口径）。
type Kind string

// KindRequestDone 是一次请求收尾（无论成败）。v0.2 中每个上游请求恰产生一个。
const KindRequestDone Kind = "request_done"

// KindCircuit 是一次熔断状态转移（T3.4，01 §7 事件清单「每次熔断转移」）。
// 粒度（上游 × 模型）在 Upstream/Model 字段——高基数进事件、绝不进指标标签。
const KindCircuit Kind = "circuit"

// KindRateLimit 是一次限流拒绝（T3.6b，01 §7 事件清单）。来源（admission/rpm/tpm/storm）
// 在 RateLimitKind 字段、桶的上游在 Upstream 字段——均不进指标标签（T3.4 纪律）。
const KindRateLimit Kind = "rate_limit"

// KindClientRetry 是一次客户端重试识别（T3.7b，01 §6.4：同一会话、同一指纹在短
// 窗口内重复到达 = 客户端在重试）。指纹与会话键走 Fingerprint/SessionID 字段、
// 最近失败上游走 Upstream 字段——均不进指标标签。
const KindClientRetry Kind = "client_retry"

// KindStorm 是一次风暴模式转移（T3.7b：进入/退出 429 排队放行，01 §6.4 风暴抑制）。
// 上游进 Upstream 字段不进标签；方向在 StormActive。
const KindStorm Kind = "storm"

// KindOtlpLog / KindOtlpMetric / KindOtlpSpan 是 Agent 自报的 OTLP 三信号（T4.1b）：
// hub/otlp 解码 → 总线 → store v4 三表。载荷进 OtlpLog/OtlpMetric/OtlpSpan 专列
// （恰一非 nil）；attrs 封顶在解码层完成（T4.1a），装配层只搬运。
const (
	KindOtlpLog    Kind = "otlp_log"
	KindOtlpMetric Kind = "otlp_metric"
	KindOtlpSpan   Kind = "otlp_span"
)

// Event 是总线上的一个遥测事件（设计 §5 统一事件模型的首批落地）。
// **元数据专列，没有正文**：总线内存必须有界（请求/响应体可达 32 MiB/条，进队列
// 等于无界内存），且「默认不存内容」（AGENTS 不可协商项 4）的防线不因遥测松动。
// 需要正文的消费者（录制器）走 serve 装配层的同步直取，不经总线。
// Model 等高基数字段允许进事件（供日志与 T2.2 存储按行存取），但**绝不进指标标签**
// （验收 3，metrics.go 是唯一写标签的地方）。
type Event struct {
	Kind Kind
	Time time.Time // 收尾时刻（适配层盖戳）

	ReqID    uint64 // 进程内自增序号：日志与 T2.2 存储的关联键；上游 request-id 另见 UpstreamRequestID
	Method   string
	Path     string
	RawQuery string
	Model    string
	Stream   bool

	Status          int   // 上游状态码；0 = 未到达上游（网关自身错误）
	ReqBytes        int64 // 请求体字节数（不含正文）
	RespBytes       int64
	RespContentType string
	EstInputTokens  int
	Events          int // 流式事件数；非流式 0
	ParseErrs       int
	Truncated       bool
	DurationMS      int64
	FirstByte       time.Duration // 上游首响应体字节时延；0 = 无响应体字节（上游未达/空体）。保留 Duration 而非 ms 整数：亚毫秒样本不丢精度（回环 TTFT 主体就在毫秒以下）
	Attempts        int           // T3.2b：总尝试数（含失败 attempt，≥1）；零值按 1 计（旧生产者兼容）
	RetryWaitMS     int64         // T3.2b：各次重试决策等待之和（进入等待即计）
	Err             string        // 网关侧错误摘要（网关自身生成的消息，不含密钥）；正常收尾为空

	// T3.4 熔断转移（KindCircuit 专用）：Upstream/Model 高基数进字段不进标签。
	Upstream         string
	CircuitFrom      string // State.String()：closed/open/half_open
	CircuitTo        string
	CircuitOpenForMS int64 // to=open 时为本次打开时长；其余转移 0

	// T3.6b 限流拒绝（KindRateLimit 专用）：Upstream 复用上列字段；来源固定小集合。
	RateLimitKind string // admission（并发准入排队超时）/ rpm / tpm / storm（放行闸排队超时）

	// T3.7b 跨层重试治理：KindClientRetry / KindStorm 专用 + RequestDone 的逐
	// attempt 路由（封顶 8）。指纹/上游/模型同纪律：进字段不进标签。
	Fingerprint      string   // 原始请求体 SHA-256 截短 16 hex（KindClientRetry）
	ClientRetryCount int      // 识别到的客户端重试序数（Arrival.RetryCount ≥ 1）
	StormActive      bool     // KindStorm：true 进入 / false 退出
	Routes           []string // KindRequestDone：逐 attempt 路由 "host:reason"（不进库列，Stalled 同款）

	// 关联键（设计 §8.2，T2.4a）：全部空串语义——取不到就是空。高基数，与 Model
	// 同一纪律：进日志与存储按行存取，绝不进指标标签。装配层（serve）封顶 256 字节；
	// SessionSource 标注 SessionID 的来源（见 SessionSource* 常量）。
	UpstreamRequestID string // 上游响应头 request-id
	ClientRequestID   string // 入站 x-client-request-id
	SessionID         string // 回退链：请求头 → metadata.session_id → metadata.user_id
	SessionSource     string
	AgentID           string // 以下三个头不在 §8.2 表内，T1.7 白名单与 v1 列已备，一并落值
	ParentAgentID     string
	PromptID          string
	RequestClass      string
	Traceparent       string

	// 真实 usage（上游给的用量，五类与 anthropic.Usage 一致；取不到为 0——
	// 请求侧的估算值另在 EstInputTokens）。ToolUses 是本请求**产出**的 tool_use，
	// ToolResultIDs 是本请求体**携带**的 tool_result 引用；装配层各封顶 256 项。
	InputTokens        int64
	OutputTokens       int64
	CacheReadTokens    int64
	CacheWrite5mTokens int64
	CacheWrite1hTokens int64
	ToolUses           []ToolUse
	ToolResultIDs      []string

	// 分层身份哈希（T2.5a，ADR-0009 的结构哈希——不是内容）：请求体 system/tools/
	// messages 逐元素的原始 JSON 切片 SHA-256 截短 16 hex。协议层各封顶 256 项
	//（保留前缀），Total 是实际项数（含未哈希的封顶尾巴）。空序列语义 =「无信息」
	//（老库行、解析失败、字段缺失），消费方绝不解读为「无变化」。
	SystemHashes  []string
	SystemTotal   int
	ToolsHashes   []string
	ToolsTotal    int
	MessageHashes []string
	MessageTotal  int

	// T4.1b OTLP 三信号载荷（恰一非 nil；nil = 非 OTLP 事件）。字段与 hub/otlp
	// 的封顶模型一一对应（时间戳是上游给的 unix nano，原样入库不换算）。
	OtlpLog    *OtlpLogRecord
	OtlpMetric *OtlpMetricPoint
	OtlpSpan   *OtlpSpanRecord
}

// OtlpAttr 是 OTLP 属性键值（解码层已标量化渲染 + 封顶；telemetry 自有类型，
// 本包不 import hub/otlp——依赖方向）。
type OtlpAttr struct {
	Key   string
	Value string
}

// OtlpLogRecord 是一条 Agent 自报日志（元数据专列：body 已在解码层截断至 1 KiB）。
type OtlpLogRecord struct {
	Ts             int64 // 上游事件时刻（unix nano；0 = 未带，如实存 0）
	ObservedTs     int64
	SeverityText   string
	SeverityNumber int32
	Body           string
	BodyTruncated  bool
	Attrs          []OtlpAttr
	DroppedAttrs   int
	TraceID        string
	SpanID         string
	ServiceName    string
}

// OtlpMetricPoint 是一个指标数据点（Temporality 是验收 3 的字段落点）。
type OtlpMetricPoint struct {
	Name             string
	Description      string
	Unit             string
	Kind             string // gauge / sum / histogram
	Temporality      string // delta / cumulative / unspecified
	IsMonotonic      bool
	StartTs          int64
	Ts               int64
	Value            float64
	Count            int64
	Sum              float64
	Min, Max         float64
	HasMinMax        bool
	BucketCounts     []uint64
	BucketsTruncated bool
	Attrs            []OtlpAttr
	ServiceName      string
}

// OtlpSpanRecord 是一个 beta 链路 Span。
type OtlpSpanRecord struct {
	Ts           int64
	StartTs      int64
	EndTs        int64
	TraceID      string
	SpanID       string
	ParentSpanID string
	Name         string
	Kind         string
	Status       string
	Attrs        []OtlpAttr
	DroppedAttrs int
	ServiceName  string
}

// ToolUse 是一条 tool_use 的身份（telemetry 自有类型——Event 保持自足扁平，
// 本包不 import protocol）。不含入参：入参是内容，不进事件。
type ToolUse struct {
	Index     int
	ToolUseID string
	ToolName  string
}

// SessionSource 是 Event.SessionSource 的取值集合（开放集合：新增来源只加常量）。
// M4 对账时要能分辨哪些会话键来自推断——来源如实标注，不伪装成确定的。
const (
	SessionSourceHeader            = "header"              // 入站 x-claude-code-session-id
	SessionSourceMetadataSessionID = "metadata_session_id" // 请求体 metadata.session_id
	SessionSourceMetadataUserID    = "metadata_user_id"    // metadata.user_id 的 _session_<uuid> 段（推断）
)

// Handler 是总线订阅者。契约（doc.go 同口径）：必须快速返回——单队列顺序分发，
// 慢订阅者拖住后续所有事件并造成丢弃（有界队列 + 丢弃计数是设计选择，验收 1 依据；
// 每订阅者独立队列有实证需要时再议，见任务包非目标）。
type Handler func(Event)

// Bus 是进程内有界事件总线（AGENTS 不可协商项 3 / ADR-0008）：满了丢弃并计数，
// Publish 永不阻塞、永不使请求失败。
//
// 单 dispatcher goroutine 顺序回调全部 Handler；订阅者在装配期经 NewBus 固定
// （serve 装配层知道全部消费者），不提供运行期增删——那需要锁与停顿语义，v0.2 无此需要。
// Close 关闭队列，dispatcher 把余量投递完后退出（优雅关闭不丢已入队事件）；
// Close 之后 Publish 按丢弃计数、不 panic。
type Bus struct {
	mu        sync.Mutex // 保护 queue 的 nil 化：Close 与 Publish 竞态下「关后再发」必须显式拒绝而非 panic
	queue     chan Event
	handlers  []Handler
	dropped   atomic.Int64
	dropCount prometheus.Counter // 装配期经 SetDropCounter 注入（ServeHTTP 监听前），运行期只读
	done      chan struct{}      // dispatcher 退出信号（Close 的同步点）
}

// SetDropCounter 关联 Prometheus 丢弃计数器（seakeep_bus_dropped_total 的接线点）。
// c 可为 nil（不关联）。只在装配期（监听前）调用；无锁约定由调用时序保证。
func (b *Bus) SetDropCounter(c prometheus.Counter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dropCount = c
}

// NewBus 装配总线并启动 dispatcher。capacity <= 0 取 DefaultBusCapacity。
func NewBus(capacity int, handlers ...Handler) *Bus {
	if capacity <= 0 {
		capacity = DefaultBusCapacity
	}
	b := &Bus{
		queue:    make(chan Event, capacity),
		handlers: handlers,
		done:     make(chan struct{}),
	}
	go b.dispatch(b.queue) // channel 经参数传入：dispatch 不再读 b.queue 字段（Close 会锁内写它，无锁读即数据竞争——race 实测）
	return b
}

// DefaultBusCapacity 是总线队列默认容量：元数据级事件（几百字节/条）在个人流量
// （每天数千到数十万请求，ADR-0008）下毫秒级消费即可承接；1024 提供瞬时突发的缓冲。
const DefaultBusCapacity = 1024

// dispatch 是唯一消费者：顺序扇出到全部 Handler。q 由 Close 关闭，
// range 退出即天然排空已入队事件。
func (b *Bus) dispatch(q chan Event) {
	defer close(b.done)
	for e := range q {
		for _, h := range b.handlers {
			h(e)
		}
	}
}

// Publish 投递一个事件：满则丢弃并计数，绝不阻塞（验收 1）。Close 后同样计丢弃。
// mu 只覆盖「取队列 + 入队 + 丢弃记账」这一小段——Handler 回调在锁外，慢订阅者
// 不会放大锁竞争；dropCount 的读写同在锁内，与 SetDropCounter 无竞态。
func (b *Bus) Publish(e Event) {
	b.mu.Lock()
	q := b.queue
	if q == nil {
		b.accountDropLocked()
		b.mu.Unlock()
		return
	}
	select {
	case q <- e:
	default:
		b.accountDropLocked()
	}
	b.mu.Unlock()
}

// accountDropLocked 记一次丢弃：原子计数（核对口径 Dropped()）+ 可选 Prometheus
// 计数器（seakeep_bus_dropped_total）。调用方必须持有 b.mu。
func (b *Bus) accountDropLocked() {
	b.dropped.Add(1)
	if b.dropCount != nil {
		b.dropCount.Inc()
	}
}

// Dropped 返回因队列满或已关闭而丢弃的事件数（验收 1 的核对口径）。
func (b *Bus) Dropped() int64 { return b.dropped.Load() }

// Close 关闭队列并等待 dispatcher 排空退出。幂等；总线不提供其它错误路径。
func (b *Bus) Close() error {
	b.mu.Lock()
	if b.queue == nil {
		b.mu.Unlock()
		return nil
	}
	q := b.queue
	b.queue = nil // 先置 nil：之后的 Publish 走丢弃分支，不存在向已关 channel 发送
	b.mu.Unlock()
	close(q)
	<-b.done
	return nil
}
