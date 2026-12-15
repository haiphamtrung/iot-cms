package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ---- alerts (SPEC §7: alert_events fire/resolve/ack) ----

// pgErrorInfo bắt lỗi Postgres (driver lib/pq) để phân loại lỗi FK —
// tách riêng tránh import pq trực tiếp trong file này.
type pgErrorInfo interface{ Code() string }

// handleAckAlert: PATCH /api/v1/alerts/{id} — đánh dấu đã đọc (ack) 1 alert
// event. Chỉ admin. UPDATE theo tenant ctx (RLS) nên event của tenant khác
// tự nhiên không thấy -> 404.
//
// Ack BẤT BIẾN: ack đầu tiên thắng, không ghi đè. Ack lại event đã ack
// -> 409 Conflict kèm acknowledged_by/acknowledged_at hiện tại (giữ dấu
// vết người ack đầu — SPEC §7).
func (s *Server) handleAckAlert(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	// Sentinel điều khiển nhánh sau withTenant (không phân biệt được ErrNoRows
	// của UPDATE vs SELECT khi gộp chung).
	errConflict := errors.New("already acknowledged")
	var (
		ackedAt string
		ackedBy int64
	)
	err = withTenant(r.Context(), s.appDB, claimsFrom(r).TenantID, func(q queryer) error {
		res, err := q.ExecContext(r.Context(),
			`UPDATE alert_events
			    SET acknowledged_by = $1, acknowledged_at = now()
			    WHERE id = $2 AND acknowledged_at IS NULL`,
			claimsFrom(r).Sub, id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n > 0 {
			return q.QueryRowContext(r.Context(),
				`SELECT acknowledged_at::text, acknowledged_by FROM alert_events WHERE id = $1`,
				id).Scan(&ackedAt, &ackedBy)
		}
		// 0 rows: event không tồn tại / không thuộc tenant / đã ack rồi.
		// SELECT trước để phân biệt 404 vs 409 (RLS: tenant khác không thấy row).
		err = q.QueryRowContext(r.Context(),
			`SELECT acknowledged_at::text, acknowledged_by FROM alert_events WHERE id = $1`,
			id).Scan(&ackedAt, &ackedBy)
		if err != nil {
			return sql.ErrNoRows
		}
		return errConflict
	})
	if err != nil {
		switch {
		case errors.Is(err, errConflict):
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":           "already acknowledged",
				"id":              id,
				"acknowledged_by": ackedBy,
				"acknowledged_at": ackedAt,
			})
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "alert not found")
		case isForeignKeyViolation(err):
			// acknowledged_by REFERENCES users(id) — JWT còn hạn nhưng user đã bị
			// xóa khỏi DB: 409 thay vì 500 từ FK violation.
			writeError(w, http.StatusConflict, "acknowledging user no longer exists")
		default:
			writeError(w, http.StatusInternalServerError, "db error")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":              id,
		"acknowledged_by": ackedBy,
		"acknowledged_at": ackedAt,
	})
}

// isForeignKeyViolation: lỗi SQLSTATE 23503 (foreign_key_violation).
func isForeignKeyViolation(err error) bool {
	var pg pgErrorInfo
	if errors.As(err, &pg) {
		return pg.Code() == "23503"
	}
	return false
}

// ---- list alerts (SPEC Phase 2: alert history API) ----

// handleListAlerts: GET /api/v1/alerts?limit=&offset=&resolved=&from=&to= —
// lịch sử alert_events của tenant hiện tại, mới nhất trước.
//   - limit: mặc định 50, tối đa 200; offset >= 0.
//   - resolved: "true"/"false" lọc theo resolved_at IS (NOT) NULL; bỏ qua = tất cả.
//   - from/to: RFC3339, lọc fired_at >= from / < to; từ/to không hợp lệ → 400.
//
// Chỉ đọc → authed (mọi role), query qua vớiTenant nên RLS cô lập tenant.
func (s *Server) handleListAlerts(w http.ResponseWriter, r *http.Request) {
	qry := r.URL.Query()
	limit, _ := strconv.Atoi(qry.Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset, _ := strconv.Atoi(qry.Get("offset"))
	if offset < 0 {
		offset = 0
	}

	// resolved filter: "" = tất cả, "true"/"false" = lọc.
	var resolved sql.NullBool
	switch strings.ToLower(qry.Get("resolved")) {
	case "":
	case "true", "1":
		resolved = sql.NullBool{Bool: true, Valid: true}
	case "false", "0":
		resolved = sql.NullBool{Bool: false, Valid: true}
	default:
		writeError(w, http.StatusBadRequest, "invalid resolved (want true|false)")
		return
	}

	// from/to RFC3339 (từ chối giá trị rác giống parseTimeRange của telemetry).
	var from, to *time.Time
	for _, kv := range []struct {
		raw string
		dst **time.Time
	}{{qry.Get("from"), &from}, {qry.Get("to"), &to}} {
		if kv.raw == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, kv.raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid from/to (want RFC3339)")
			return
		}
		*kv.dst = &t
	}
	if from != nil && to != nil && to.Before(*from) {
		writeError(w, http.StatusBadRequest, "invalid range: to < from")
		return
	}

	// Args: $1 limit, $2 offset, rồi from/to nếu có. WHERE dựng bằng
	// placeholder số thứ tự, không concat giá trị người dùng vào SQL.
	type alertRow struct {
		ID             int64   `json:"id"`
		RuleID         int64   `json:"rule_id"`
		DeviceID       int64   `json:"device_id"`
		MetricKey      string  `json:"metric_key"`
		Value          float64 `json:"value"`
		Threshold      float64 `json:"threshold"`
		Severity       string  `json:"severity"`
		FiredAt        string  `json:"fired_at"`
		ResolvedAt     *string `json:"resolved_at"`
		AcknowledgedBy *int64  `json:"acknowledged_by"`
		AcknowledgedAt *string `json:"acknowledged_at"`
	}

	args := []any{limit, offset}
	where := []string{"TRUE"}
	if resolved.Valid {
		if resolved.Bool {
			where = append(where, "resolved_at IS NOT NULL")
		} else {
			where = append(where, "resolved_at IS NULL")
		}
	}
	if from != nil {
		where = append(where, fmt.Sprintf("fired_at >= $%d", len(args)+1))
		args = append(args, *from)
	}
	if to != nil {
		where = append(where, fmt.Sprintf("fired_at < $%d", len(args)+1))
		args = append(args, *to)
	}

	query := `SELECT id, rule_id, device_id, metric_key, value, threshold, severity,
		        fired_at::text, resolved_at::text, acknowledged_by, acknowledged_at::text
		    FROM alert_events
		    WHERE ` + strings.Join(where, " AND ") + `
		    ORDER BY fired_at DESC, id DESC
		    LIMIT $1 OFFSET $2`

	// withTenant commit khi fn trả nil — với read-only query thì đọc hết
	// rows TRONG fn (rows chết theo tx).
	out := []alertRow{}
	if err := withTenant(r.Context(), s.appDB, claimsFrom(r).TenantID, func(q queryer) error {
		rows, qErr := q.QueryContext(r.Context(), query, args...)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var (
				a          alertRow
				resolvedAt sql.NullString
				ackedBy    sql.NullInt64
				ackedAt    sql.NullString
			)
			if err := rows.Scan(&a.ID, &a.RuleID, &a.DeviceID, &a.MetricKey, &a.Value,
				&a.Threshold, &a.Severity, &a.FiredAt, &resolvedAt, &ackedBy, &ackedAt); err != nil {
				return err
			}
			if resolvedAt.Valid {
				s := resolvedAt.String
				a.ResolvedAt = &s
			}
			if ackedBy.Valid {
				v := ackedBy.Int64
				a.AcknowledgedBy = &v
			}
			if ackedAt.Valid {
				s := ackedAt.String
				a.AcknowledgedAt = &s
			}
			out = append(out, a)
		}
		return rows.Err()
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "db error")
		return
	}

	writeJSON(w, http.StatusOK, out)
}

// handleAlertStream: GET /api/v1/alerts/stream — SSE stream alert realtime per
// tenant (SPEC §8). Xác thực: JWT header HOẶC ?ticket= one-time (web
// EventSource không set được header — xem tickets.go). Route không bọc
// authed vì ticket là đường xác thực thứ hai.
func (s *Server) handleAlertStream(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.streamClaims(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	flusher, isFlusher := w.(http.Flusher)
	if !isFlusher {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Subscribe TRƯỚC WriteHeader: client nhận headers là fire được ingest
	// ngay — nếu Subscribe sau, event đầu có thể publish trước khi sub
	// kịp đăng ký và bị mất.
	events, unsub := s.hub.Subscribe(claims.TenantID)
	defer unsub()

	w.WriteHeader(http.StatusOK)

	ctx := r.Context()
	// heartbeat mỗi 30s để giữ connection qua proxy/LB
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fmt.Fprint(w, ": heartbeat\n\n")
			flusher.Flush()
		case ev, ok := <-events:
			if !ok {
				return
			}
			data, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: alert\nid: %d\ndata: %s\n\n", ev.ID, data)
			flusher.Flush()
		}
	}
}
