package web

import "testing"

func TestFixed1(t *testing.T) {
	for x, want := range map[float64]float64{19.25: 19.3, 19.75: 19.8, 0.15: 0.1, 2.45: 2.5, 4.5: 4.5, 1.05: 1.1, 7.225: 7.2} {
		if got := fixed1(x); got != want {
			t.Errorf("fixed1(%v) = %v, want %v", x, got, want)
		}
	}
}
