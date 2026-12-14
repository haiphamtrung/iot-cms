package httpapi

import (
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// SPEC §5: raw measurements query ≤90 ngày; continuous aggregate ≤365 ngày.
const (
	rawMaxWindow       = 90 * 24 * time.Hour
	aggregateMaxWindow = 365 * 24 * time.Hour
)

// parseTimeRange đọc from/to (RFC3339) từ query và enforce cửa sổ tối đa
// maxWindow. to rỗng ⇒ now(); from rỗng ⇒ to-maxWindow.
// Ghi 400 và trả ok=false khi sai format, to<from, hoặc cửa sổ vượt max.
func parseTimeRange(w http.ResponseWriter, r *http.Request, maxWindow time.Duration) (from, to time.Time, ok bool) {
	qry := r.URL.Query()
	now := time.Now()
	to = now
	if v := qry.Get("to"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid to (RFC3339 required)")
			return from, to, false
		}
		to = t
	}
	if v := qry.Get("from"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid from (RFC3339 required)")
			return from, to, false
		}
		from = t
	} else {
		from = to.Add(-maxWindow)
	}
	if to.Before(from) {
		writeError(w, http.StatusBadRequest, "to must be >= from")
		return from, to, false
	}
	if to.Sub(from) > maxWindow {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("window exceeds %d days", int(maxWindow.Hours()/24)))
		return from, to, false
	}
	return from, to, true
}

// listAggregate: GET /api/v1/devices/{id}/aggregate?metric_key=&from=&to=&interval=1h
// Query continuous aggregate measurements_1h qua tenant ctx — view không có
// policy riêng; RLS lọc qua bảng cơ sở measurements (SPEC §3).
// v1 chỉ hỗ trợ interval=1h (bucket duy nhất của CAggregate, migration 0004).
func (s *Server) listAggregate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return
	}
	qry := r.URL.Query()
	if iv := qry.Get("interval"); iv != "" && iv != "1h" {
		writeError(w, http.StatusBadRequest, "interval must be 1h")
		return
	}
	from, to, ok := parseTimeRange(w, r, aggregateMaxWindow)
	if !ok {
		return
	}
	args := []any{id, to, from}
	where := "device_id = $1 AND bucket >= $3 AND bucket < $2"
	if mk := qry.Get("metric_key"); mk != "" {
		args = append(args, mk)
		where += " AND metric_key = $" + strconv.Itoa(len(args))
	}
	query := `SELECT bucket, avg_value, min_value, max_value, n FROM measurements_1h WHERE ` +
		where + ` ORDER BY bucket ASC`
	type b struct {
		Bucket   time.Time `json:"bucket"`
		AvgValue float64   `json:"avg_value"`
		MinValue float64   `json:"min_value"`
		MaxValue float64   `json:"max_value"`
		N        int64     `json:"n"`
	}
	out := []b{}
	err = withTenant(r.Context(), s.appDB, claimsFrom(r).TenantID, func(q queryer) error {
		rows, err := q.QueryContext(r.Context(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x b
			if err := rows.Scan(&x.Bucket, &x.AvgValue, &x.MinValue, &x.MaxValue, &x.N); err == nil {
				out = append(out, x)
			}
		}
		return rows.Err()
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "aggregate query failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}
