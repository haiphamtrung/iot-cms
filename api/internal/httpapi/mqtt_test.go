package httpapi

import "testing"

func TestTopicAllowed(t *testing.T) {
	cases := []struct {
		name   string
		user   string
		action string
		topic  string
		want   bool
	}{
		// Device đúng quyền
		{"dev publish telemetry", "1:2", "publish", "tenants/1/devices/2/telemetry", true},
		{"dev subscribe cmd", "1:2", "subscribe", "tenants/1/devices/2/cmd", true},
		{"dev subscribe cmd ack", "1:2", "subscribe", "tenants/1/devices/2/cmd/ack", true},
		// Device sai quyền
		{"dev publish tenant khác", "1:2", "publish", "tenants/1/devices/3/telemetry", false},
		{"dev publish cmd", "1:2", "publish", "tenants/1/devices/2/cmd", false},
		{"dev subscribe telemetry", "1:2", "subscribe", "tenants/1/devices/2/telemetry", false},
		{"dev subscribe tenant khác", "1:2", "subscribe", "tenants/9/devices/2/cmd", false},
		{"dev action lạ", "1:2", "unsubscribe", "tenants/1/devices/2/cmd", false},
		{"username hỏng", "abc", "publish", "tenants/1/devices/2/telemetry", false},
		// Service account
		{"svc publish cmd", "svc:1", "publish", "tenants/1/devices/2/cmd", true},
		{"svc publish cmd tenant khác", "svc:1", "publish", "tenants/2/devices/2/cmd", false},
		{"svc publish telemetry", "svc:1", "publish", "tenants/1/devices/2/telemetry", false},
		{"svc subscribe ack", "svc:1", "subscribe", "tenants/1/devices/2/cmd/ack", true},
		{"svc subscribe cmd", "svc:1", "subscribe", "tenants/1/devices/2/cmd", false},
		{"svc subscribe ack tenant khác", "svc:1", "subscribe", "tenants/2/devices/2/cmd/ack", false},
		{"svc username hỏng", "svc:abc", "publish", "tenants/1/devices/2/cmd", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := topicAllowed(c.user, c.action, c.topic); got != c.want {
				t.Fatalf("topicAllowed(%q,%q,%q)=%v want %v", c.user, c.action, c.topic, got, c.want)
			}
		})
	}
}
