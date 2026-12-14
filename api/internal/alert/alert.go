// Package alert: alert engine Phase 2 (SPEC §7) — evaluate alert_rules theo
// từng measurement telemetry vừa ingest, insert alert_events khi vi phạm.
//
// Thiết kế: KHÔNG giữ cache in-memory (SPEC nói "evaluate rules in-memory"
// nhưng ở volume 1 server compose, query rules theo tenant mỗi batch rẻ hơn
// và không có vấn đề stale/reload khi rules đổi). Rule đổi có hiệu lực ngay.
//
// Chống spam: min_interval_seconds — chỉ fire nếu không có event chưa
// resolve cho cùng (rule, device, metric) trong cửa sổ đó.
//
// Eval chạy sau khi measurement đã ghi thành công; lỗi eval KHÔNG fail
// request ingest (telemetry quan trọng hơn alert) — chỉ log.
package alert

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"

	"github.com/haiphamtrung/iot-cms/api/internal/db"
	"github.com/haiphamtrung/iot-cms/api/internal/mqtt"
)

// Engine evaluate rules cho một tenant.
type Engine struct {
	DB *sql.DB // role iotcms_app (RLS) — mọi query bọc tenant ctx
}

func NewEngine(appDB *sql.DB) *Engine { return &Engine{DB: appDB} }

// rule là alert_rules đã load cho 1 tenant (enabled).
type rule struct {
	id          int64
	deviceID    sql.NullInt64 // NULL = áp mọi device
	metricKey   string
	op          string
	threshold   float64
	severity    string
	minInterval int // giây
}

// Evaluate chạy rules cho các measurement cùng 1 tenant/device sau khi ghi
// measurements thành công. fire = số alert_events đã insert (bị dedupe bỏ qua
// thì không tính).
func (e *Engine) Evaluate(ctx context.Context, tenantID, deviceID int64, ms []mqtt.Measurement) (fire int, err error) {
	if len(ms) == 0 {
		return 0, nil
	}
	return fire, db.InTx(ctx, e.DB, tenantID, func(tx *sql.Tx) error {
		var n int
		var err error
		for _, m := range ms {
			n, err = e.evaluateOne(ctx, tx, tenantID, deviceID, m)
			if err != nil {
				return err
			}
			fire += n
		}
		return nil
	})
}

func (e *Engine) evaluateOne(ctx context.Context, q *sql.Tx, tenantID, deviceID int64, m mqtt.Measurement) (int, error) {
	// device_id NULL = rule áp mọi device; device_id cụ thể = chỉ device đó.
	// QUAN TRỌNG (lib/pq): tx chỉ có 1 connection — không được chạy statement
	// khác khi rows iterator còn mở (pq: unexpected Parse response). Drain
	// rules vào slice, close rows, rồi mới dedupe/insert ở vòng 2.
	rows, err := q.QueryContext(ctx,
		`SELECT id, device_id, metric_key, op, threshold, severity, min_interval_seconds
		   FROM alert_rules
		  WHERE tenant_id = $1 AND enabled AND metric_key = $2
		    AND (device_id IS NULL OR device_id = $3)`,
		tenantID, m.MetricKey, deviceID)
	if err != nil {
		return 0, err
	}
	var rules []rule
	for rows.Next() {
		var r rule
		if err := rows.Scan(&r.id, &r.deviceID, &r.metricKey, &r.op, &r.threshold, &r.severity, &r.minInterval); err != nil {
			rows.Close()
			return 0, err
		}
		rules = append(rules, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	fired := 0
	for _, r := range rules {
		if !violates(r.op, m.Value, r.threshold) {
			continue
		}
		// min_interval_seconds: bỏ qua nếu còn event chưa resolve gần đó.
		if r.minInterval > 0 {
			var recent int
			if err := q.QueryRowContext(ctx,
				`SELECT count(*) FROM alert_events
				  WHERE rule_id = $1 AND device_id = $2 AND metric_key = $3
				    AND resolved_at IS NULL AND fired_at > $4`,
				r.id, deviceID, m.MetricKey, time.Now().Add(-time.Duration(r.minInterval)*time.Second)).Scan(&recent); err != nil {
				return fired, err
			}
			if recent > 0 {
				continue
			}
		}
		if _, err := q.ExecContext(ctx,
			`INSERT INTO alert_events (tenant_id, rule_id, device_id, metric_key, value, threshold, severity)
			 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			tenantID, r.id, deviceID, m.MetricKey, m.Value, r.threshold, r.severity); err != nil {
			return fired, fmt.Errorf("alert: insert event: %w", err)
		}
		fired++
		log.Printf("alert fired: tenant=%d device=%d rule=%d metric=%s value=%v op=%s threshold=%v severity=%s",
			tenantID, deviceID, r.id, m.MetricKey, m.Value, r.op, r.threshold, r.severity)
	}
	return fired, nil
}

// violates: op + threshold so sánh value. op lạ (DB CHECK chặn rồi) = không fire.
func violates(op string, value, threshold float64) bool {
	switch op {
	case ">":
		return value > threshold
	case ">=":
		return value >= threshold
	case "<":
		return value < threshold
	case "<=":
		return value <= threshold
	default:
		return false
	}
}
