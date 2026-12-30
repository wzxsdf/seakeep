package retry

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wzxsdf/seakeep/internal/testutil"
)

// 客户端重试识别的默认参数（01 §6.4 跨层重试治理第 2 条；T3.7 口径 3）。
const (
	// DefaultRetryWindow 是「短窗口」的长度：与 DefaultTotalBudget 同量级——客户端一轮
	// 重试的最长跨度。距上次到达不超过 Window 的重复到达才算客户端重试。
	DefaultRetryWindow = 120 * time.Second
	// DefaultTrackerEntries 是注册表封顶（AGENTS：禁止无上限的缓冲）。满了淘汰最旧条目；
	// 单机个人网关远用不到这个数。
	DefaultTrackerEntries = 1024
)

// Fingerprint 计算客户端指纹（01 §6.4「规范化请求体哈希」）。本实现取最朴素的
// 「规范化」——原始请求体字节——的 SHA-256 截短 16 hex：客户端重试是重发同一请求，
// 逐字节相同即同指纹。不复用 T2.5a 的三层结构哈希：它把「仅追加」归并成同前缀，
// 多轮对话会被误判成重试。只存哈希不存体（默认不存内容）。
func Fingerprint(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:8])
}

// AttemptBudget 是治理后的总尝试数上限（口径 4）：每识别一次客户端重试减 1，下限 1。
// base < 1 视为 1；负的 clientRetries 不放大基准。
func AttemptBudget(base, clientRetries int) int {
	if base < 1 {
		return 1
	}
	if clientRetries < 0 {
		clientRetries = 0
	}
	if b := base - clientRetries; b > 1 {
		return b
	}
	return 1
}

// TrackerConfig 注册表参数；零值取默认。
type TrackerConfig struct {
	Window     time.Duration // 识别窗口；<= 0 取 DefaultRetryWindow
	MaxEntries int           // 注册表封顶；<= 0 取 DefaultTrackerEntries
}

// trackerKey 是注册表键：(会话键, 指纹)。空会话键不入表（口径 3：无法区分重试与并发同体）。
type trackerKey struct {
	session string
	fp      string
}

// trackerEntry 一个键的跟踪条目；全字段由 Tracker.mu 保护。
type trackerEntry struct {
	lastSeen           time.Time
	retries            int    // 已识别的客户端重试次数（首次到达为 0）
	inFlight           int    // 在飞中的同键请求数
	lastFailedUpstream string // 最近一次失败的上游 host；"" = 无（成功收尾即清空）
}

// Tracker 是客户端重试识别器（01 §6.4：同一会话、同一指纹在短窗口内重复到达 = 客户端
// 在重试）。调用契约：每个请求 Arrive 恰一次、Depart 恰一次（dispatch 入口/收尾）。
// 三条判别：① 上一个同键请求已结束又来 → 重试数 +1；② 在飞中的重复到达不计（并发
// 而非重试——子 agent 并发同 prompt 的误判防线）；③ 距上次到达超过 Window → 视为新
// 请求（计数归零、失败上游清空）。时间全程注入（testutil.Clock）。
type Tracker struct {
	window     time.Duration
	maxEntries int
	clk        testutil.Clock

	unkeyed atomic.Int64 // 空会话键的到达数：不可识别，如实计数不猜测

	mu      sync.Mutex
	entries map[trackerKey]*trackerEntry
}

// Arrival 是一次到达的识别结果。
type Arrival struct {
	RetryCount         int    // 已识别的客户端重试次数；0 = 首次到达 / 在飞重复 / 不可识别
	LastFailedUpstream string // 上一个同键请求失败的上游 host；"" = 无
}

// NewTracker 构造识别器；cfg 零值取默认，clk 为 nil 时用生产时钟。
func NewTracker(cfg TrackerConfig, clk testutil.Clock) *Tracker {
	if cfg.Window <= 0 {
		cfg.Window = DefaultRetryWindow
	}
	if cfg.MaxEntries <= 0 {
		cfg.MaxEntries = DefaultTrackerEntries
	}
	if clk == nil {
		clk = wallClock{}
	}
	return &Tracker{
		window:     cfg.Window,
		maxEntries: cfg.MaxEntries,
		clk:        clk,
		entries:    make(map[trackerKey]*trackerEntry),
	}
}

// Arrive 登记一次到达并返回识别结果；对应的 Depart 必须恰一次。
func (t *Tracker) Arrive(sessionKey, fingerprint string) Arrival {
	if sessionKey == "" || fingerprint == "" {
		t.unkeyed.Add(1)
		return Arrival{}
	}
	key := trackerKey{session: sessionKey, fp: fingerprint}
	now := t.clk.Now()

	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[key]
	if e != nil && now.Sub(e.lastSeen) > t.window {
		delete(t.entries, key) // 窗口外：视为新请求，不复用旧账
		e = nil
	}
	if e == nil {
		if len(t.entries) >= t.maxEntries {
			t.evictOldestLocked()
		}
		e = &trackerEntry{}
		t.entries[key] = e
	} else if e.inFlight == 0 {
		e.retries++ // 上一个同键请求已结束又来 = 客户端重试
	}
	e.lastSeen = now
	e.inFlight++
	return Arrival{RetryCount: e.retries, LastFailedUpstream: e.lastFailedUpstream}
}

// Depart 登记请求结束。failedUpstream 为本次失败的上游 host；成功收尾传 ""——最近一次
// 结果成功就没有失败上游可回避，不把陈旧失败带给下一次重复到达。未知键（已淘汰/
// 从未到达）为空操作。
func (t *Tracker) Depart(sessionKey, fingerprint, failedUpstream string) {
	if sessionKey == "" || fingerprint == "" {
		return
	}
	key := trackerKey{session: sessionKey, fp: fingerprint}

	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[key]
	if e == nil || e.inFlight <= 0 {
		return
	}
	e.inFlight--
	e.lastFailedUpstream = failedUpstream
}

// Len 返回当前注册表条目数（有界性观测与测试用）。
func (t *Tracker) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// Unkeyed 返回空会话键的到达累计数（不可识别的重复——如实计数）。
func (t *Tracker) Unkeyed() int64 { return t.unkeyed.Load() }

// evictOldestLocked 淘汰 lastSeen 最早的条目（调用方持 mu）。被淘汰条目若仍在飞，
// 其后的 Depart 成为空操作——只是失去跟踪，不影响请求本身。
func (t *Tracker) evictOldestLocked() {
	var (
		oldest trackerKey
		found  bool
	)
	for k, e := range t.entries {
		if !found || e.lastSeen.Before(t.entries[oldest].lastSeen) {
			oldest, found = k, true
		}
	}
	if found {
		delete(t.entries, oldest)
	}
}
