package cli

// 查询子命令（T2.3）：usage / requests / failures / request 四个只读查询——
// M2 出口问题「今天花了多少、慢在哪、有没有失败」的第一半落地（慢在哪 = usage
// 的时延分位数；缓存怎样归 T2.5）。每命令独立打开只读连接、查完即关（WAL 允许
// serve 写入时并发读，serve 不必停）。表格用 text/tabwriter（stdlib 零新依赖），
// JSON 用 encoding/json 单行紧凑（机器可读）。
//
// usage/failures 的时间窗口径：本地自然日（--days N 含今日，宿主时区，人已确认），
// 比「滚动 24h」更贴近「今天花了多少」的直觉；JSON 与表格都诚实标注时区偏移。
//
// T2.4a：request <id> 增显示关联键（§8.2）、真实 usage 与 tool_uses（含回链）。
// T2.4b：usage 增真实 token 的窗口合计与按模型拆分；带 --prices 时按价格表出估算金额
//（金额一律标「估算」，库里只存 token、查询时算；不在价格表里的模型单列为未计价，
// 不按 0 计）。--json 只追加键，既有消费方不受影响。

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/wzxsdf/seakeep/internal/hub/store"
	"github.com/wzxsdf/seakeep/internal/pricing"
)

// queryOpts 是四个查询子命令共享的参数（各命令持有独立实例，flag 注入）。
type queryOpts struct {
	dataDir string
	jsonOut bool
	days    int
	limit   int
	prices  string // 仅 usage：--prices 价格表文件；空 = 不计价
}

// dayWindow 计算「本地自然日」窗口：--days N 含今日，[今日零点-(N-1) 日, 明日零点)，
// 左闭右开，时区取 now 所在位置（宿主本地）。
func dayWindow(now time.Time, days int) (time.Time, time.Time) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return today.AddDate(0, 0, -(days - 1)), today.AddDate(0, 0, 1)
}

// newQueryFlagset 是共享 flag 的装配（--data-dir 必填、--json；查询命令族同款）。
func bindQueryFlags(cmd *cobra.Command, opts *queryOpts, days, limit bool, daysDef, limitDef int) {
	cmd.Flags().StringVar(&opts.dataDir, "data-dir", "", "数据目录（serve --data-dir 同款；必填）")
	cmd.Flags().BoolVar(&opts.jsonOut, "json", false, "输出 JSON（缺省为人读表格）")
	if days {
		cmd.Flags().IntVar(&opts.days, "days", daysDef, "回看天数（本地自然日，含今日）")
	}
	if limit {
		cmd.Flags().IntVar(&opts.limit, "limit", limitDef, "最多显示条数")
	}
	_ = cmd.MarkFlagRequired("data-dir")
}

func newUsageCmd() *cobra.Command {
	var opts queryOpts
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "查询本地自然日窗口的用量（请求数/失败数/tokens/时延分位；--prices 另出估算金额）",
		RunE: func(c *cobra.Command, _ []string) error {
			return runUsage(c.OutOrStdout(), opts, time.Now())
		},
	}
	bindQueryFlags(cmd, &opts, true, false, 1, 0)
	cmd.Flags().StringVar(&opts.prices, "prices", "",
		"价格表 JSON（模型 × 五类 token 单价，格式见 README）；提供后输出估算金额")
	return cmd
}

func newRequestsCmd() *cobra.Command {
	var opts queryOpts
	cmd := &cobra.Command{
		Use:   "requests",
		Short: "最近的请求记录（最新在前；id 是跨进程稳定的行号）",
		RunE: func(c *cobra.Command, _ []string) error {
			return runRequests(c.OutOrStdout(), opts)
		},
	}
	bindQueryFlags(cmd, &opts, false, true, 0, 20)
	return cmd
}

func newFailuresCmd() *cobra.Command {
	var opts queryOpts
	cmd := &cobra.Command{
		Use:   "failures",
		Short: "时间窗内的失败请求（status>=400 或未达上游；最新在前）",
		RunE: func(c *cobra.Command, _ []string) error {
			return runFailures(c.OutOrStdout(), opts, time.Now())
		},
	}
	bindQueryFlags(cmd, &opts, true, true, 1, 20)
	return cmd
}

func newRequestCmd() *cobra.Command {
	var opts queryOpts
	cmd := &cobra.Command{
		Use:   "request <id>",
		Short: "查看单条请求详情（id 是库内行号，见 seakeep requests）",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			return runRequest(c.OutOrStdout(), opts, args[0])
		},
	}
	bindQueryFlags(cmd, &opts, false, false, 0, 0)
	return cmd
}

// openQueryDB 打开只读连接并返回回收函数（每命令短连接：查完即关，不长持）。
func openQueryDB(dir string) (*sql.DB, func(), error) {
	db, err := store.OpenReadOnly(dir)
	if err != nil {
		return nil, nil, err
	}
	return db, func() { _ = db.Close() }, nil
}

// writeJSON 单行紧凑 JSON（机器可读；缺省表格形态为人读）。
func writeJSON(w io.Writer, v any) error {
	return json.NewEncoder(w).Encode(v)
}

func runUsage(w io.Writer, opts queryOpts, now time.Time) error {
	if opts.days <= 0 {
		return fmt.Errorf("usage: --days 必须为正数，实际 %d", opts.days)
	}
	// 价格表先于库加载：文件缺失或非法 → 非零退出并指出哪一处，不输出半份结果
	var tbl pricing.Table
	if opts.prices != "" {
		var err error
		if tbl, err = pricing.Load(opts.prices); err != nil {
			return fmt.Errorf("usage: %w", err)
		}
	}
	db, closeDB, err := openQueryDB(opts.dataDir)
	if err != nil {
		return err
	}
	defer closeDB()
	since, until := dayWindow(now, opts.days)
	u, err := store.QueryUsage(db, since, until)
	if err != nil {
		return fmt.Errorf("usage: %w", err)
	}
	var cost *costSummary
	if opts.prices != "" {
		cost = estimateCost(u, tbl)
	}
	if opts.jsonOut {
		return writeJSON(w, usageDetail{Usage: u, Cost: cost})
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "窗口\t%s ~ %s（本地时区 %s）\n",
		since.Format("2006-01-02 15:04"), until.Format("2006-01-02 15:04"), since.Format("-07:00"))
	_, _ = fmt.Fprintf(tw, "请求数\t%d\n", u.Requests)
	_, _ = fmt.Fprintf(tw, "失败数\t%d\n", u.Failures)
	_, _ = fmt.Fprintf(tw, "预估输入 tokens\t%d\n", u.EstInputTokens)
	_, _ = fmt.Fprintf(tw, "截断数\t%d\n", u.Truncated)
	_, _ = fmt.Fprintf(tw, "时延 p50/p95/max (ms)\t%d / %d / %d\n",
		u.DurationP50MS, u.DurationP95MS, u.DurationMaxMS)
	_, _ = fmt.Fprintf(tw, "真实 tokens\t%s\n",
		tokenBreakdown(u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWrite5mTokens, u.CacheWrite1hTokens))
	for _, m := range u.ByModel {
		_, _ = fmt.Fprintf(tw, "按模型\t%s：%d 请求，%s\n", modelLabel(m.Model), m.Requests,
			tokenBreakdown(m.InputTokens, m.OutputTokens, m.CacheReadTokens, m.CacheWrite5mTokens, m.CacheWrite1hTokens))
	}
	costText := "未提供价格表，无法计价（--prices <文件>）"
	if cost != nil {
		costText = costLine(cost)
	}
	_, _ = fmt.Fprintf(tw, "估算金额\t%s\n", costText)
	return tw.Flush()
}

// usageDetail 是 usage --json 的形状：聚合键在顶层（T2.3 形状不变，T2.4b 追加的 token
// 合计与 by_model 也在顶层），cost 追加为一个键（无价格表时为 null）。
type usageDetail struct {
	store.Usage
	Cost *costSummary `json:"cost"`
}

// costSummary 是一个窗口的估算金额。所有金额都是估算；不在价格表里的模型金额是 null
// 而不是 0——「无法计价」不伪装成「免费」。
type costSummary struct {
	Currency         string             `json:"currency"`
	EstimatedTotal   float64            `json:"estimated_total"` // 已计价请求的估算金额合计
	PricedRequests   int64              `json:"priced_requests"`
	UnpricedRequests int64              `json:"unpriced_requests"`
	ByModel          []modelCostSummary `json:"by_model"`
}

// modelCostSummary 是一个模型的估算金额。
type modelCostSummary struct {
	Model           string   `json:"model"`
	EstimatedAmount *float64 `json:"estimated_amount"` // null = 模型不在价格表
	Priced          bool     `json:"priced"`
}

// estimateCost 按价格表把按模型行换算成金额。模型有价的请求全部计入「已计价」——零
// usage（失败请求）按 0 计（口径 5）；模型不在表里的请求单列为「未计价」。
func estimateCost(u store.Usage, tbl pricing.Table) *costSummary {
	c := &costSummary{Currency: tbl.Currency, ByModel: make([]modelCostSummary, 0, len(u.ByModel))}
	for _, m := range u.ByModel {
		tok := pricing.Tokens{Input: m.InputTokens, Output: m.OutputTokens, CacheRead: m.CacheReadTokens,
			CacheWrite5m: m.CacheWrite5mTokens, CacheWrite1h: m.CacheWrite1hTokens}
		mc := modelCostSummary{Model: m.Model}
		if amount, ok := tbl.Estimate(m.Model, tok); ok {
			mc.EstimatedAmount, mc.Priced = &amount, true
			c.EstimatedTotal += amount
			c.PricedRequests += m.Requests
		} else {
			c.UnpricedRequests += m.Requests
		}
		c.ByModel = append(c.ByModel, mc)
	}
	return c
}

// costLine 是表格里的金额行：金额 + 币种 + 已计价请求数；有未计价的就点名模型。
func costLine(c *costSummary) string {
	s := strconv.FormatFloat(c.EstimatedTotal, 'f', -1, 64) + " " + c.Currency +
		"（已计价 " + strconv.FormatInt(c.PricedRequests, 10) + " 请求"
	if c.UnpricedRequests > 0 {
		var missing []string
		for _, m := range c.ByModel {
			if !m.Priced {
				missing = append(missing, modelLabel(m.Model))
			}
		}
		s += "，未计价 " + strconv.FormatInt(c.UnpricedRequests, 10) + " 请求：" + strings.Join(missing, "、")
	}
	return s + "）"
}

// modelLabel 是表格里的模型名；取不到模型名的行显示为「（无模型名）」（JSON 里仍是空串）。
func modelLabel(model string) string {
	if model == "" {
		return "（无模型名）"
	}
	return model
}

// tokenBreakdown 是「输入 N / 输出 N / 缓存读 N / 缓存写5m N / 缓存写1h N」。
func tokenBreakdown(in, out, cr, cw5, cw1 int64) string {
	return fmt.Sprintf("输入 %d / 输出 %d / 缓存读 %d / 缓存写5m %d / 缓存写1h %d", in, out, cr, cw5, cw1)
}

func runRequests(w io.Writer, opts queryOpts) error {
	if opts.limit <= 0 {
		return fmt.Errorf("requests: --limit 必须为正数，实际 %d", opts.limit)
	}
	db, closeDB, err := openQueryDB(opts.dataDir)
	if err != nil {
		return err
	}
	defer closeDB()
	rows, err := store.QueryRecent(db, opts.limit)
	if err != nil {
		return fmt.Errorf("requests: %w", err)
	}
	if opts.jsonOut {
		return writeJSON(w, rows)
	}
	if len(rows) == 0 {
		_, _ = fmt.Fprintln(w, "（无记录）")
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\t请求ID\t时间\t方法\t状态\t时延ms\t模型\t路径")
	for _, r := range rows {
		_, _ = fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%d\t%d\t%s\t%s\n",
			r.ID, r.ReqID, r.Time.Format("01-02 15:04:05"), r.Method,
			r.Status, r.DurationMS, r.Model, r.Path)
	}
	return tw.Flush()
}

func runFailures(w io.Writer, opts queryOpts, now time.Time) error {
	if opts.days <= 0 {
		return fmt.Errorf("failures: --days 必须为正数，实际 %d", opts.days)
	}
	if opts.limit <= 0 {
		return fmt.Errorf("failures: --limit 必须为正数，实际 %d", opts.limit)
	}
	db, closeDB, err := openQueryDB(opts.dataDir)
	if err != nil {
		return err
	}
	defer closeDB()
	since, _ := dayWindow(now, opts.days)
	rows, err := store.QueryFailures(db, since, opts.limit)
	if err != nil {
		return fmt.Errorf("failures: %w", err)
	}
	if opts.jsonOut {
		return writeJSON(w, rows)
	}
	if len(rows) == 0 {
		_, _ = fmt.Fprintln(w, "（无失败记录）")
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\t请求ID\t时间\t方法\t状态\t时延ms\t路径\t错误")
	for _, r := range rows {
		_, _ = fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%d\t%d\t%s\t%s\n",
			r.ID, r.ReqID, r.Time.Format("01-02 15:04:05"), r.Method,
			r.Status, r.DurationMS, r.Path, r.Err)
	}
	return tw.Flush()
}

func runRequest(w io.Writer, opts queryOpts, idArg string) error {
	id, err := strconv.ParseInt(idArg, 10, 64)
	if err != nil {
		return fmt.Errorf("request: %q 不是合法的 id（正整数行号）: %v", idArg, err)
	}
	db, closeDB, err := openQueryDB(opts.dataDir)
	if err != nil {
		return err
	}
	defer closeDB()
	r, err := store.QueryByID(db, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// 明确错误 → 主流程非零退出码（任务包验收）；id 是行号，指向 requests 列表
			return fmt.Errorf("request: 库中不存在 id=%d 的记录（可用 seakeep requests 查看行号）", id)
		}
		return fmt.Errorf("request: %w", err)
	}
	tools, err := store.QueryToolUsesByRequest(db, id)
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	if opts.jsonOut {
		// T2.3 的顶层键原样保留（内嵌提升），tool_uses 作为追加键——既有的
		// --json 消费方不受影响。
		return writeJSON(w, requestDetail{RequestRow: r, ToolUses: tools})
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "ID\t%d\n", r.ID)
	_, _ = fmt.Fprintf(tw, "请求ID\t%d\n", r.ReqID)
	_, _ = fmt.Fprintf(tw, "时间\t%s\n", r.Time.Format("2006-01-02 15:04:05"))
	_, _ = fmt.Fprintf(tw, "方法\t%s\n", r.Method)
	_, _ = fmt.Fprintf(tw, "路径\t%s\n", r.Path)
	_, _ = fmt.Fprintf(tw, "查询\t%s\n", r.Query)
	_, _ = fmt.Fprintf(tw, "模型\t%s\n", r.Model)
	_, _ = fmt.Fprintf(tw, "流式\t%v\n", r.Stream)
	_, _ = fmt.Fprintf(tw, "状态\t%d\n", r.Status)
	_, _ = fmt.Fprintf(tw, "请求字节\t%d\n", r.ReqBytes)
	_, _ = fmt.Fprintf(tw, "响应字节\t%d\n", r.RespBytes)
	_, _ = fmt.Fprintf(tw, "响应类型\t%s\n", r.RespContentType)
	_, _ = fmt.Fprintf(tw, "预估输入 tokens\t%d\n", r.EstInputTokens)
	_, _ = fmt.Fprintf(tw, "事件数\t%d\n", r.Events)
	_, _ = fmt.Fprintf(tw, "解析错误\t%d\n", r.ParseErrs)
	_, _ = fmt.Fprintf(tw, "截断\t%v\n", r.Truncated)
	_, _ = fmt.Fprintf(tw, "时延ms\t%d\n", r.DurationMS)
	_, _ = fmt.Fprintf(tw, "首字节\t%v\n", r.FirstByte)
	// 关联键与真实 usage（T2.4a）：有值才显示——多数请求只带一两个键。
	for _, kv := range []struct{ label, value string }{
		{"上游请求ID", r.UpstreamRequestID},
		{"会话ID", withSource(r.SessionID, r.SessionSource)},
		{"Agent ID", r.AgentID},
		{"父 Agent ID", r.ParentAgentID},
		{"提示ID", r.PromptID},
		{"请求类别", r.RequestClass},
		{"客户端请求ID", r.ClientRequestID},
		{"Traceparent", r.Traceparent},
	} {
		if kv.value != "" {
			_, _ = fmt.Fprintf(tw, "%s\t%s\n", kv.label, kv.value)
		}
	}
	if r.InputTokens != 0 || r.OutputTokens != 0 || r.CacheReadTokens != 0 ||
		r.CacheWrite5mTokens != 0 || r.CacheWrite1hTokens != 0 {
		_, _ = fmt.Fprintf(tw, "真实 tokens\t%s\n",
			tokenBreakdown(r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWrite5mTokens, r.CacheWrite1hTokens))
	}
	for _, tu := range tools {
		if tu.RequestID == r.ID {
			result := "（尚无结果）"
			if tu.ResultRequestID != 0 {
				result = fmt.Sprintf("→ 结果见请求 %d", tu.ResultRequestID)
			}
			_, _ = fmt.Fprintf(tw, "工具调用\t#%d %s %s %s\n", tu.BlockIndex, tu.ToolUseID, tu.ToolName, result)
		} else {
			_, _ = fmt.Fprintf(tw, "工具结果\t%s %s ← 产自请求 %d\n", tu.ToolUseID, tu.ToolName, tu.RequestID)
		}
	}
	if r.Err != "" {
		_, _ = fmt.Fprintf(tw, "错误\t%s\n", r.Err)
	}
	return tw.Flush()
}

// requestDetail 是 request <id> 的 JSON 形状：RequestRow 的键在顶层（T2.3 形状不变），
// tool_uses 追加为一个键。
type requestDetail struct {
	store.RequestRow
	ToolUses []store.ToolUseRow `json:"tool_uses"`
}

// withSource 给会话键附上来源标注（推断来的键要能被一眼认出）；无键时返回空串。
func withSource(sessionID, source string) string {
	if sessionID == "" {
		return ""
	}
	if source == "" {
		return sessionID
	}
	return sessionID + "（来源：" + source + "）"
}
