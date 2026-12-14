package mqtt

import (
	"testing"
	"time"
)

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

func indexByKey(ms []Measurement) map[string]float64 {
	m := make(map[string]float64, len(ms))
	for _, x := range ms {
		m[x.MetricKey] = x.Value
	}
	return m
}

func TestParsePayload(t *testing.T) {
	t.Run("flat map backward compat", func(t *testing.T) {
		ms := ParsePayload([]byte(`{"temp": 21.5, "hum": 60, "label": "x", "n": 3}`))
		if ms == nil {
			t.Fatal("nil slice")
		}
		m := indexByKey(ms)
		if m["temp"] != 21.5 || m["hum"] != 60 || m["n"] != 3 {
			t.Fatalf("values wrong: %v", m)
		}
		if len(ms) != 3 {
			t.Fatalf("non-numeric value should be skipped, got %v", ms)
		}
	})

	t.Run("spec single metric", func(t *testing.T) {
		ms := ParsePayload([]byte(`{"metric_key":"temp","value":27.5}`))
		if len(ms) != 1 || ms[0].MetricKey != "temp" || ms[0].Value != 27.5 {
			t.Fatalf("got %+v", ms)
		}
		if !ms[0].TS.IsZero() {
			t.Fatal("expected zero TS when ts absent")
		}
	})

	t.Run("spec single metric with rfc3339 ts", func(t *testing.T) {
		// json.Marshal map[string]any đổi field order (ts trước value) —
		// parser phải không phụ thuộc thứ tự field.
		ms := ParsePayload([]byte(`{"ts":"2026-12-14T10:30:00Z","metric_key":"temp","value":27.5}`))
		if len(ms) != 1 || ms[0].Value != 27.5 {
			t.Fatalf("got %+v", ms)
		}
		want := time.Date(2026, 12, 14, 10, 30, 0, 0, time.UTC)
		if !ms[0].TS.Equal(want) {
			t.Fatalf("ts = %v, want %v", ms[0].TS, want)
		}
	})

	t.Run("spec single metric invalid ts falls back to zero", func(t *testing.T) {
		ms := ParsePayload([]byte(`{"metric_key":"temp","value":1,"ts":"not-a-date"}`))
		if len(ms) != 1 || !ms[0].TS.IsZero() {
			t.Fatalf("got %+v", ms)
		}
	})

	t.Run("spec metrics array", func(t *testing.T) {
		ms := ParsePayload([]byte(`{"metrics":[{"metric_key":"temp","value":27.5},{"metric_key":"hum","value":60,"ts":"2026-12-14T11:00:00Z"},{"metric_key":"","value":9},{"metric_key":"bad"}]}`))
		if len(ms) != 2 {
			t.Fatalf("want 2 valid metrics, got %+v", ms)
		}
		if ms[0].MetricKey != "temp" || ms[0].Value != 27.5 {
			t.Fatalf("first wrong: %+v", ms[0])
		}
		if ms[1].MetricKey != "hum" || ms[1].Value != 60 || ms[1].TS.IsZero() {
			t.Fatalf("second wrong: %+v", ms[1])
		}
	})

	t.Run("spec format wins over flat keys", func(t *testing.T) {
		// object có metric_key+value → không được rơi xuống flat map
		ms := ParsePayload([]byte(`{"metric_key":"temp","value":27.5,"extra":1}`))
		if len(ms) != 1 || ms[0].MetricKey != "temp" {
			t.Fatalf("got %+v", ms)
		}
	})

	t.Run("spec single metric missing value invalid", func(t *testing.T) {
		// metric_key có nhưng thiếu value → format 1 không hợp lệ, KHÔNG rơi
		// xuống flat map (parseSpecPayload trả nil,true); result nil.
		if ms := ParsePayload([]byte(`{"metric_key":"temp"}`)); ms != nil {
			t.Fatalf("want nil, got %+v", ms)
		}
	})

	t.Run("object payload missing value acks zero", func(t *testing.T) {
		// Payload object từ handler (mqtt_ingest.go marshal lại req.Payload
		// RawMessage rồi đưa xuống ParsePayload): có metric_key nhưng thiếu
		// value → nil. Handler len(ms)==0 → ACK 200 {"ingested":0} — case
		// object path cho thiếu value, khác case string path ở trên.
		if ms := ParsePayload([]byte(`{"metric_key":"obj-temp"}`)); ms != nil {
			t.Fatalf("want nil, got %+v", ms)
		}
	})

	t.Run("bad json returns nil", func(t *testing.T) {
		if ParsePayload([]byte(`not json`)) != nil {
			t.Fatal("expected nil on bad json")
		}
	})

	t.Run("non-map json body returns nil", func(t *testing.T) {
		// Array/scalar hợp lệ nhưng không phải map: parseSpecPayload và
		// parseFlatMap đều fail unmarshal, probe map cũng fail → nil
		// (không panic, không rơi xuống empty).
		for _, b := range []string{`[1,2,3]`, `"just a string"`, `42`} {
			if ms := ParsePayload([]byte(b)); ms != nil {
				t.Fatalf("%q: want nil, got %+v", b, ms)
			}
		}
	})

	t.Run("valid json without metrics returns empty", func(t *testing.T) {
		ms := ParsePayload([]byte(`{"a":"x"}`))
		if ms == nil || len(ms) != 0 {
			t.Fatalf("expected empty slice, got %v", ms)
		}
	})
}
