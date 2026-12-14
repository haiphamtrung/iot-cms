package httpapi

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	"github.com/haiphamtrung/iot-cms/api/internal/auth"
)

// POST /api/v1/auth/login {email, password} -> {token, expires_at} (SPEC §5)
//
// Login query users TRƯỚC khi có tenant context; users có RLS nên query này
// đi qua ownerDB (role owner, không SET tenant) — chỉ đúng 1 SELECT theo email.
// Email unique toàn cục nên không ambiguity.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Email == "" || req.Password == "" {
		writeError(w, http.StatusBadRequest, "email/password required")
		return
	}
	var (
		uid, tid   int64
		hash, role string
	)
	err := s.ownerDB.QueryRowContext(r.Context(),
		`SELECT id, tenant_id, password_hash, role FROM users WHERE email = $1`, req.Email).
		Scan(&uid, &tid, &hash, &role)
	if err == sql.ErrNoRows || !auth.HashEqual(hash, auth.HashToken(req.Password)) {
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db error")
		return
	}
	tok, err := auth.SignJWT(s.jwtSecret, auth.Claims{Sub: uid, TenantID: tid, Role: role}, s.jwtTTL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "token error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      tok,
		"expires_at": time.Now().Add(s.jwtTTL).UTC().Format(time.RFC3339),
	})
}
