package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/haiphamtrung/iot-cms/api/internal/alert"
	"github.com/haiphamtrung/iot-cms/api/internal/auth"
)

// Unit test ticket auth SSE (SPEC §8): TicketStore issue/consume + route
// /alerts/tickets + /alerts/stream chấp nhận ?ticket= một lần.
//
// SSE trong httptest.NewRecorder: handler loop vô hạn nên request phải có
// ctx cancel ngay — handler subscribe Hub rồi thoát ở nhánh ctx.Done, không
// block test.

func newTicketServer() *Server {
	srv := newUnitServer()
	srv.hub = alert.NewHub()
	return srv
}

func TestTicketStoreIssueConsume(t *testing.T) {
	now := time.Unix(0, 0)
	st := &TicketStore{m: map[string]ticket{}, ttl: ticketTTL, nowFn: func() time.Time { return now }}

	tok, exp := st.Issue(auth.Claims{Sub: 7, TenantID: 42, Role: "viewer"})
	if len(tok) != 64 { // 32 bytes hex
		t.Fatalf("ticket len = %d, want 64 hex chars", len(tok))
	}
	if !exp.Equal(now.Add(30 * time.Second)) {
		t.Fatalf("expires = %v, want now+30s", exp)
	}
	if st.Len() != 1 {
		t.Fatalf("Len = %d, want 1", st.Len())
	}

	// consume lần 1: ok + đúng claims
	c, ok := st.Consume(tok)
	if !ok {
		t.Fatal("consume 1st: !ok")
	}
	if c.Sub != 7 || c.TenantID != 42 || c.Role != "viewer" {
		t.Fatalf("claims = %+v, want sub=7 tenant=42 role=viewer", c)
	}
	// consume lần 2: single-use → fail
	if _, ok := st.Consume(tok); ok {
		t.Fatal("consume 2nd: ok, want single-use reject")
	}
	if st.Len() != 0 {
		t.Fatalf("Len = %d after consume, want 0", st.Len())
	}
	// token vô căn
	if _, ok := st.Consume("deadbeef"); ok {
		t.Fatal("consume unknown token: ok, want false")
	}
}

func TestTicketStoreExpired(t *testing.T) {
	now := time.Unix(0, 0)
	st := &TicketStore{m: map[string]ticket{}, ttl: ticketTTL, nowFn: func() time.Time { return now }}
	tok, _ := st.Issue(auth.Claims{Sub: 1, TenantID: 1, Role: "admin"})

	now = now.Add(31 * time.Second) // qua TTL
	if _, ok := st.Consume(tok); ok {
		t.Fatal("consume expired: ok, want false")
	}
	if st.Len() != 0 {
		t.Fatalf("Len = %d after expired consume, want 0 (tự dọn)", st.Len())
	}
}

func TestIssueStreamTicketRouteAuth(t *testing.T) {
	srv := newTicketServer()
	// không token / token rác → 401 (authed middleware chặn trước handler)
	if w := doReq(srv, http.MethodPost, "/api/v1/alerts/tickets", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", w.Code)
	}
	if w := doReq(srv, http.MethodPost, "/api/v1/alerts/tickets", "", "not-a-jwt"); w.Code != http.StatusUnauthorized {
		t.Fatalf("bad token: status = %d, want 401", w.Code)
	}
	// token hợp lệ → 200 + ticket + expires_at
	tok := signToken(t, 9, "viewer")
	w := doReq(srv, http.MethodPost, "/api/v1/alerts/tickets", "", tok)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var out struct {
		Ticket    string    `json:"ticket"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Ticket) != 64 {
		t.Fatalf("ticket len = %d, want 64", len(out.Ticket))
	}
	if out.ExpiresAt.IsZero() {
		t.Fatal("expires_at zero")
	}
	if srv.tickets.Len() != 1 {
		t.Fatalf("store len = %d, want 1", srv.tickets.Len())
	}
}

func TestStreamRouteTicketAuth(t *testing.T) {
	srv := newTicketServer()

	streamReq := func(url string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, url, nil)
		// ctx cancel ngay: handler thoát sau khi subscribe, không block
		ctx, cancel := context.WithCancel(r.Context())
		cancel() // cancel ngay: handler thoát sau subscribe, không block test
		r = r.WithContext(ctx)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, r)
		return w
	}

	// không token, không ticket → 401
	if w := streamReq("/api/v1/alerts/stream", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("no auth: status = %d, want 401", w.Code)
	}
	// ticket sai → 401
	if w := streamReq("/api/v1/alerts/stream?ticket=deadbeef", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("bad ticket: status = %d, want 401", w.Code)
	}
	// JWT header vẫn chạy như cũ (client native) → 200 text/event-stream
	tok := signToken(t, 3, "viewer")
	w := streamReq("/api/v1/alerts/stream", map[string]string{"Authorization": "Bearer " + tok})
	if w.Code != http.StatusOK {
		t.Fatalf("jwt header: status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	// ticket hợp lệ → 200; dùng lại ticket đó → 401 (single-use)
	tt, _ := srv.tickets.Issue(auth.Claims{Sub: 3, TenantID: 5, Role: "admin"})
	if w := streamReq("/api/v1/alerts/stream?ticket="+tt, nil); w.Code != http.StatusOK {
		t.Fatalf("ticket: status = %d, want 200", w.Code)
	}
	if w := streamReq("/api/v1/alerts/stream?ticket="+tt, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("ticket reuse: status = %d, want 401", w.Code)
	}
}
