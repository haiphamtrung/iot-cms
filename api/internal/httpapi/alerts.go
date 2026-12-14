package httpapi

import (
	"database/sql"
	"net/http"
	"strconv"
)

// ---- alerts (SPEC §7: alert_events fire/resolve/ack) ----

// handleAckAlert: PATCH /api/v1/alerts/{id} — đánh dấu đã đọc (ack) 1 alert
// event. Chỉ admin. UPDATE theo tenant ctx (RLS) nên event của tenant khác
// tự nhiên không thấy -> 404. Ack idempotent: ack lại vẫn 200 (no-op).
func (s *Server) handleAckAlert(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var ackedAt string
	var ackedBy int64
	err := withTenant(r.Context(), s.appDB, claimsFrom(r).TenantID, func(q queryer) error {
		res, err := q.ExecContext(r.Context(),
			`UPDATE alert_events
			    SET acknowledged_by = $1, acknowledged_at = now()
			  WHERE id = $2 AND (acknowledged_at IS NULL OR acknowledged_at < now())`,
			claimsFrom(r).Sub, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return q.QueryRowContext(r.Context(),
			`SELECT acknowledged_at::text, acknowledged_by FROM alert_events WHERE id = $1`,
			id).Scan(&ackedAt, &ackedBy)
	})
	if err != nil {
		if err == sql.ErrNoRows {
			writeError(w, http.StatusNotFound, "alert not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "db error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":              id,
		"acknowledged_by": ackedBy,
		"acknowledged_at": ackedAt,
	})
}
