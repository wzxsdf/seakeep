package telemetry

// T2.1 验收 2/3 的落点：Prometheus 指标注册与 /metrics 处理器。
//
// 基数纪律（验收 3，本文件是全仓库唯一写指标标签的地方）：
//   - requests_total 的标签只有 code（上游 HTTP 状态码，有限集合；"0" = 未到达上游）
//     与 stream（true/false）；
//   - tokens_total 的标签只有 kind（TokenKind 常量集合）；
//   - 模型名、路径、查询串、头值、上游 URL 一律不进标签——它们进 Event（日志与
//     T2.2 存储按行存取），绝不进 metrics 维度。
//
// 每个 Metrics 实例持有独立的 prometheus.Registry（不碰全局 DefaultRegisterer——
// AGENTS 禁包级可变状态，也避免测试互相污染；代价是暴露面只有 seakeep_* 指标，
// 没有 Go 运行时指标，v0.2 这是刻意的）。

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// TokenKind 是 tokens_total 的 kind 标签取值（有限集合，验收 3）。
type TokenKind string

// TokenKindInputEst 是请求侧估算输入 token（T2.1 首期唯一来源：ParseRequest 的
// EstimateTokens）；真实 usage（message_delta 累计值）随 T2.4 计价接入后新增 kind。
const TokenKindInputEst TokenKind = "input_est"

// durationBucketsMs 覆盖 LLM 请求的真实时长谱（100ms–120s 为主体）；
// ttftBucketsMs 覆盖首字节时延谱（回环网关开销 ~1ms 到慢上游 10s）。
var (
	durationBucketsMs = []float64{5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000, 30000, 60000, 120000, 300000}
	ttftBucketsMs     = []float64{1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000}
	// retryWaitBucketsMs 覆盖重试等待谱（全抖动采样 0–32s 与 retry-after 下界；120s 预算封顶）。
	retryWaitBucketsMs = []float64{100, 250, 500, 1000, 2000, 5000, 10000, 30000, 60000, 120000}
)

// Metrics 是 serve 的指标集：T2.1 的七个 seakeep_* 指标 + T3.4 的两个熔断聚合
// 指标 + Handler。
type Metrics struct {
	reg       *prometheus.Registry
	requests  *prometheus.CounterVec // {code, stream}
	duration  prometheus.Histogram
	ttft      prometheus.Histogram
	retryWait prometheus.Histogram
	attempts  prometheus.Counter
	truncated prometheus.Counter
	tokens    *prometheus.CounterVec // {kind}
	dropped   prometheus.Counter

	circuitOpen     prometheus.Gauge   // 打开中的熔断器个数（聚合，无标签）
	circuitRejected prometheus.Counter // 熔断拒流计数（无标签）
	rateLimitRej    prometheus.Counter // 限流拒绝计数（无标签——kind/上游进事件字段）
	clientRetry     prometheus.Counter // 客户端重试识别计数（无标签——指纹/会话进事件字段）
	stormActive     prometheus.Gauge   // 风暴模式中的上游数（无标签——转移进 KindStorm 事件）
}

// NewMetrics 构造并注册全部指标（自带 Registry）。
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		reg: reg,
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "seakeep_requests_total",
			Help: "收尾的代理请求数；code=上游状态码（0=未到达上游），stream=是否流式",
		}, []string{"code", "stream"}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "seakeep_request_duration_ms",
			Help:    "请求收尾总时长（毫秒，含上游等待与转发）",
			Buckets: durationBucketsMs,
		}),
		ttft: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "seakeep_ttft_ms",
			Help:    "上游首响应体字节时延（毫秒）；无响应体的请求不计入",
			Buckets: ttftBucketsMs,
		}),
		retryWait: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "seakeep_retry_wait_ms",
			Help:    "重试决策等待时长（毫秒，进入等待即计）；无重试请求不产生样本",
			Buckets: retryWaitBucketsMs,
		}),
		attempts: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "seakeep_attempts",
			Help: "上游 attempt 次数（含失败 attempt）；T3.2b 起按真实尝试数累加",
		}),
		truncated: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "seakeep_stream_truncated_total",
			Help: "上游流未到 message_stop 即结束的请求数（C3 禁伪造，只标记）",
		}),
		tokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "seakeep_tokens_total",
			Help: "token 计数；kind=input_est 为请求侧估算，真实 usage 随 T2.4 接入",
		}, []string{"kind"}),
		dropped: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "seakeep_bus_dropped_total",
			Help: "事件总线因队列满或已关闭而丢弃的事件数（遥测不阻塞请求的代价，验收 1）",
		}),
		circuitOpen: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "seakeep_circuit_open",
			Help: "当前处于打开态（拒流）的熔断器个数；粒度（上游×模型）聚合计——细节走 KindCircuit 事件",
		}),
		circuitRejected: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "seakeep_circuit_rejected_total",
			Help: "熔断拒流请求数（open 冷却期与半开名额耗尽的快速失败，未触上游）",
		}),
		rateLimitRej: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "seakeep_ratelimit_rejected_total",
			Help: "限流拒绝请求数（准入排队超时/RPM/TPM/风暴放行闸排队超时；未触上游）——kind 与上游走 KindRateLimit 事件字段",
		}),
		clientRetry: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "seakeep_client_retry_detected_total",
			Help: "识别为客户端重试的请求数（同会话同指纹窗口内重复到达；T3.7b 口径 6）——指纹与会话走 KindClientRetry 事件字段",
		}),
		stormActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "seakeep_storm_active",
			Help: "当前处于 429 风暴模式（排队放行）的上游数；转移细节走 KindStorm 事件",
		}),
	}
	reg.MustRegister(m.requests, m.duration, m.ttft, m.attempts, m.truncated, m.tokens, m.dropped, m.retryWait, m.circuitOpen, m.circuitRejected, m.rateLimitRej, m.clientRetry, m.stormActive)
	return m
}

// CircuitOpen 返回 seakeep_circuit_open gauge——熔断转移回调同步更新（不经总线：
// 总线会丢弃，指标必须准）；接线见 gateway/circuit.WireTelemetry。
func (m *Metrics) CircuitOpen() prometheus.Gauge { return m.circuitOpen }

// CircuitRejected 返回 seakeep_circuit_rejected_total counter（同上）。
func (m *Metrics) CircuitRejected() prometheus.Counter { return m.circuitRejected }

// RateLimitRejected 返回 seakeep_ratelimit_rejected_total counter（无标签；
// kind=admission/rpm/tpm/storm 与上游只进 KindRateLimit 事件字段——T3.4 基数纪律）。
func (m *Metrics) RateLimitRejected() prometheus.Counter { return m.rateLimitRej }

// ClientRetryDetected 返回 seakeep_client_retry_detected_total counter（无标签；
// 指纹/会话/最近失败上游只进 KindClientRetry 事件字段——T3.7b 口径 6，02 验收 2）。
func (m *Metrics) ClientRetryDetected() prometheus.Counter { return m.clientRetry }

// StormActive 返回 seakeep_storm_active gauge（无标签；进入 +1 / 退出 −1，
// 由 Storm.OnTransition 回调同步更新——不经总线：总线会丢弃，指标必须准）。
func (m *Metrics) StormActive() prometheus.Gauge { return m.stormActive }

// Handler 返回 /metrics 的处理器（文本格式，可被标准 Prometheus 解析）。
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// DroppedCounter 返回 bus_dropped_total 计数器，供 Bus.SetDropCounter 关联——
// 丢弃发生在 Bus.Publish 内部，计数器的归属权在 Metrics，接线在装配层完成。
func (m *Metrics) DroppedCounter() prometheus.Counter { return m.dropped }

// Handle 让 Metrics 可直接作为总线订阅者。只处理 KindRequestDone（未知类别
// 只忽略不报错——事件类别是开放集合）；attempts 在 v0.2 与请求一一对应。
func (m *Metrics) Handle(e Event) {
	if e.Kind != KindRequestDone {
		return
	}
	m.requests.WithLabelValues(strconv.Itoa(e.Status), strconv.FormatBool(e.Stream)).Inc()
	// T3.2b 口径 5：attempts 按真实尝试数累加（Attempts 含失败 attempt）；零值
	// 防御性按 1 计——旧生产者/未填字段的单请求语义不变。
	if e.Attempts <= 0 {
		m.attempts.Inc()
	} else {
		m.attempts.Add(float64(e.Attempts))
	}
	if e.RetryWaitMS > 0 {
		m.retryWait.Observe(float64(e.RetryWaitMS))
	}
	m.duration.Observe(float64(e.DurationMS))
	if e.FirstByte > 0 {
		m.ttft.Observe(float64(e.FirstByte) / float64(time.Millisecond))
	}
	if e.Truncated {
		m.truncated.Inc()
	}
	if e.EstInputTokens > 0 {
		m.tokens.WithLabelValues(string(TokenKindInputEst)).Add(float64(e.EstInputTokens))
	}
}
