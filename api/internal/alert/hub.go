package alert

import (
	"sync"
	"sync/atomic"
)

// Event là payload 1 alert event mới, push qua Hub tới SSE stream của tenant.
type Event struct {
	ID        int64   `json:"id"`
	RuleID    int64   `json:"rule_id"`
	DeviceID  int64   `json:"device_id"`
	MetricKey string  `json:"metric_key"`
	Value     float64 `json:"value"`
	Threshold float64 `json:"threshold"`
	Severity  string  `json:"severity"`
	FiredAt   string  `json:"fired_at"` // RFC3339, đã format sẵn từ Postgres
}

// Hub là bus in-process per tenant: Engine (publisher, 1 goroutine ingest)
// push event; các SSE handler (subscriber) nhận. Single-process compose nên
// bus in-process là đủ (SPEC §8 SSE).
//
// Subscriber chậm không được chặn ingest: mỗi subscriber có buffer; buffer
// đầy thì drop event của subscriber đó (count vào Dropped) thay vì block.
type Hub struct {
	mu          sync.RWMutex
	subscribers map[int64]map[chan Event]struct{} // tenantID -> subs
	// dropped là counter đọc/ghi từ nhiều goroutine — atomic, không cần lock.
	dropped atomic.Int64
}

// NewHub tạo Hub trống.
func NewHub() *Hub {
	return &Hub{subscribers: map[int64]map[chan Event]struct{}{}}
}

// Subscribe đăng ký 1 subscriber cho tenantID. Trả về channel + func unsubscribe
// (idempotent — gọi defer ngay sau Subscribe).
func (h *Hub) Subscribe(tenantID int64) (<-chan Event, func()) {
	ch := make(chan Event, 16)
	h.mu.Lock()
	subs, ok := h.subscribers[tenantID]
	if !ok {
		subs = map[chan Event]struct{}{}
		h.subscribers[tenantID] = subs
	}
	subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if subs, ok := h.subscribers[tenantID]; ok {
			delete(subs, ch)
			if len(subs) == 0 {
				delete(h.subscribers, tenantID)
			}
		}
		h.mu.Unlock()
		close(ch)
	}
}

// Publish gửi event tới mọi subscriber của tenant. Không bao giờ block:
// subscriber buffer đầy thì drop event đó (counter atomic — trước đây
// Dropped++ dưới RLock là data race khi nhiều publisher).
func (h *Hub) Publish(tenantID int64, ev Event) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subscribers[tenantID] {
		select {
		case ch <- ev:
		default:
			h.dropped.Add(1)
		}
	}
}

// DroppedCount trả về tổng số event đã drop vì subscriber buffer đầy
// (test/diagnostics).
func (h *Hub) DroppedCount() int64 {
	return h.dropped.Load()
}
