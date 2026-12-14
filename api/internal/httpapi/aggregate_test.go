package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Unit test cho validate cửa sổ thời gian của GET /devices/{id}/measurements
// (≤90 ngày) và /aggregate (≤365 ngày) — SPEC §5. Các nhánh SQL/RLS được
// cover bởi integration suite (TestAggregateEndpoint, TestMeasurementsWindow).

func doGet(srv *Server, url string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, url, nil)
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	return w
}

func TestAggregateRouteRegistered(t *testing.T) {
	srv := &Server{jwtSecret: []byte("x"), jwtTTL: time.Hour}
	w := doGet(srv, "/api/v1/devices/1/aggregate?metric_key=temp")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (route phải tồn tại sau authed())", w.Code)
	}
}

func TestParseTimeRange(t *testing.T) {
	tests := []struct {
		name      string
		query     string
		maxWindow time.Duration
		wantOK    bool
	}{
		{"empty range defaults to max window", "", rawMaxWindow, true},
		{"90 days ok", "from=2026-09-15T00:00:00Z&to=2026-12-14T00:00:00Z", rawMaxWindow, true},
		{"91 days rejected", "from=2026-09-14T00:00:00Z&to=2026-12-14T00:00:00Z", rawMaxWindow, false},
		{"365 days ok for aggregate", "from=2025-12-14T00:00:00Z&to=2026-12-14T00:00:00Z", aggregateMaxWindow, true},
		{"366 days rejected", "from=2025-12-13T00:00:00Z&to=2026-12-14T00:00:00Z", aggregateMaxWindow, false},
		{"invalid from", "from=not-rfc3339", rawMaxWindow, false},
		{"invalid to", "to=not-rfc3339", rawMaxWindow, false},
		{"to before from", "from=2026-12-14T00:00:00Z&to=2026-12-01T00:00:00Z", rawMaxWindow, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/?"+tc.query, nil)
			w := httptest.NewRecorder()
			from, to, ok := parseTimeRange(w, req, tc.maxWindow)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (body %q)", ok, tc.wantOK, w.Body.String())
			}
			if !tc.wantOK && w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", w.Code)
			}
			if ok && to.Before(from) {
				t.Fatalf("to (%v) < from (%v)", to, from)
			}
		})
	}
}
