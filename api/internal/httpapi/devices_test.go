package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/haiphamtrung/iot-cms/api/internal/auth"
)

// Unit test middleware CRUD devices (SPEC §5): auth 401/403 trước khi chạm
// DB. Các nhánh SQL/RLS (list/create/patch/delete/rotate) cover bởi
// integration suite (TestDeviceCRUDEndToEnd).

// signToken ký JWT test bằng cùng secret với Server bên dưới.
func signToken(t *testing.T, tenantID int64, role string) string {
	t.Helper()
	tok, err := auth.SignJWT([]byte("unit-test-secret!!"), auth.Claims{Sub: 1, TenantID: tenantID, Role: role}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// newUnitServer Server không cần DB: các test dưới chỉ đi qua auth middleware
// nên handler không kịp chạy query (DB nil — chạm tới sẽ panic, chính là
// chứng minh auth chặn trước).
func newUnitServer() *Server {
	return &Server{jwtSecret: []byte("unit-test-secret!!"), jwtTTL: time.Hour, tickets: NewTicketStore()}
}

func doReq(srv *Server, method, url, body, token string) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, url, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, url, nil)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, r)
	return w
}

func TestDeviceRoutesRequireAuth(t *testing.T) {
	srv := newUnitServer()
	cases := []struct {
		method, url string
	}{
		{http.MethodGet, "/api/v1/devices"},
		{http.MethodPost, "/api/v1/devices"},
		{http.MethodGet, "/api/v1/devices/1"},
		{http.MethodPatch, "/api/v1/devices/1"},
		{http.MethodDelete, "/api/v1/devices/1"},
		{http.MethodPost, "/api/v1/devices/1/rotate-token"},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.url, func(t *testing.T) {
			if w := doReq(srv, c.method, c.url, "", ""); w.Code != http.StatusUnauthorized {
				t.Fatalf("no token: status = %d, want 401 (body %s)", w.Code, w.Body.String())
			}
			if w := doReq(srv, c.method, c.url, "", "not-a-jwt"); w.Code != http.StatusUnauthorized {
				t.Fatalf("bad token: status = %d, want 401", w.Code)
			}
		})
	}
}

func TestDeviceWriteRoutesAdminOnly(t *testing.T) {
	srv := newUnitServer()
	// GET đi qua authed() — token hợp lệ thì handler chạy (chạm DB nil) nên
	// unit test chỉ kiểm tra 401/403 ở tầng write route (adminOnly).
	cases := []struct {
		method, url string
	}{
		{http.MethodPost, "/api/v1/devices"},
		{http.MethodPatch, "/api/v1/devices/1"},
		{http.MethodDelete, "/api/v1/devices/1"},
		{http.MethodPost, "/api/v1/devices/1/rotate-token"},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.url, func(t *testing.T) {
			// role viewer (không phải admin) → 403, KHÔNG chạm DB.
			tok := signToken(t, 1, "viewer")
			if w := doReq(srv, c.method, c.url, `{"name":"x"}`, tok); w.Code != http.StatusForbidden {
				t.Fatalf("non-admin: status = %d, want 403 (body %s)", w.Code, w.Body.String())
			}
		})
	}
}

func TestDeviceRoutesRegistered(t *testing.T) {
	// Route POST/PATCH/DELETE/rotate phải đi qua adminOnly trước khi chạm
	// DB: token admin hợp lệ sẽ lọt vào handler (DB nil) — không assert được
	// status, nên kiểm tra đường 401 thay thế: xoá header auth.
	srv := newUnitServer()
	if w := doReq(srv, http.MethodPost, "/api/v1/devices", `{"name":"x"}`, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (route phải tồn tại sau adminOnly())", w.Code)
	}
}

// TestBadDeviceIDReturns400: id trong path rác (không phải số dương) phải
// trả 400 TRƯỚC khi chạm DB — không được để id=0 lọt xuống query trả 404
// sai ngữ nghĩa. Server DB nil: nếu handler chạm DB sẽ panic, nên 400 là
// chứng minh parsePathID chặn sớm.
func TestBadDeviceIDReturns400(t *testing.T) {
	srv := newUnitServer()
	adminTok := signToken(t, 1, "admin")
	cases := []struct {
		method, url string
	}{
		{http.MethodGet, "/api/v1/devices/abc"},
		{http.MethodGet, "/api/v1/devices/0"},
		{http.MethodGet, "/api/v1/devices/-3"},
		{http.MethodGet, "/api/v1/devices/99999999999999999999"}, // overflow
		{http.MethodPatch, "/api/v1/devices/abc"},
		{http.MethodDelete, "/api/v1/devices/abc"},
		{http.MethodPost, "/api/v1/devices/abc/rotate-token"},
		{http.MethodGet, "/api/v1/devices/abc/measurements"},
		{http.MethodGet, "/api/v1/devices/abc/aggregate"},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.url, func(t *testing.T) {
			w := doReq(srv, c.method, c.url, `{"name":"x"}`, adminTok)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %s)", w.Code, w.Body.String())
			}
		})
	}
}

// TestAlertListRouteRegistered: GET /api/v1/alerts phải đi qua authed
// middleware — không token → 401 (route tồn tại, chạm DB sẽ panic nên đây
// là đường verify duy nhất ở unit level).
func TestAlertListRouteRegistered(t *testing.T) {
	srv := newUnitServer()
	if w := doReq(srv, http.MethodGet, "/api/v1/alerts", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
}

// ---- deriveStatus (SPEC §5 status device) ----

// TestDeriveStatus: cửa sổ online 5 phút quanh last_seen; nil → unknown;
// last_seen tương lai (clock lệch) vẫn online. Thuần — không cần DB.
func TestDeriveStatus(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name     string
		lastSeen *time.Time
		want     string
	}{
		{"nil unknown", nil, "unknown"},
		{"vừa gửi online", ptrTime(now), "online"},
		{"đúng 5 phút online", ptrTime(now.Add(-5 * time.Minute)), "online"},
		{"hơi quá 5 phút offline", ptrTime(now.Add(-5*time.Minute - time.Second)), "offline"},
		{"rất lâu offline", ptrTime(now.Add(-48 * time.Hour)), "offline"},
		{"tương lai vẫn online", ptrTime(now.Add(10 * time.Minute)), "online"},
	}
	for _, c := range cases {
		if got := deriveStatus(c.lastSeen, now); got != c.want {
			t.Errorf("%s: deriveStatus = %q, want %q", c.name, got, c.want)
		}
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
