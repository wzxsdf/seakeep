// OTLP 三表的批量写入（T4.1b）：与 requests 同事务（整批要么可见要么回滚）。
// 载荷字段已在解码层封顶，本文件只做搬运；attrs / bucket_counts 以紧凑 JSON 承载。
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/wzxsdf/seakeep/internal/telemetry"
)

// attrsJSON 序列化封顶后的键值对（模型已封顶——序列化永不失败，失败只可能是
// 编程错误，返回错误交整批回滚）。
func attrsJSON(attrs []telemetry.OtlpAttr) (string, error) {
	if len(attrs) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(attrs)
	if err != nil {
		return "", fmt.Errorf("store: attrs 序列化: %w", err)
	}
	return string(b), nil
}

func bucketsJSON(cs []uint64) (string, error) {
	if len(cs) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(cs)
	if err != nil {
		return "", fmt.Errorf("store: bucket_counts 序列化: %w", err)
	}
	return string(b), nil
}

// boolArg SQLite 无布尔——0/1 整数承载。
func boolArg(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// insertOTLP 把批内的 OTLP 事件写入三表（同事务；每表惰性预编译——没有该信号
// 的批不付预编译成本）。
func insertOTLP(tx *sql.Tx, batch []telemetry.Event) error {
	var insLog, insMetric, insSpan *sql.Stmt
	anyLog, anyMetric, anySpan := false, false, false
	for i := range batch {
		switch {
		case batch[i].OtlpLog != nil:
			anyLog = true
		case batch[i].OtlpMetric != nil:
			anyMetric = true
		case batch[i].OtlpSpan != nil:
			anySpan = true
		}
	}
	if anyLog {
		st, err := tx.Prepare(`INSERT INTO otlp_logs (ts, observed_ts, severity_text, severity_number, body, body_truncated, attrs_json, dropped_attrs, trace_id, span_id, service_name) VALUES (?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return fmt.Errorf("store: 预编译 otlp_logs 写入: %w", err)
		}
		insLog = st
		defer func() { _ = st.Close() }()
	}
	if anyMetric {
		st, err := tx.Prepare(`INSERT INTO otlp_metric_points (name, description, unit, kind, temporality, is_monotonic, start_ts, ts, value, count, sum, min, max, has_min_max, bucket_counts_json, buckets_truncated, attrs_json, service_name) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return fmt.Errorf("store: 预编译 otlp_metric_points 写入: %w", err)
		}
		insMetric = st
		defer func() { _ = st.Close() }()
	}
	if anySpan {
		st, err := tx.Prepare(`INSERT INTO otlp_spans (ts, start_ts, end_ts, trace_id, span_id, parent_span_id, name, kind, status, attrs_json, dropped_attrs, service_name) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return fmt.Errorf("store: 预编译 otlp_spans 写入: %w", err)
		}
		insSpan = st
		defer func() { _ = st.Close() }()
	}
	for i := range batch {
		e := &batch[i]
		if l := e.OtlpLog; l != nil {
			aj, err := attrsJSON(l.Attrs)
			if err != nil {
				return err
			}
			if _, err := insLog.Exec(l.Ts, l.ObservedTs, l.SeverityText, l.SeverityNumber, l.Body, boolArg(l.BodyTruncated), aj, l.DroppedAttrs, l.TraceID, l.SpanID, l.ServiceName); err != nil {
				return fmt.Errorf("store: 写入 otlp_logs: %w", err)
			}
		}
		if m := e.OtlpMetric; m != nil {
			aj, err := attrsJSON(m.Attrs)
			if err != nil {
				return err
			}
			bj, err := bucketsJSON(m.BucketCounts)
			if err != nil {
				return err
			}
			if _, err := insMetric.Exec(m.Name, m.Description, m.Unit, m.Kind, m.Temporality, boolArg(m.IsMonotonic), m.StartTs, m.Ts, m.Value, m.Count, m.Sum, m.Min, m.Max, boolArg(m.HasMinMax), bj, boolArg(m.BucketsTruncated), aj, m.ServiceName); err != nil {
				return fmt.Errorf("store: 写入 otlp_metric_points: %w", err)
			}
		}
		if sp := e.OtlpSpan; sp != nil {
			aj, err := attrsJSON(sp.Attrs)
			if err != nil {
				return err
			}
			if _, err := insSpan.Exec(sp.Ts, sp.StartTs, sp.EndTs, sp.TraceID, sp.SpanID, sp.ParentSpanID, sp.Name, sp.Kind, sp.Status, aj, sp.DroppedAttrs, sp.ServiceName); err != nil {
				return fmt.Errorf("store: 写入 otlp_spans: %w", err)
			}
		}
	}
	return nil
}
