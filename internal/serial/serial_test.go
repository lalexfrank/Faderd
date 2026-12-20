package serial

import (
	"reflect"
	"testing"
)

func TestParseLine(t *testing.T) {
	cases := []struct {
		in   string
		want []float64
		ok   bool
	}{
		{"1023|0|512\r\n", []float64{1, 0, 512.0 / 1023}, true},
		{"  77 \n", []float64{77.0 / 1023}, true},
		{"2000|-5\n", []float64{1, 0}, true}, // clamped
		{"\n", nil, false},
		{"10|x|3\n", nil, false},
		{"|1023\n", nil, false}, // partial line after the port opens
		{"023|0", []float64{23.0 / 1023, 0}, true},
	}
	for _, c := range cases {
		got, ok := ParseLine(c.in, 1023)
		if ok != c.ok || (ok && !reflect.DeepEqual(got, c.want)) {
			t.Errorf("ParseLine(%q) = %v,%v; want %v,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}
