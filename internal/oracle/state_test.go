package oracle

import (
	"math"
	"testing"
)

// X4 volatility: 100 -> 101 after 4 s: r = ln(1.01) = 0.00995033, r^2/dt = 2.47525e-5 per second; an EWMA of the
// same value stays that value; < 5 updates = no estimate; bad inputs are ignored.
func TestVolEstimator(t *testing.T) {
	var v Vol
	for i := 0; i < 4; i++ {
		v.Add(100, 101, 4)
	}
	if _, ok := v.Sigma(); ok {
		t.Fatal("4 updates: no estimate yet")
	}
	v.Add(100, 101, 4)
	s, ok := v.Sigma()
	want := math.Log(1.01) / 2 // sqrt(r^2 / 4) = r / 2
	if !ok || math.Abs(s-want) > 1e-12 || math.Abs(v.VarPerSec-2.47525e-5) > 1e-9 {
		t.Fatalf("sigma %g want %g (var %g)", s, want, v.VarPerSec)
	}
	n := v.N
	v.Add(0, 1, 4)
	v.Add(1, 2, 0)
	v.Add(math.NaN(), 1, 1)
	if v.N != n {
		t.Fatal("invalid inputs must be ignored")
	}
}
