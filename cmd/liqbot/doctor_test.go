package main

import (
	"testing"
	"time"
)

func TestPct(t *testing.T) {
	var v []time.Duration
	for i := 20; i >= 1; i-- { // 20..1 ms, unsorted on purpose
		v = append(v, time.Duration(i)*time.Millisecond)
	}
	p50, p95, max := pct(v)
	// sorted 1..20 ms; index round(0.50*19)=10 -> 11 ms, round(0.95*19)=18 -> 19 ms
	if p50 != 11*time.Millisecond || p95 != 19*time.Millisecond || max != 20*time.Millisecond {
		t.Fatalf("p50 %v p95 %v max %v", p50, p95, max)
	}
	if v[0] != 20*time.Millisecond {
		t.Fatal("pct must not reorder its input")
	}
}
