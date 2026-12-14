package httpapi

import (
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/haiphamtrung/iot-cms/api/internal/auth"
)

// EMQX 5 HTTP authentication callback (SPEC §5).
// POST /internal/mqtt-auth — body {clientid, username, password, ...}.
// Response luôn HTTP 200 + {"result":"allow"|"deny"}; không dùng 4xx.
func (s *Server) handleMqttAuth(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClientID string `json:"clientid"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		deny(w, "bad request")
		return
	}
	tenantID, deviceID, err := auth.ParseDeviceUsername(req.Username)
	if err != nil || req.Password == "" {
		deny(w, "bad username/password")
		return
	}
	// Tra device_tokens KHÔNG theo tenant ctx — query ownerDB trực tiếp,
	// kiểm tra cả device id + tenant id khớp username.
	// device_tokens FORCE RLS: phải set tenant GUC cho owner trước khi query.
	var exists bool
	err = withTenant(r.Context(), s.ownerDB, tenantID, func(q queryer) error {
		return q.QueryRowContext(r.Context(),
			`SELECT EXISTS(
				SELECT 1
				FROM device_tokens dt
				JOIN devices d ON d.id = dt.device_id
				WHERE dt.token_hash = $1
				  AND dt.revoked_at IS NULL
				  AND d.id = $2
				  AND d.tenant_id = $3
			)`, auth.HashToken(req.Password), deviceID, tenantID).Scan(&exists)
	})
	if err != nil {
		log.Printf("mqtt-auth: db error: %v", err)
		deny(w, "internal error") // fail-closed
		return
	}
	if !exists {
		deny(w, "token mismatch")
		return
	}
	allow(w)
}

// EMQX 5 HTTP authorization callback (SPEC §5).
// POST /internal/mqtt-acl — body {clientid, username, topic, action, ...}.
// Device {t}:{d}: chỉ publish tenants/{t}/devices/{d}/telemetry,
// chỉ subscribe tenants/{t}/devices/{d}/cmd và .../cmd/ack.
// Service account svc:{tenant}: publish tenants/{t}/devices/+/cmd,
// subscribe tenants/{t}/devices/+/cmd/ack.
func (s *Server) handleMqttACL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClientID string `json:"clientid"`
		Username string `json:"username"`
		Topic    string `json:"topic"`
		Action   string `json:"action"` // EMQX 5: "publish" | "subscribe"
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		deny(w, "bad request")
		return
	}
	if !topicAllowed(req.Username, req.Action, req.Topic) {
		deny(w, "topic not allowed")
		return
	}
	allow(w)
}

// topicAllowed là pure function (unit test không cần DB).
func topicAllowed(username, action, topic string) bool {
	switch {
	case strings.HasPrefix(username, "svc:"):
		t, err := strconv.ParseInt(strings.TrimPrefix(username, "svc:"), 10, 64)
		if err != nil || t <= 0 {
			return false
		}
		switch action {
		case "publish":
			return strings.HasSuffix(topic, "/cmd") &&
				strings.HasPrefix(topic, "tenants/"+strconv.FormatInt(t, 10)+"/devices/") &&
				strings.Count(topic, "/") == 4
		case "subscribe":
			return strings.HasSuffix(topic, "/cmd/ack") &&
				strings.HasPrefix(topic, "tenants/"+strconv.FormatInt(t, 10)+"/devices/") &&
				strings.Count(topic, "/") == 5
		}
		return false
	default:
		t, d, err := auth.ParseDeviceUsername(username)
		if err != nil {
			return false
		}
		base := "tenants/" + strconv.FormatInt(t, 10) + "/devices/" + strconv.FormatInt(d, 10)
		switch action {
		case "publish":
			return topic == base+"/telemetry"
		case "subscribe":
			return topic == base+"/cmd" || topic == base+"/cmd/ack"
		}
		return false
	}
}

func allow(w http.ResponseWriter) { writeJSON(w, http.StatusOK, map[string]string{"result": "allow"}) }

func deny(w http.ResponseWriter, reason string) {
	writeJSON(w, http.StatusOK, map[string]string{"result": "deny", "reason": reason})
}

var _ = sql.ErrNoRows
