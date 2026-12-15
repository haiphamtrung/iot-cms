package alert

import (
	"strings"
	"testing"
	"time"
)

// TestOfflineCandidatesSQL là unit test "sweeper": assert điều kiện chọn
// device offline trong SQL query (không cần DB — hành vi thật test ở
// integration TestOfflineAlertLifecycle). Các bất biến cần giữ:
//   - chỉ rule offline (sentinel __offline__ qua $2) và enabled
//   - dedupe: không fire khi đã có event chưa resolve cho cùng (rule, device)
//   - device từng gửi telemetry gần đây (ts > cutoff) thì KHÔNG offline
//   - device chưa từng gửi telemetry không bị coi offline (max(ts) IS NULL
//     => vế max <= cutoff false => loại)
//   - rule device_id NULL áp mọi device, rule cụ thể chỉ device đó
func TestOfflineCandidatesSQL(t *testing.T) {
	q := offlineCandidatesSQL
	must := func(what, substr string) {
		t.Helper()
		if !strings.Contains(q, substr) {
			t.Errorf("query thiếu %q (mẫu: %s)", what, substr)
		}
	}
	must("chỉ rule offline enabled", "r.enabled AND r.metric_key = $2")
	must("rule áp mọi device hoặc device cụ thể", "(r.device_id IS NULL OR r.device_id = d.id)")
	must("dedupe event chưa resolve", "e.resolved_at IS NULL")
	must("cutoff window là tham số", "m.ts > $3")
	must("chưa từng gửi telemetry không fire", "max(m2.ts)")
	must("device cùng tenant với rule", "JOIN devices d ON d.tenant_id = r.tenant_id")
	must("lọc theo tenant (RLS param)", "r.tenant_id = $1")
}

// TestSweeperDefaults kiểm tra cấu hình mặc định hợp lệ (cửa sổ 5 phút —
// cùng cửa sổ deriveStatus/OfflineWindow; interval 1 phút).
func TestSweeperDefaults(t *testing.T) {
	s := NewSweeper(nil, nil)
	if s.Window != 5*time.Minute {
		t.Errorf("Window = %s, want 5m", s.Window)
	}
	if s.Interval != defaultSweepInterval {
		t.Errorf("Interval = %s, want %s", s.Interval, defaultSweepInterval)
	}
	if OfflineWindow != 5*time.Minute {
		t.Errorf("OfflineWindow = %s, want 5m", OfflineWindow)
	}
}
