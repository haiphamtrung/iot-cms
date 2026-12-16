// Package httpapi: REST handlers Phase 1 (SPEC §5).
package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/haiphamtrung/iot-cms/api/internal/alert"
	"github.com/haiphamtrung/iot-cms/api/internal/auth"
	"github.com/haiphamtrung/iot-cms/api/internal/emqx"
)

type Server struct {
	appDB        *sql.DB // role iotcms_app (RLS)
	ownerDB      *sql.DB // role owner — chỉ dùng cho login query + internal MQTT auth/ACL/ingest (không tenant ctx)
	jwtSecret    []byte
	jwtTTL       time.Duration
	ingestSecret string         // shared secret webhook /internal/mqtt-ingest (rỗng = tắt)
	alerts       *alert.Engine  // nil = tắt alert engine
	hub          *alert.Hub     // SSE bus per tenant
	sweeper      *alert.Sweeper // scanner offline (SPEC §7) — main Start
	tickets      *TicketStore   // ticket SSE one-time (SPEC §8)
	emqx         *emqx.Client   // EMQX 5 management API — kick session khi revoke token; nil = tắt
}

func NewServer(appDB, ownerDB *sql.DB, jwtSecret []byte, jwtTTL time.Duration, ingestSecret string) *Server {
	hub := alert.NewHub()
	sweeper := alert.NewSweeper(ownerDB, appDB).WithHub(hub)
	return &Server{appDB: appDB, ownerDB: ownerDB, jwtSecret: jwtSecret, jwtTTL: jwtTTL, ingestSecret: ingestSecret, alerts: alert.NewEngine(appDB).WithHub(hub), hub: hub, sweeper: sweeper, tickets: NewTicketStore()}
}

// WithEMQXAPI gắn client kick-session (SPEC §4: revoke token thì disconnect
// session qua EMQX API). Optional — không gắn = không kick (chỉ log).
func (s *Server) WithEMQXAPI(c *emqx.Client) *Server {
	s.emqx = c
	return s
}

// Sweeper trả sweeper offline để main.go chạy nền (Start(ctx)). Nil-check
// không cần — NewServer luôn tạo.
func (s *Server) Sweeper() *alert.Sweeper { return s.sweeper }

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)

	// Devices (JWT bắt buộc)
	mux.HandleFunc("GET /api/v1/devices", s.authed(s.listDevices))
	mux.HandleFunc("POST /api/v1/devices", s.adminOnly(s.createDevice))
	mux.HandleFunc("GET /api/v1/devices/{id}", s.authed(s.getDevice))
	mux.HandleFunc("PATCH /api/v1/devices/{id}", s.adminOnly(s.patchDevice))
	mux.HandleFunc("DELETE /api/v1/devices/{id}", s.adminOnly(s.deleteDevice))
	mux.HandleFunc("POST /api/v1/devices/{id}/rotate-token", s.adminOnly(s.rotateToken))

	// Telemetry query
	mux.HandleFunc("GET /api/v1/devices/{id}/measurements", s.authed(s.listMeasurements))
	mux.HandleFunc("GET /api/v1/devices/{id}/aggregate", s.authed(s.listAggregate))

	// Alerts (SPEC §7/§8): list lịch sử, ack, SSE stream
	mux.HandleFunc("GET /api/v1/alerts", s.authed(s.handleListAlerts))
	mux.HandleFunc("PATCH /api/v1/alerts/{id}", s.adminOnly(s.handleAckAlert))
	// SSE: auth JWT header hoặc ?ticket= một lần (web EventSource — SPEC §8).
	// Route KHÔNG bọc authed vì handleAlertStream tự xác thực (ticket thay
	// header được); issue ticket vẫn bắt buộc JWT.
	mux.HandleFunc("GET /api/v1/alerts/stream", s.handleAlertStream)
	mux.HandleFunc("POST /api/v1/alerts/tickets", s.authed(s.handleIssueStreamTicket))

	// Internal: EMQX callbacks (SPEC §5) — không JWT, chỉ nằm trong compose network
	mux.HandleFunc("POST /internal/mqtt-auth", s.handleMqttAuth)

	mux.HandleFunc("POST /internal/mqtt-acl", s.handleMqttACL)
	mux.HandleFunc("POST /internal/mqtt-ingest", s.handleMqttIngest)
	return mux
}

// ---- middleware ----

type ctxKey int

const claimsKey ctxKey = 0

func (s *Server) authed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		claims, err := s.claimsFrom(r)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), claimsKey, claims)))
	}
}

func (s *Server) adminOnly(next http.HandlerFunc) http.HandlerFunc {
	return s.authed(func(w http.ResponseWriter, r *http.Request) {
		if claimsFrom(r).Role != "admin" {
			writeError(w, http.StatusForbidden, "admin required")
			return
		}
		next(w, r)
	})
}

func (s *Server) claimsFrom(r *http.Request) (auth.Claims, error) {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return auth.Claims{}, auth.ErrInvalidToken
	}
	return auth.VerifyJWT(s.jwtSecret, strings.TrimPrefix(h, "Bearer "))
}

func claimsFrom(r *http.Request) auth.Claims {
	c, _ := r.Context().Value(claimsKey).(auth.Claims)
	return c
}

// ---- devices ----

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	// Query PHẢI đi qua transaction có tenant ctx (SPEC §3): devices có policy
	// USING/WITH CHECK — query trực tiếp appDB không SET app.tenant_id sẽ fail-closed
	// (0 rows); app.tenant_id còn sót từ connection pooled trước cũng leak rows
	// tenant khác. Cùng lý do với listMeasurements bên dưới.
	type dev struct {
		ID        int64      `json:"id"`
		Name      string     `json:"name"`
		CreatedAt time.Time  `json:"created_at"`
		Status    string     `json:"status"`
		LastSeen  *time.Time `json:"last_seen"`
	}
	out := []dev{}
	err := withTenant(r.Context(), s.appDB, claimsFrom(r).TenantID, func(q queryer) error {
		// Bước 1: id của trang hiện tại (giữ nguyên thứ tự phân trang cũ).
		idRows, err := q.QueryContext(r.Context(),
			`SELECT id FROM devices ORDER BY id LIMIT $1 OFFSET $2`, limit, offset)
		if err != nil {
			return err
		}
		var deviceIDs []int64
		for idRows.Next() {
			var id int64
			if err := idRows.Scan(&id); err != nil {
				idRows.Close()
				return err
			}
			deviceIDs = append(deviceIDs, id)
		}
		if err := idRows.Err(); err != nil {
			idRows.Close()
			return err
		}
		idRows.Close()
		if len(deviceIDs) == 0 {
			return nil
		}
		// Bước 2: join telemetry — last_seen = max(ts) mới nhất của device.
		// KHÔNG thêm cột last_seen (yêu cầu): idx_measurements_lookup
		// (tenant_id, device_id, metric_key, ts DESC) phục vụ max(ts) theo
		// device_id; GROUP BY d.id giữ nguyên thứ tự và đủ 1 row/device kể cả
		// device chưa từng gửi telemetry (LEFT JOIN → NULL → "unknown").
		rows, err := q.QueryContext(r.Context(),
			`SELECT d.id, d.name, d.created_at, max(m.ts)
			 FROM devices d LEFT JOIN measurements m ON m.device_id = d.id
			 WHERE d.id = ANY($1)
			 GROUP BY d.id, d.name, d.created_at
			 ORDER BY d.id`, deviceIDs)
		if err != nil {
			return err
		}
		defer rows.Close()
		now := time.Now()
		for rows.Next() {
			var d dev
			if err := rows.Scan(&d.ID, &d.Name, &d.CreatedAt, &d.LastSeen); err == nil {
				d.Status = deriveStatus(d.LastSeen, now)
				out = append(out, d)
			}
		}
		return rows.Err()
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db error")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createDevice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeError(w, http.StatusBadRequest, "name required")
		return
	}
	claims := claimsFrom(r)
	token, err := auth.GenerateDeviceToken(cryptoRand{})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "token error")
		return
	}
	var id int64
	var createdAt time.Time
	// Device insert + token insert PHẢI cùng 1 transaction có tenant ctx:
	// insertDeviceToken chạy riêng appDB sẽ không SET app.tenant_id → policy
	// device_tokens WITH CHECK fail-closed (500), và device orphan nếu token
	// lỗi. Lỗi SQL nào (trùng name, v.v.) → 409 theo SPEC.
	err = withTenant(r.Context(), s.appDB, claims.TenantID, func(q queryer) error {
		if err := q.QueryRowContext(r.Context(),
			`INSERT INTO devices (tenant_id, name) VALUES ($1, $2) RETURNING id, created_at`,
			claims.TenantID, req.Name).Scan(&id, &createdAt); err != nil {
			return err
		}
		return insertDeviceToken(r.Context(), q, claims.TenantID, id, token)
	})
	if err != nil {
		writeError(w, http.StatusConflict, "device create failed (name conflict?)")
		return
	}
	// token plaintext chỉ trả đúng 1 lần (SPEC §4)
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "name": req.Name, "token": token, "created_at": createdAt})
}

func (s *Server) getDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r)
	if !ok {
		return
	}
	var name string
	var createdAt time.Time
	var lastSeen *time.Time
	err := withTenant(r.Context(), s.appDB, claimsFrom(r).TenantID, func(q queryer) error {
		return q.QueryRowContext(r.Context(),
			`SELECT name, created_at FROM devices WHERE id = $1`, id).Scan(&name, &createdAt)
	})
	if err != nil {
		writeError(w, http.StatusNotFound, "device not found")
		return
	}
	// last_seen = telemetry mới nhất (cùng nguồn với listDevices).
	_ = withTenant(r.Context(), s.appDB, claimsFrom(r).TenantID, func(q queryer) error {
		return q.QueryRowContext(r.Context(),
			`SELECT max(ts) FROM measurements WHERE device_id = $1`, id).Scan(&lastSeen)
	})
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "name": name, "created_at": createdAt,
		"status": deriveStatus(lastSeen, time.Now()), "last_seen": lastSeen})
}

func (s *Server) patchDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeError(w, http.StatusBadRequest, "name required")
		return
	}
	err := withTenant(r.Context(), s.appDB, claimsFrom(r).TenantID, func(q queryer) error {
		res, err := q.ExecContext(r.Context(), `UPDATE devices SET name = $1 WHERE id = $2`, req.Name, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
	if err != nil {
		writeError(w, http.StatusNotFound, "device not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "name": req.Name})
}

func (s *Server) deleteDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r)
	if !ok {
		return
	}
	err := withTenant(r.Context(), s.appDB, claimsFrom(r).TenantID, func(q queryer) error {
		res, err := q.ExecContext(r.Context(), `DELETE FROM devices WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
	if err != nil {
		writeError(w, http.StatusNotFound, "device not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) rotateToken(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r)
	if !ok {
		return
	}
	claims := claimsFrom(r)
	// device phải thuộc tenant (RLS check qua SELECT trước)
	var exists bool
	err := withTenant(r.Context(), s.appDB, claims.TenantID, func(q queryer) error {
		return q.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM devices WHERE id = $1)`, id).Scan(&exists)
	})
	if err != nil || !exists {
		writeError(w, http.StatusNotFound, "device not found")
		return
	}
	token, err := auth.GenerateDeviceToken(cryptoRand{})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "token error")
		return
	}
	err = withTenant(r.Context(), s.appDB, claims.TenantID, func(q queryer) error {
		// revoke hash hiện hữu
		if _, err := q.ExecContext(r.Context(),
			`UPDATE device_tokens SET revoked_at = now() WHERE device_id = $1 AND revoked_at IS NULL`, id); err != nil {
			return err
		}
		_, err := q.ExecContext(r.Context(),
			`INSERT INTO device_tokens (device_id, tenant_id, token_hash) VALUES ($1, $2, $3)`,
			id, claims.TenantID, auth.HashToken(token))
		return err
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "rotate failed")
		return
	}
	// Kick session đang mở của device (SPEC §4): token cũ đã revoked_at,
	// nhưng EMQX chỉ check authN lúc CONNECT — session cũ vẫn sống. Lỗi
	// kick KHÔNG fail request: token đã rotate thành công, device sai
	// credentials ở lần CONNECT kế tiếp; kick thất bại chỉ log.
	s.kickDeviceSession(r.Context(), id, claims.TenantID)
	writeJSON(w, http.StatusOK, map[string]any{"token": token})
}

// kickDeviceSession gọi EMQX API disconnect session theo username
// convention {tenant_id}:{device_id}. Không có client / EMQX lỗi → chỉ log.
func (s *Server) kickDeviceSession(ctx context.Context, deviceID, tenantID int64) {
	if s.emqx == nil {
		return
	}
	username := fmt.Sprintf("%d:%d", tenantID, deviceID)
	if err := s.emqx.KickByUsername(ctx, username); err != nil {
		log.Printf("rotate-token: emqx kick %s: %v", username, err)
	}
}

func insertDeviceToken(ctx context.Context, q queryer, tenantID, deviceID int64, token string) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO device_tokens (device_id, tenant_id, token_hash) VALUES ($1, $2, $3)`,
		deviceID, tenantID, auth.HashToken(token))
	return err
}

// ---- measurements ----

func (s *Server) listMeasurements(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r)
	if !ok {
		return
	}
	qry := r.URL.Query()
	limit, _ := strconv.Atoi(qry.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	// SPEC §5: raw measurements chỉ query được cửa sổ ≤90 ngày.
	fromT, toT, ok := parseTimeRange(w, r, rawMaxWindow)
	if !ok {
		return
	}
	args := []any{id, limit}
	where := "device_id = $1"
	args = append(args, toT)
	where += " AND ts <= $" + strconv.Itoa(len(args))
	args = append(args, fromT)
	where += " AND ts >= $" + strconv.Itoa(len(args))
	if mk := qry.Get("metric_key"); mk != "" {
		args = append(args, mk)
		where += " AND metric_key = $" + strconv.Itoa(len(args))
	}
	query := `SELECT ts, metric_key, value FROM measurements WHERE ` + where +
		` ORDER BY ts DESC LIMIT $2`
	// Query PHẢI đi qua transaction có tenant ctx (SPEC §3): measurements chỉ
	// có policy USING, không FORCE — query trực tiếp bằng appDB sẽ chạy với
	// app.tenant_id chưa set (fail-closed, 0 rows) hoặc tệ hơn nếu ctx lọt
	// từ connection trước vào pooled tx.
	type m struct {
		Ts        time.Time `json:"ts"`
		MetricKey string    `json:"metric_key"`
		Value     float64   `json:"value"`
	}
	out := []m{}
	err := withTenant(r.Context(), s.appDB, claimsFrom(r).TenantID, func(q queryer) error {
		rows, err := q.QueryContext(r.Context(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x m
			if err := rows.Scan(&x.Ts, &x.MetricKey, &x.Value); err == nil {
				out = append(out, x)
			}
		}
		return rows.Err()
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad query")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- helpers ----

// deviceOnlineWindow: device coi là online nếu telemetry (max ts) nằm trong
// cửa sổ này so với now(). Ngưỡng cố định theo v1 — Phase 2 (rule offline)
// sẽ có cửa sổ riêng per-rule; khi đó cân nhắc gom về config.
const deviceOnlineWindow = 5 * time.Minute

// deriveStatus suy ra trạng thái device từ last_seen (telemetry mới nhất):
//   - last_seen nil (chưa từng gửi telemetry) → "unknown"
//   - last_seen trong deviceOnlineWindow so với now → "online"
//   - còn lại → "offline"
//
// last_seen trong tương lai (device clock lệch) vẫn là "online" — miễn là
// chưa quá hạn so với now. Tách thuần để unit test không cần DB.
func deriveStatus(lastSeen *time.Time, now time.Time) string {
	if lastSeen == nil {
		return "unknown"
	}
	if now.Sub(*lastSeen) <= deviceOnlineWindow {
		return "online"
	}
	return "offline"
}

// parsePathID đọc {id} từ path. id rác (không phải số, <= 0) → 400 — cùng
// cách getDevice/listAggregate/ack alert đã làm. Bỏ qua error sẽ để id=0
// lọt xuống query và trả 404 sai ngữ nghĩa (bad input ≠ not found).
func parsePathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "bad id")
		return 0, false
	}
	return id, true
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// withTenant bọc db.InTx theo claims tenant.
func withTenant(ctx context.Context, db *sql.DB, tenantID int64, fn func(q queryer) error) error {
	return tenantTx(ctx, db, tenantID, fn)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
