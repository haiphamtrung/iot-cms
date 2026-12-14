// Package mqtt: ingest telemetry từ EMQX vào measurements (SPEC §4).
//
// v1 dùng EMQX webhook (rule engine -> POST /internal/mqtt-ingest) thay vì
// giữ MQTT client trong Go: EMQX đã filter topic theo ACL, Go chỉ cần
// parse + ghi DB theo tenant ctx. Đây là quyết định implement (không đổi SPEC).
package mqtt

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/haiphamtrung/iot-cms/api/internal/db"
)

// Measurement là 1 điểm dữ liệu từ payload webhook.
type Measurement struct {
	TenantID  int64
	DeviceID  int64
	MetricKey string
	Value     float64
}

// TopicParse: "tenants/{t}/devices/{d}/telemetry" -> (tenant, device, ok)
func TopicParse(topic string) (int64, int64, bool) {
	parts := strings.Split(topic, "/")
	if len(parts) != 5 || parts[0] != "tenants" || parts[2] != "devices" || parts[4] != "telemetry" {
		return 0, 0, false
	}
	t, err1 := strconv.ParseInt(parts[1], 10, 64)
	d, err2 := strconv.ParseInt(parts[3], 10, 64)
	if err1 != nil || err2 != nil || t <= 0 || d <= 0 {
		return 0, 0, false
	}
	return t, d, true
}

// ParsePayload: v1 hỗ trợ JSON object {"metric_key": value, ...}.
// Giá trị không phải số bị bỏ qua (log ở tầng gọi).
func ParsePayload(payload []byte) map[string]float64 {
	// Dùng encoding/json map[string]any, ép số.
	m := map[string]float64{}
	var raw map[string]any
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil
	}
	for k, v := range raw {
		switch n := v.(type) {
		case float64:
			m[k] = n
		case json.Number:
			if f, err := n.Float64(); err == nil {
				m[k] = f
			}
		}
	}
	return m
}

// Ingest ghi batch measurements trong 1 transaction theo tenant.
func Ingest(ctx context.Context, database *sql.DB, tenantID int64, ms []Measurement) error {
	if len(ms) == 0 {
		return nil
	}
	return db.InTx(ctx, database, tenantID, func(tx *sql.Tx) error {
		// ts = now(): hypertable không có DEFAULT cho cột thời gian phân vùng;
		// webhook không mang timestamp tin cậy được nên lấy giờ server.
		stmt, err := tx.PrepareContext(ctx,
			`INSERT INTO measurements (tenant_id, device_id, metric_key, value, ts) VALUES ($1, $2, $3, $4, now())`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, m := range ms {
			if m.TenantID != tenantID {
				return fmt.Errorf("mqtt: measurement tenant mismatch")
			}
			if _, err := stmt.ExecContext(ctx, m.TenantID, m.DeviceID, m.MetricKey, m.Value); err != nil {
				return err
			}
		}
		return nil
	})
}
