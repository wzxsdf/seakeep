package retry

import (
	"net/http"
	"strconv"
	"time"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
)

// Facts 是重试决策所需的结构化事实（01 §6.4）。分类不在本包重写——Class 直接来自
// anthropic.ClassifyResponse（T1.2a 已合并的分类器，单一事实源，ADR-0007 的「手写算法」
// 指决策与退避，分类表的生产者留在协议层）。本包只补齐决策面需要的两件事：
//
//   - x-should-retry 的**三态**：UpstreamError.ShouldRetry 是折叠后的 bool，无法区分
//     「头缺失」与「头说 true」——而 Quota 类别（429 带额度头，SDK 默认可重试但 §6.4
//     规定不空等）恰恰依赖这个区分，所以头必须在采集层保真为三态；
//   - 已解析成时长的 retry-after：解析规则（Retry-After-Ms 毫秒优先 / Retry-After 秒数 /
//     HTTP 日期按注入的 now 换算）复用 anthropic.RetryAfter，不在本包重复。
//
// HTTP 接线（谁调 FactsFromResponse）归 T3.2；本包不持连接、不感知上游地址。
type Facts struct {
	// Class 是 §6.4 错误类别；status==0 的传输失败（建连失败/首事件超时/重置）归 Transient。
	Class anthropic.Class
	// ShouldRetry 是 x-should-retry 头的三态：nil = 头缺失或值非法（类别默认规则接管，不猜）。
	ShouldRetry *bool
	// RetryAfter 是已解析的等待下界；头缺失或解析不出时为 0。
	RetryAfter time.Duration
}

// FactsFromResponse 从一次上游失败响应采集事实。status==0 表示无响应。
// now 只用于把 Retry-After 的 HTTP 日期换算成时长；ClassifyResponse 内部用真实时钟
// 填它自己的 RetryAfter 字段，本函数不消费那个字段（避免同一份头走两个时钟解析两遍）。
func FactsFromResponse(status int, header http.Header, body []byte, now time.Time) Facts {
	ue := anthropic.ClassifyResponse(status, header, body)
	d, _ := anthropic.RetryAfter(header, now)
	return Facts{
		Class:       ue.Class,
		ShouldRetry: shouldRetryTriState(header),
		RetryAfter:  d,
	}
}

// shouldRetryTriState 提取三态；值语义与 anthropic 包的 SDK 规则一致
// （strconv.ParseBool，接受 true/TRUE/1 等，非法值按头缺失处理）。
func shouldRetryTriState(header http.Header) *bool {
	if header == nil {
		return nil
	}
	v := header.Get("X-Should-Retry")
	if v == "" {
		return nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return nil
	}
	return &b
}
