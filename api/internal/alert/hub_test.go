package alert

import (
	"sync"
	"testing"
)

// TestHubPublishRace: nhiều goroutine Publish đồng thời vào cùng 1 tenant
// với subscriber buffer đầy — trước đây `Dropped++` dưới RLock là data race
// (bắt được bằng -race). Counter giờ atomic.
func TestHubPublishRace(t *testing.T) {
	h := NewHub()
	const tenantID = int64(7)

	// subscriber buffer 16, không đọc: publish đồng thời > 16 event → drop.
	_, unsub := h.Subscribe(tenantID)
	defer unsub()
	ev := Event{ID: 1, RuleID: 2, DeviceID: 3, MetricKey: "temp", Value: 99}
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.Publish(tenantID, ev)
		}()
	}
	wg.Wait()

	if h.DroppedCount() == 0 {
		t.Fatal("DroppedCount = 0, want > 0 (subscriber không đọc, buffer 16 phải overflow)")
	}
	// sanity: publish với 0 subscriber không drop, không panic.
	h.Publish(int64(999), ev)
}
