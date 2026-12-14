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

// Event 是总线上的一个遥测事件（设计 §5 统一事件模型的首批落地）。
// **元数据专列，没有正文**：总线内存必须有界（请求/响应体可达 32 MiB/条，进队列
// 等于无界内存），且「默认不存内容」（AGENTS 不可协商项 4）的防线不因遥测松动。
// 需要正文的消费者（录制器）走 serve 装配层的同步直取，不经总线。
// Model 等高基数字段允许进事件（供日志与 T2.2 存储按行存取），但**绝不进指标标签**
// （验收 3，metrics.go 是唯一写标签的地方）。
type Event struct {
	Kind Kind
	Time time.Time // 收尾时刻（适配层盖戳）

	ReqID    uint64 // 进程内自增序号：日志与 T2.2 存储的关联键（上游 request-id 归 T2.4）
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
	Err             string        // 网关侧错误摘要（网关自身生成的消息，不含密钥）；正常收尾为空
}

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
