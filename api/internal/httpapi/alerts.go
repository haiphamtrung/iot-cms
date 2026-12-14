package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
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

// handleAlertStream: GET /api/v1/alerts/stream — SSE stream alert realtime per
// tenant (SPEC §8). JWT auth qua authed middleware. Server giữ connection,
// Hub push event khi Engine fire alert. Không dùng polling DB.

// handleAlertStream: GET /api/v1/alerts/stream — SSE stream alert realtime per
// tenant (SPEC §8). JWT auth qua authed middleware. Server giữ connection,
// Hub push event khi Engine fire alert.
func (s *Server) handleAlertStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	events, unsub := s.hub.Subscribe(claimsFrom(r).TenantID)
	defer unsub()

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
