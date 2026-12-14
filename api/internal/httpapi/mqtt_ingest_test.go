package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Unit test cho secret check của /internal/mqtt-ingest — phần duy nhất test
// được không cần DB. Các nhánh còn lại (topic parse, device exists, ingest)
// được coverage bởi TestMqttIngestEndToEnd (integration).

func doIngest(srv *Server, url, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	return w
}

func TestHandleMqttIngestSecret(t *testing.T) {
	// Server nil DB: các case dưới đều fail TRƯỚC khi chạm DB nên an toàn.
	noSecret := &Server{jwtSecret: []byte("x"), jwtTTL: 1}
	withSecret := &Server{jwtSecret: []byte("x"), jwtTTL: 1, ingestSecret: "s3cr3t"}

	t.Run("secret required", func(t *testing.T) {
		w := doIngest(withSecret, "/internal/mqtt-ingest", `{"topic":"","payload":""}`)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", w.Code)
		}
	})

	t.Run("secret wrong", func(t *testing.T) {
		w := doIngest(withSecret, "/internal/mqtt-ingest?key=wrong", `{"topic":"","payload":""}`)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", w.Code)
		}
	})

	t.Run("secret ok passes to topic parse", func(t *testing.T) {
		// topic rỗng → 400 bad topic (đã qua secret check, chạm parse trước DB).
		w := doIngest(withSecret, "/internal/mqtt-ingest?key=s3cr3t", `{"topic":"","payload":""}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
	})

	t.Run("secret via body key (EMQX bridge khong gui query string)", func(t *testing.T) {
		// Run 49268358645: webhook bridge 5.x khong gui ?key= tu url —
		// secret nam trong body field "key" (template EMQX body).
		w := doIngest(withSecret, "/internal/mqtt-ingest", `{"topic":"","payload":"","key":"s3cr3t"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (secret body ok)", w.Code)
		}
	})

	t.Run("wrong secret in body rejected", func(t *testing.T) {
		w := doIngest(withSecret, "/internal/mqtt-ingest", `{"topic":"","payload":"","key":"nope"}`)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", w.Code)
		}
	})
	t.Run("secret disabled when empty", func(t *testing.T) {
		// Secret rỗng = tắt; topic rỗng → 400 (không phải 401).
		w := doIngest(noSecret, "/internal/mqtt-ingest", `{"topic":"","payload":""}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
	})
}
