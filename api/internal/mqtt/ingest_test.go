package mqtt

import "testing"

func TestTopicParse(t *testing.T) {
	cases := []struct {
		topic string
		ok    bool
		ten   int64
		dev   int64
	}{
		{"tenants/1/devices/2/telemetry", true, 1, 2},
		{"tenants/12/devices/34/telemetry", true, 12, 34},
		{"tenants/1/devices/2/cmd", false, 0, 0},
		{"tenants/1/devices/2/telemetry/extra", false, 0, 0},
		{"topics/1/devices/2/telemetry", false, 0, 0},
		{"tenants/a/devices/2/telemetry", false, 0, 0},
		{"tenants/1/devices/0/telemetry", false, 0, 0},
	}
	for _, c := range cases {
		tent, dev, ok := TopicParse(c.topic)
		if ok != c.ok {
			t.Errorf("%q: ok=%v want %v", c.topic, ok, c.ok)
			continue
		}
		if ok && (tent != c.ten || dev != c.dev) {
			t.Errorf("%q: got %d:%d want %d:%d", c.topic, tent, dev, c.ten, c.dev)
		}
	}
}

func TestParsePayload(t *testing.T) {
	m := ParsePayload([]byte(`{"temp": 21.5, "hum": 60, "label": "x", "n": 3}`))
	if m == nil {
		t.Fatal("nil map")
	}
	if m["temp"] != 21.5 || m["hum"] != 60 || m["n"] != 3 {
		t.Fatalf("values wrong: %v", m)
	}
	if _, hasLabel := m["label"]; hasLabel {
		t.Fatal("non-numeric value should be skipped")
	}
	if ParsePayload([]byte(`not json`)) != nil {
		t.Fatal("expected nil on bad json")
	}
}
