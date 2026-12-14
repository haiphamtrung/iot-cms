// Package auth: JWT users + device token hash + MQTT credential verify.
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"
)

// ---- JWT HS256 (không lấy dependency ngoài stdlib để giữ skeleton gọn) ----

type Claims struct {
	Sub      int64  `json:"sub"`
	TenantID int64  `json:"tenant_id"`
	Role     string `json:"role"`
	Exp      int64  `json:"exp"`
}

func SignJWT(secret []byte, c Claims, ttl time.Duration) (string, error) {
	c.Exp = time.Now().Add(ttl).Unix()
	hdr, err := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	h := b64url(hdr) + "." + b64url(payload)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(h))
	return h + "." + b64url(mac.Sum(nil)), nil
}

var ErrInvalidToken = errors.New("auth: invalid token")

func VerifyJWT(secret []byte, token string) (Claims, error) {
	parts := split3(token)
	if len(parts) != 3 {
		return Claims{}, ErrInvalidToken
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	expected := mac.Sum(nil)
	got, err := unB64url(parts[2])
	if err != nil || !hmac.Equal(expected, got) {
		return Claims{}, ErrInvalidToken
	}
	var c Claims
	if err := json.Unmarshal(mustUnB64url(parts[1]), &c); err != nil {
		return Claims{}, ErrInvalidToken
	}
	if c.Exp < time.Now().Unix() {
		return Claims{}, ErrInvalidToken
	}
	if c.Role != "admin" && c.Role != "viewer" {
		return Claims{}, ErrInvalidToken
	}
	return c, nil
}

func b64url(b []byte) string {
	const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	var out []byte
	var buf uint64
	bits := uint(0)
	for _, v := range b {
		buf = buf<<8 | uint64(v)
		bits += 8
		for bits >= 6 {
			bits -= 6
			out = append(out, alpha[(buf>>bits)&0x3F])
		}
	}
	if bits > 0 {
		out = append(out, alpha[(buf<<(6-bits))&0x3F])
	}
	return string(out)
}

func unB64url(s string) ([]byte, error) {
	const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	rev := map[byte]int{}
	for i := 0; i < len(alpha); i++ {
		rev[alpha[i]] = i
	}
	var out []byte
	var buf uint64
	bits := uint(0)
	for i := 0; i < len(s); i++ {
		v, ok := rev[s[i]]
		if !ok {
			return nil, fmt.Errorf("bad b64url char")
		}
		buf = buf<<6 | uint64(v)
		bits += 6
		for bits >= 8 {
			bits -= 8
			out = append(out, byte((buf>>bits)&0xFF))
		}
	}
	return out, nil
}

func mustUnB64url(s string) []byte { b, _ := unB64url(s); return b }

func split3(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// ---- Device token ----

func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// GenerateDeviceToken: 32 random bytes hex. Dùng crypto/rand.
func GenerateDeviceToken(rand io.Reader) (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand, b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ParseDeviceUsername: "tenant_id:device_id" -> (tenant, device, err).
func ParseDeviceUsername(username string) (int64, int64, error) {
	i := indexOf(username, ':')
	if i <= 0 || i == len(username)-1 {
		return 0, 0, errors.New("auth: device username must be {tenant_id}:{device_id}")
	}
	t, err := strconv.ParseInt(username[:i], 10, 64)
	if err != nil || t <= 0 {
		return 0, 0, errors.New("auth: bad tenant_id in username")
	}
	d, err := strconv.ParseInt(username[i+1:], 10, 64)
	if err != nil || d <= 0 {
		return 0, 0, errors.New("auth: bad device_id in username")
	}
	return t, d, nil
}

// Constant-time compare cho token đã hash.
func HashEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func indexOf(s string, ch byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == ch {
			return i
		}
	}
	return -1
}
