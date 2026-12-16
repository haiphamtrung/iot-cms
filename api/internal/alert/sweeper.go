package alert

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"

	"github.com/haiphamtrung/iot-cms/api/internal/db"
)

// OfflineKey là metric_key sentinel cho rule offline — rule offline không có
// metric số thật nên dùng sentinel để phân biệt với rule threshold.
const OfflineKey = "__offline__"

// OfflineEventZero là (value, threshold) ghi trên alert_events của rule
// offline (cột alert_events.value/threshold NOT NULL từ 0001 nên phải có
// số hợp lệ; không có ý nghĩa vật lý).
const (
	OfflineEventValue     = 0.0
	OfflineEventThreshold = 0.0
)

// defaultSweepInterval: chu kỳ quét offline mặc định.
const defaultSweepInterval = time.Minute

// Sweeper phát hiện device mất telemetry và fire alert rule offline
// (SPEC §7). Không có cột last_seen — last_seen là max(ts) measurements,
// tính bằng SQL (query dưới chạy qua role RLS với tenant ctx).
//
// Device CHƯA TỪNG gửi telemetry không bị coi là offline: rule offline chỉ
// có nghĩa "device từng online rồi mới im lặng" (unknown ở status device là
// một khái niệm khác).
type Sweeper struct {
	OwnerDB  *sql.DB // role owner — list tenants không qua RLS
	AppDB    *sql.DB // role iotcms_app (RLS) — scan per tenant
	Hub      *Hub    // nil = không push SSE
	Window   time.Duration
	Interval time.Duration
}

// NewSweeper tạo Sweeper với cửa sổ offline mặc định (5 phút — cùng cửa sổ
// deriveStatus bên httpapi) và chu kỳ quét 1 phút.
func NewSweeper(ownerDB, appDB *sql.DB) *Sweeper {
	return &Sweeper{
		OwnerDB:  ownerDB,
		AppDB:    appDB,
		Window:   5 * time.Minute,
		Interval: defaultSweepInterval,
	}
}

// WithHub gắn SSE bus cho event sweeper fire (nil-safe).
func (s *Sweeper) WithHub(h *Hub) *Sweeper { s.Hub = h; return s }

// Start chạy sweep loop tới khi ctx huỷ. Không block: caller gọi go Start.
func (s *Sweeper) Start(ctx context.Context) {
	interval := s.Interval
	if interval <= 0 {
		interval = defaultSweepInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweep(ctx)
		}
	}
}

// offlineCandidates là SQL chọn device cần fire offline alert cho 1 tenant
// (chạy trong tx RLS). Exported chỉ để unit test assert nội dung query —
// hành vi thật test ở integration.
const offlineCandidatesSQL = `SELECT r.id, COALESCE(r.device_id, d.id)
			   FROM alert_rules r
			   JOIN devices d ON d.tenant_id = r.tenant_id
			  WHERE r.tenant_id = $1 AND r.enabled AND r.metric_key = $2
			    AND (r.device_id IS NULL OR r.device_id = d.id)
			    AND NOT EXISTS (
			        SELECT 1 FROM alert_events e
			         WHERE e.rule_id = r.id AND e.device_id = d.id
			           AND e.resolved_at IS NULL)
			    AND NOT EXISTS (
			        SELECT 1 FROM measurements m
			         WHERE m.tenant_id = d.tenant_id AND m.device_id = d.id
			           AND m.ts > $3)
			    AND (SELECT max(m2.ts) FROM measurements m2
			          WHERE m2.tenant_id = d.tenant_id AND m2.device_id = d.id) <= $3
			  ORDER BY r.id, d.id`

// sweep quét 1 lần: mọi tenant có rule offline enabled, chạy từng tenant
// trong transaction RLS của nó. Lỗi tenant nào log tenant đó, không ảnh
// hưởng tenant khác.
func (s *Sweeper) sweep(ctx context.Context) {
	rows, err := s.OwnerDB.QueryContext(ctx,
		`SELECT DISTINCT tenant_id FROM alert_rules
		  WHERE enabled AND metric_key = $1`, OfflineKey)
	if err != nil {
		log.Printf("alert sweeper: list tenants: %v", err)
		return
	}
	var tenants []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			log.Printf("alert sweeper: scan tenant: %v", err)
			return
		}
		tenants = append(tenants, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		log.Printf("alert sweeper: rows: %v", err)
		return
	}
	rows.Close()

	for _, tenantID := range tenants {
		fired, events, err := s.sweepTenant(ctx, tenantID)
		if err != nil {
			log.Printf("alert sweeper: tenant=%d: %v", tenantID, err)
			continue
		}
		if fired > 0 {
			log.Printf("alert sweeper: tenant=%d fired %d offline event(s)", tenantID, fired)
		}
		if s.Hub != nil {
			for _, ev := range events {
				s.Hub.Publish(tenantID, ev)
			}
		}
	}
}

// SweepTenant quét offline cho 1 tenant (exported cho integration test —
// main.go dùng loop Start; test gọi trực tiếp thay vì chờ ticker).
func (s *Sweeper) SweepTenant(ctx context.Context, tenantID int64) (fire int, events []Event, err error) {
	return s.sweepTenant(ctx, tenantID)
}

func (s *Sweeper) sweepTenant(ctx context.Context, tenantID int64) (fire int, events []Event, err error) {
	window := s.Window
	if window <= 0 {
		window = 5 * time.Minute
	}
	err = db.InTx(ctx, s.AppDB, tenantID, func(tx *sql.Tx) error {
		// Rule offline + device tương ứng, dedupe: chỉ device chưa có event
		// offline đang mở cho rule đó. Drain rows trước khi statement khác
		// (lib/pq 1 connection — cùng lý do với evaluateOne).
		rows, err := tx.QueryContext(ctx, offlineCandidatesSQL,
			tenantID, OfflineKey, time.Now().UTC().Add(-window))
		if err != nil {
			return err
		}
		type cand struct{ ruleID, deviceID int64 }
		var cands []cand
		for rows.Next() {
			var c cand
			if err := rows.Scan(&c.ruleID, &c.deviceID); err != nil {
				rows.Close()
				return err
			}
			cands = append(cands, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, c := range cands {
			var ev Event
			if err := tx.QueryRowContext(ctx,
				`INSERT INTO alert_events (tenant_id, rule_id, device_id, metric_key, value, threshold, severity)
				 SELECT $1, id, $2, $3, $4, $5, severity
				   FROM alert_rules WHERE id = $6
				 RETURNING id, severity, fired_at::text`,
				tenantID, c.deviceID, OfflineKey, OfflineEventValue, OfflineEventThreshold, c.ruleID).
				Scan(&ev.ID, &ev.Severity, &ev.FiredAt); err != nil {
				return fmt.Errorf("alert sweeper: insert offline event: %w", err)
			}
			ev.RuleID, ev.DeviceID, ev.MetricKey = c.ruleID, c.deviceID, OfflineKey
			ev.Value, ev.Threshold = OfflineEventValue, OfflineEventThreshold
			events = append(events, ev)
			fire++
			log.Printf("alert: offline event tenant=%d device=%d rule=%d (no telemetry for %s)",
				tenantID, c.deviceID, c.ruleID, window)
		}
		return nil
	})
	return fire, events, err
}

// resolveOfflines đóng các alert offline đang mở của device khi telemetry trở
// lại (SPEC §7 online-resolve). Gọi từ Evaluate SAU KHI measurement đã ghi —
// max(ts) đã bao gồm measurement vừa ghi nên điều kiện "last_seen trong cửa
// sổ" tự đúng. Event resolve được trả về để caller push SSE.
func (e *Engine) resolveOfflines(ctx context.Context, tx *sql.Tx, tenantID, deviceID int64, window time.Duration) ([]Event, error) {
	// SELECT trước (drain rows), rồi UPDATE theo id — tránh subquery max(ts)
	// nằm ngay trong RETURNING của statement mutate trên cùng connection.
	rows, err := tx.QueryContext(ctx,
		`SELECT e.id, e.rule_id, e.severity, e.fired_at::text
		   FROM alert_events e
		  WHERE e.tenant_id = $1 AND e.device_id = $2
		    AND e.metric_key = $3 AND e.resolved_at IS NULL
		    AND (SELECT max(m.ts) FROM measurements m
		          WHERE m.tenant_id = $1 AND m.device_id = $2) > $4`,
		tenantID, deviceID, OfflineKey, time.Now().UTC().Add(-window))
	if err != nil {
		return nil, err
	}
	var events []Event
	var ids []int64
	for rows.Next() {
		var ev Event
		if err := rows.Scan(&ev.ID, &ev.RuleID, &ev.Severity, &ev.FiredAt); err != nil {
			rows.Close()
			return events, err
		}
		ev.MetricKey, ev.Value, ev.Threshold = OfflineKey, OfflineEventValue, OfflineEventThreshold
		events = append(events, ev)
		ids = append(ids, ev.ID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return events, err
	}
	rows.Close()
	if len(ids) == 0 {
		return nil, nil
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE alert_events SET resolved_at = now() WHERE tenant_id = $1 AND id = ANY($2)`,
		tenantID, ids)
	if err != nil {
		return nil, err
	}
	return events, nil
}
