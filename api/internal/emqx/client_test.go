package emqx

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// fakeEMQX là EMQX management API giả: list clients (like_username prefix)
// + kick clientid. Ghi lại request để assert method/path/auth.
func fakeEMQX(t *testing.T, clients []map[string]string, kickStatus int) (*httptest.Server, *[]*http.Request) {
	t.Helper()
	var reqs []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// clone tối thiểu vì tAssert đọc sau khi handler trả
		reqs = append(reqs, r.Clone(r.Context()))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v5/clients":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(clients)
		case r.Method == http.MethodDelete && len(r.URL.Path) > len("/api/v5/clients/") && r.URL.Query().Get("kick_by_clientid") == "true":
			w.WriteHeader(kickStatus)
		default:
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

func TestKickByUsernameKicksExactMatchOnly(t *testing.T) {
	// like_username của EMQX là prefix match: "1:2" cũng khớp "1:23".
	// Client phải lọc exact match — không kick nhầm tenant/device khác.
	srv, reqs := fakeEMQX(t, []map[string]string{
		{"clientid": "dev-a", "username": "1:2"},
		{"clientid": "dev-a23", "username": "1:23"},
		{"clientid": "dev-b", "username": "2:2"},
	}, http.StatusNoContent)

	c := New(srv.URL, "key", "secret")
	if err := c.KickByUsername(context.Background(), "1:2"); err != nil {
		t.Fatal(err)
	}

	got := *reqs
	if len(got) != 2 {
		t.Fatalf("want 2 request (list + 1 kick), got %d", len(got))
	}
	list, kick := got[0], got[1]
	if list.URL.Query().Get("like_username") != "1:2" {
		t.Errorf("like_username = %q", list.URL.Query().Get("like_username"))
	}
	if kick.Method != http.MethodDelete {
		t.Errorf("kick method = %s", kick.Method)
	}
	if kick.URL.Path != "/api/v5/clients/dev-a" {
		t.Errorf("kick path = %s (phải là client khớp exact, không phải dev-a23)", kick.URL.Path)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("key:secret"))
	if kick.Header.Get("Authorization") != wantAuth {
		t.Errorf("kick authorization = %q", kick.Header.Get("Authorization"))
	}
}

func TestKickByUsernameNoClientsIsNotError(t *testing.T) {
	srv, reqs := fakeEMQX(t, nil, http.StatusNoContent)
	c := New(srv.URL, "", "")
	if err := c.KickByUsername(context.Background(), "1:2"); err != nil {
		t.Fatalf("không có client nào phải là no-op, got %v", err)
	}
	if len(*reqs) != 1 {
		t.Fatalf("want chỉ 1 request (list), got %d", len(*reqs))
	}
}

func TestKickClient404IsNotError(t *testing.T) {
	// Client vừa tự disconnect trước khi DELETE tới nơi → 404, mục tiêu
	// ("session không còn sống") đã đạt.
	srv, _ := fakeEMQX(t, []map[string]string{
		{"clientid": "dev-a", "username": "1:2"},
	}, http.StatusNotFound)
	c := New(srv.URL, "k", "s")
	if err := c.KickByUsername(context.Background(), "1:2"); err != nil {
		t.Fatalf("404 khi kick phải là no-op, got %v", err)
	}
}

func TestKickListErrorPropagates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer srv.Close()
	c := New(srv.URL, "", "")
	if err := c.KickByUsername(context.Background(), "1:2"); err == nil {
		t.Fatal("list 500 phải trả lỗi")
	}
}

func TestKickDeleteErrorPropagates(t *testing.T) {
	srv, _ := fakeEMQX(t, []map[string]string{
		{"clientid": "dev-a", "username": "1:2"},
	}, http.StatusForbidden) // không phải 404
	c := New(srv.URL, "", "")
	if err := c.KickByUsername(context.Background(), "1:2"); err == nil {
		t.Fatal("kick 403 phải trả lỗi")
	}
}
