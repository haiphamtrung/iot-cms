// Package emqx: client REST tối thiểu cho EMQX 5 API (dashboard port).
//
// v1 chỉ cần đúng một operation: kick (disconnect) MQTT session đang mở
// của một device khi token bị revoke (SPEC §4/§5 — "revoke token thì
// disconnect session qua EMQX API"). ACL deny không tự invalidate kết nối
// đang mở (deploy/emqx deny_action = "ignore"), nên revoke token một mình
// chưa đủ: session cũ vẫn sống tới khi device tự reconnect.
package emqx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Client gọi EMQX 5 management API bằng Basic auth (key/secret tạo trên
// dashboard hoặc bootstrap qua env EMQX_DASHBOARD__DEFAULT_USERNAME/_PASSWORD).
type Client struct {
	BaseURL    string
	Key        string
	Secret     string
	HTTPClient *http.Client
}

// New tạo client với timeout mặc định 5s — ngang timeout callback EMQX,
// không để request treo kéo latency rotate-token.
func New(baseURL, key, secret string) *Client {
	return &Client{
		BaseURL:    baseURL,
		Key:        key,
		Secret:     secret,
		HTTPClient: &http.Client{Timeout: 5 * time.Second},
	}
}

// KickByUsername ngắt mọi MQTT session có username khớp (exact match).
//
// EMQX không tra được "client nào đang dùng token hash nào" — authN chỉ
// check lúc CONNECT. Vì vậy kick theo username ({tenant_id}:{device_id},
// convention SPEC §4/§5): flow là list clients like_username rồi DELETE
// từng clientid. Không kick thẳng theo clientid được vì device có thể đặt
// clientid tùy ý (SPEC §5).
//
// Không có client nào (query trả rỗng) hoặc client vừa tự disconnect trước
// khi DELETE tới nơi (404) đều KHÔNG phải lỗi: mục tiêu là "session không
// còn sống", cả hai case đều đã đạt.
func (c *Client) KickByUsername(ctx context.Context, username string) error {
	clients, err := c.listClients(ctx, username)
	if err != nil {
		return err
	}
	for _, id := range clients {
		if err := c.deleteClient(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// listClients trả clientid của các client có username == username (exact).
// like_username của EMQX là prefix match nên kết quả có thể dư — lọc lại
// exact match bên này (username "1:2" không được kick nhầm "1:23").
func (c *Client) listClients(ctx context.Context, username string) ([]string, error) {
	q := url.Values{}
	q.Set("like_username", username)
	u := c.BaseURL + "/api/v5/clients?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	c.authorize(req)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("emqx: list clients: %d: %s", resp.StatusCode, truncate(string(body)))
	}
	var clients []struct {
		ClientID string `json:"clientid"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal(body, &clients); err != nil {
		return nil, fmt.Errorf("emqx: decode clients: %w", err)
	}
	var ids []string
	for _, cl := range clients {
		if cl.Username == username && cl.ClientID != "" {
			ids = append(ids, cl.ClientID)
		}
	}
	return ids, nil
}

func (c *Client) deleteClient(ctx context.Context, clientID string) error {
	u := c.BaseURL + "/api/v5/clients/" + url.PathEscape(clientID) + "?kick_by_clientid=true"
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return err
	}
	c.authorize(req)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil // client vừa tự disconnect — mục tiêu đã đạt
	}
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("emqx: kick %q: %d: %s", clientID, resp.StatusCode, truncate(string(body)))
	}
	return nil
}

// authorize gắn Basic auth nếu có key+secret (EMQX default public:public).
func (c *Client) authorize(req *http.Request) {
	if c.Key != "" && c.Secret != "" {
		req.SetBasicAuth(c.Key, c.Secret)
	}
}

func truncate(s string) string {
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}
