package httpapi

import (
	"crypto/sha256"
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
	if s.ingestSecret != "" {
		got := r.URL.Query().Get("key")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.ingestSecret)) != 1 {
			// DEBUG (e2e 401 bridge): fingerprint key nhận được vs secret api
			// đang giữ — phân biệt "bridge gửi key khác" vs "api secret khác
			// probe". sha 6 byte đầu, không lộ secret. Xoá khi debug xong.
			gotSha := sha256.Sum256([]byte(got))
			secretSha := sha256.Sum256([]byte(s.ingestSecret))
			log.Printf("mqtt-ingest 401: got len=%d sha=%x secret len=%d sha=%x",
				len(got), gotSha[:6], len(s.ingestSecret), secretSha[:6])
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
	}
	// Payload chấp nhận 2 dạng (EMQX webhook body là string; unit/integration
	// test và curl tay gửi object JSON — SPEC §5):
	//   {"topic":"...", "payload":"<json string>"}
	//   {"topic":"...", "payload":{"metric_key":"temp","value":27.5}}
	var req struct {
		Topic   string          `json:"topic"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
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
	writeJSON(w, http.StatusOK, map[string]any{"ingested": len(ms)})
}
