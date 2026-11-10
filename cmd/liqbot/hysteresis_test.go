package main

import "testing"

// RPC_ERRORS alert: on after 3 bad checks in a row, off after 3 good ones; one good check in a bad run resets it.
func TestHysteresis(t *testing.T) {
	var h hysteresis
	steps := []struct {
		bad, good, want bool
	}{
		{true, false, false}, {true, false, false}, {false, true, false}, // run broken: still off
		{true, false, false}, {true, false, false}, {true, false, true}, // 3 bad in a row: on
		{false, false, true}, {false, true, true}, {false, true, true}, // in-between keeps on
		{false, true, false}, // 3 good in a row: off
	}
	for i, s := range steps {
		if got := h.next(s.bad, s.good); got != s.want {
			t.Fatalf("step %d: got %v want %v", i, got, s.want)
		}
	}
}
