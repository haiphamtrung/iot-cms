package auth

import (
	"strings"
	"testing"
	"time"
)

func TestJWTSignVerify(t *testing.T) {
	secret := []byte("test-secret-1234567890")
	c := Claims{Sub: 42, TenantID: 7, Role: "admin"}
	tok, err := SignJWT(secret, c, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyJWT(secret, tok)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sub != 42 || got.TenantID != 7 || got.Role != "admin" {
		t.Fatalf("claims mismatch: %+v", got)
	}
	// sai secret
	if _, err := VerifyJWT([]byte("wrong"), tok); err == nil {
		t.Fatal("expected invalid token with wrong secret")
	}
	// hết hạn
	expTok, _ := SignJWT(secret, c, -time.Minute)
	if _, err := VerifyJWT(secret, expTok); err == nil {
		t.Fatal("expected expired token rejected")
	}
	// role lạ
	bad := Claims{Sub: 1, TenantID: 1, Role: "root"}
	badTok, _ := SignJWT(secret, bad, time.Hour)
	if _, err := VerifyJWT(secret, badTok); err == nil {
		t.Fatal("expected unknown role rejected")
	}
}

func TestParseDeviceUsername(t *testing.T) {
	cases := []struct {
		in   string
		ok   bool
		ten  int64
		dev  int64
	}{
		{"1:2", true, 1, 2},
		{"12345:67890", true, 12345, 67890},
		{"1", false, 0, 0},
		{":2", false, 0, 0},
		{"1:", false, 0, 0},
		{"a:b", false, 0, 0},
		{"0:2", false, 0, 0},
		{"1:0", false, 0, 0},
		{"", false, 0, 0},
	}
	for _, c := range cases {
		tent, dev, err := ParseDeviceUsername(c.in)
		if c.ok != (err == nil) {
			t.Errorf("%q: err=%v want ok=%v", c.in, err, c.ok)
			continue
		}
		if c.ok && (tent != c.ten || dev != c.dev) {
			t.Errorf("%q: got %d:%d want %d:%d", c.in, tent, dev, c.ten, c.dev)
		}
	}
}

func TestHashToken(t *testing.T) {
	h := HashToken("abc")
	if len(h) != 64 || strings.ContainsAny(h, "ABC") {
		t.Fatalf("unexpected hash %q", h)
	}
	if h != HashToken("abc") {
		t.Fatal("hash not deterministic")
	}
	if HashToken("abc") == HashToken("abd") {
		t.Fatal("collision")
	}
}

func TestGenerateDeviceToken(t *testing.T) {
	a, err := GenerateDeviceToken(strings.NewReader(strings.Repeat("x", 32)))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := GenerateDeviceToken(strings.NewReader(strings.Repeat("x", 32)))
	if a != b || len(a) != 64 {
		t.Fatalf("unexpected token %q / %q", a, b)
	}
}