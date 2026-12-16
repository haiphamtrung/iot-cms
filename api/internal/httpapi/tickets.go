package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/haiphamtrung/iot-cms/api/internal/auth"
)

// ---- Ticket auth cho SSE (SPEC §8) ----
//
// EventSource của web không set được header Authorization nên không gửi JWT
// được. Thay vì cho phép JWT thật qua query param (lọt access log/Referer),
// cấp ticket ngẫu nhiên 256-bit, TTL ngắn (30s), single-use:
//
//	POST /api/v1/alerts/tickets (JWT qua header) → {ticket, expires_at}
//	GET  /api/v1/alerts/stream?ticket=...              → SSE
//
// Ticket lọt access log cũng vô hại: hết hạn sau 30s và dùng 1 lần.
// Store in-memory theo đúng giả định 1-process của Hub (SPEC §8): scale ngang
// cần Redis chung — lúc đó ticket cũng phải nằm chung store.

const ticketTTL = 30 * time.Second

type ticket struct {
	claims    auth.Claims
	expiresAt time.Time
}

// TicketStore map token → ticket, in-memory + mutex (SSE 1 process như Hub).
type TicketStore struct {
	mu    sync.Mutex
	m     map[string]ticket
	ttl   time.Duration
	nowFn func() time.Time // hook test — zero value = time.Now
}

func NewTicketStore() *TicketStore {
	return &TicketStore{m: map[string]ticket{}, ttl: ticketTTL}
}

// Issue phát hành ticket mới map claims; trả token hex + expiry.
func (s *TicketStore) Issue(claims auth.Claims) (token string, expiresAt time.Time) {
	b := make([]byte, 32) // 256-bit
	if _, err := rand.Read(b); err != nil {
		panic("tickets: rand.Read: " + err.Error())
	}
	token = hex.EncodeToString(b)
	now := time.Now
	if s.nowFn != nil {
		now = s.nowFn
	}
	expiresAt = now().Add(s.ttl)
	s.mu.Lock()
	s.m[token] = ticket{claims: claims, expiresAt: expiresAt}
	s.mu.Unlock()
	return token, expiresAt
}

// Consume xác thực + tiêu huỷ ticket (single-use: consume lần 2 = ok=false).
// Trả claims map với ticket. Ticket hết TTL cũng bị xoá khỏi store.
func (s *TicketStore) Consume(token string) (auth.Claims, bool) {
	now := time.Now
	if s.nowFn != nil {
		now = s.nowFn
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.m[token]
	delete(s.m, token) // dù hợp lệ hay hết hạn đều xoá — single-use + tự dọn
	if !ok || now().After(t.expiresAt) {
		return auth.Claims{}, false
	}
	return t.claims, true
}

// Len là số ticket đang chờ dùng (kể cả chưa hết hạn) — test/observability.
func (s *TicketStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.m)
}

// ---- handlers ----

// handleIssueStreamTicket: POST /api/v1/alerts/tickets — authed bằng
// JWT header (authed middleware), trả {ticket, expires_at} RFC3339.
func (s *Server) handleIssueStreamTicket(w http.ResponseWriter, r *http.Request) {
	token, expiresAt := s.tickets.Issue(claimsFrom(r))
	writeJSON(w, http.StatusOK, map[string]any{
		"ticket":     token,
		"expires_at": expiresAt,
	})
}

// streamClaims trả claims cho 1 request SSE: JWT header (client native có
// thể gửi) HOẶC query param ?ticket= (web EventSource). Ticket ưu tiên trước
// header; cả hai thiếu/sai → ok=false.
func (s *Server) streamClaims(r *http.Request) (auth.Claims, bool) {
	if tk := r.URL.Query().Get("ticket"); tk != "" {
		return s.tickets.Consume(tk)
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		if claims, err := auth.VerifyJWT(s.jwtSecret, strings.TrimPrefix(h, "Bearer ")); err == nil {
			return claims, true
		}
	}
	return auth.Claims{}, false
}
