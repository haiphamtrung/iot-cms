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
	"time"

	"github.com/haiphamtrung/iot-cms/api/internal/db"
)

// Measurement là 1 điểm dữ liệu từ payload webhook.
type Measurement struct {
	TenantID  int64
	DeviceID  int64
	MetricKey string
	Value     float64
	// TS = timestamp device gửi (SPEC §5, RFC3339 optional). Zero nếu
	// payload không mang ts — Ingest dùng now() khi TS.IsZero().
	TS time.Time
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

// ParsePayload — SPEC §5 + tương thích ngược, 3 format:
//  1. Single:  {"metric_key":"temp","value":27.5,"ts":"<RFC3339 optional>"}
//  2. Array:   {"metrics":[{"metric_key":..,"value":..,"ts":..}, ...]}
//  3. Flat map: {"temp":21.5, "hum":60} (format v1 trước khi đồng bộ SPEC)
//
// Giá trị không phải số bị bỏ qua. Trả về nil nếu payload không parse được.
// Format 1/2 ưu tiên trước; chỉ khi không có gì mới thử flat map.
func ParsePayload(payload []byte) []Measurement {
	if ms, ok := parseSpecPayload(payload); ok {
		return ms
	}
	if ms := parseFlatMap(payload); len(ms) > 0 {
		return ms
	}
	// Không nhận dạng được: nil (bad json) hoặc empty (json hợp lệ nhưng
	// không có metric số) — cả hai đều map về ACK ingested:0 ở tầng handler.
	var probe map[string]any
	if json.Unmarshal(payload, &probe) != nil {
		return nil
	}
	return []Measurement{}
}

// parseSpecPayload: format 1 (single object) và 2 (mảng "metrics").
func parseSpecPayload(payload []byte) ([]Measurement, bool) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, false
	}
	if arr, ok := raw["metrics"]; ok {
		var items []specMetric
		if err := json.Unmarshal(arr, &items); err != nil {
			return nil, true // "metrics" có mặt nhưng sai type → nil (không rơi xuống flat map)
		}
		return specMetricsToMeasurements(items), true
	}
	if _, ok := raw["metric_key"]; ok {
		// Unmarshal cả object (cùng struct với format 2) thay vì từng field.
		var obj map[string]any
		if json.Unmarshal(payload, &obj) != nil {
			return nil, true
		}
		b, err := json.Marshal(obj)
		if err != nil {
			return nil, true
		}
		var one specMetric
		if json.Unmarshal(b, &one) != nil {
			return nil, true
		}
		if _, ok := raw["value"]; !ok {
			return nil, true // có metric_key nhưng thiếu value → không hợp lệ format 1
		}
		return specMetricsToMeasurements([]specMetric{one}), true
	}
	return nil, false // không phải format 1/2 → thử flat map
}

// parseFlatMap: format v1 {"metric_key": value, ...}, giữ tương thích.
func parseFlatMap(payload []byte) []Measurement {
	var raw map[string]any
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil
	}
	ms := make([]Measurement, 0, len(raw))
	for k, v := range raw {
		switch n := v.(type) {
		case float64:
			ms = append(ms, Measurement{MetricKey: k, Value: n})
		case json.Number:
			if f, err := n.Float64(); err == nil {
				ms = append(ms, Measurement{MetricKey: k, Value: f})
			}
		}
	}
	return ms
}

// specMetric là 1 phần tử trong format 1/2 của SPEC §5. TS giữ nguyên
// string để bỏ qua item có ts sai format thay vì fail cả batch.
type specMetric struct {
	MetricKey string   `json:"metric_key"`
	Value     *float64 `json:"value"`
	TS        string   `json:"ts"`
}

func specMetricsToMeasurements(items []specMetric) []Measurement {
	ms := make([]Measurement, 0, len(items))
	for _, it := range items {
		if it.MetricKey == "" || it.Value == nil {
			continue // thiếu metric_key hoặc value → bỏ qua item
		}
		m := Measurement{MetricKey: it.MetricKey, Value: *it.Value}
		if t, err := time.Parse(time.RFC3339, it.TS); err == nil {
			m.TS = t
		}
		ms = append(ms, m)
	}
	return ms
}

// Ingest ghi batch measurements trong 1 transaction theo tenant.
func Ingest(ctx context.Context, database *sql.DB, tenantID int64, ms []Measurement) error {
	if len(ms) == 0 {
		return nil
	}
	return db.InTx(ctx, database, tenantID, func(tx *sql.Tx) error {
		// ts: dùng TS device gửi nếu payload mang (SPEC §5, RFC3339),
		// không thì now() — hypertable không có DEFAULT cho cột phân vùng.
		stmt, err := tx.PrepareContext(ctx,
			`INSERT INTO measurements (tenant_id, device_id, metric_key, value, ts) VALUES ($1, $2, $3, $4, $5)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		now := time.Now()
		for _, m := range ms {
			if m.TenantID != tenantID {
				return fmt.Errorf("mqtt: measurement tenant mismatch")
			}
			ts := now
			if !m.TS.IsZero() {
				ts = m.TS
			}
			if _, err := stmt.ExecContext(ctx, m.TenantID, m.DeviceID, m.MetricKey, m.Value, ts); err != nil {
				return err
			}
		}
		return nil
	})
}
