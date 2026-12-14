package httpapi

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"

	"github.com/haiphamtrung/iot-cms/api/internal/mqtt"
)

// POST /internal/mqtt-ingest — EMQX webhook (rule engine → HTTP action, SPEC §5).
//
// EMQX gửi body {"topic": "...", "payload": "<raw bytes as string>"}.
//
// Bảo vệ: endpoint nằm trong network compose (không publish port). Ngoài ra:
//   - tenant_id lấy từ topic; device_id PHẢI tồn tại + thuộc tenant trong DB
//     trước khi ghi (chống topic forge cho device đã xoá) — cùng cách ownerDB
//     dùng trong /internal/mqtt-auth (SPEC §5: internal endpoints tra bảng
//     không có tenant ctx hợp lệ vì request không phải của user JWT).
//   - ACL ở /internal/mqtt-acl là lớp chính: device không thể publish topic
//     của tenant/device khác. Webhook này là lớp xác minh thứ hai.
func (s *Server) handleMqttIngest(w http.ResponseWriter, r *http.Request) {
	// Secret: chấp nhận query ?key= (probe/curl tay) hoặc field "key" trong
	// body. EMQX webhook bridge 5.x KHÔNG gửi query string của url bridge
	// (debug e2e run 49268358645: got len=0 dù url có ?key=...) — body là
	// nơi duy nhất template EMQX interpolate được.
	var req struct {
		Topic   string          `json:"topic"`
		Payload json.RawMessage `json:"payload"`
		Key     string          `json:"key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	if s.ingestSecret != "" {
		got := r.URL.Query().Get("key")
		if got == "" {
			got = req.Key
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.ingestSecret)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
	}
	// Payload chấp nhận 2 dạng (EMQX webhook body là string; unit/integration
	// test và curl tay gửi object JSON — SPEC §5):
	//   {"topic":"...", "payload":"<json string>"}
	//   {"topic":"...", "payload":{"metric_key":"temp","value":27.5}}
	tenantID, deviceID, ok := mqtt.TopicParse(req.Topic)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad topic")
		return
	}
	// Device phải tồn tại (topic forge cho device đã xoá → 404).
	var deviceName string
	err := s.ownerDB.QueryRowContext(r.Context(),
		`SELECT name FROM devices WHERE id = $1 AND tenant_id = $2`, deviceID, tenantID).
		Scan(&deviceName)
	if err == sql.ErrNoRows {
		writeError(w, http.StatusNotFound, "device not found")
		return
	}
	if err != nil {
		log.Printf("mqtt-ingest: db error: %v", err)
		writeError(w, http.StatusInternalServerError, "db error")
		return
	}
	// chuẩn hoá payload: string -> bytes thô; object/array -> marshal lại.
	var payloadBytes []byte
	var payloadStr string
	if err := json.Unmarshal(req.Payload, &payloadStr); err == nil {
		payloadBytes = []byte(payloadStr)
	} else {
		payloadBytes = req.Payload
	}
	ms := mqtt.ParsePayload(payloadBytes)
	if len(ms) == 0 {
		// Payload không có metric số hợp lệ — ACK để EMQX không retry action.
		writeJSON(w, http.StatusOK, map[string]any{"ingested": 0})
		return
	}
	for i := range ms {
		ms[i].TenantID = tenantID
		ms[i].DeviceID = deviceID
	}
	// tenant_id lấy từ topic (đã verify device thuộc tenant ở query trên);
	// mqtt.Ingest kiểm tra tenant ctx khớp lần nữa trong transaction (SPEC §3).
	if err := mqtt.Ingest(r.Context(), s.appDB, tenantID, ms); err != nil {
		log.Printf("mqtt-ingest: ingest error tenant=%d device=%d: %v", tenantID, deviceID, err)
		writeError(w, http.StatusInternalServerError, "ingest failed")
		return
	}
	// Alert engine (SPEC §7): evaluate rules sau khi ghi thành công. Lỗi eval
	// KHÔNG fail request — telemetry đã ghi là thành công, chỉ log.
	if s.alerts != nil {
		fired, _, err := s.alerts.Evaluate(r.Context(), tenantID, deviceID, ms)
		if err != nil {
			log.Printf("alert eval error tenant=%d device=%d: %v", tenantID, deviceID, err)
		} else if fired > 0 {
			log.Printf("alert: %d event(s) tenant=%d device=%d", fired, tenantID, deviceID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ingested": len(ms)})
}
