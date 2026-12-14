package alert

import "testing"

func TestViolates(t *testing.T) {
	cases := []struct {
		op        string
		value     float64
		threshold float64
		want      bool
	}{
		{">", 95, 40, true},
		{">", 40, 40, false},
		{">=", 40, 40, true},
		{">=", 39.9, 40, false},
		{"<", 27.5, 40, true},
		{"<", 40, 40, false},
		{"<=", 40, 40, true},
		{"<=", 41, 40, false},
		{"=!", 1, 1, false}, // op lạ: DB CHECK chặn, engine không fire
	}
	for _, c := range cases {
		if got := violates(c.op, c.value, c.threshold); got != c.want {
			t.Errorf("violates(%q, %v, %v) = %v, want %v", c.op, c.value, c.threshold, got, c.want)
		}
	}
}
