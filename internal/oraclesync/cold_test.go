package oraclesync

import (
	"testing"

	"github.com/dumidu/mev-sim/internal/oracle"
)

// 2026-11-08: polls come once per ~5 blocks now; every turn of a cold oracle in the span counts, once.
func TestColdDueSpan(t *testing.T) {
	y := &Syncer{ColdEvery: 150}
	var a oracle.Addr // k = 0: its turns are blocks 150, 300, 450 …
	due := 0
	prev := uint64(1)
	for b := uint64(6); b <= 1501; b += 5 { // a poll every 5 blocks: 6, 11, … 1501
		if y.coldDue(a, prev, b) {
			due++
		}
		prev = b
	}
	if due != 10 { // turns 150 … 1500
		t.Fatalf("due %d times in 1,500 blocks, want 10", due)
	}
	if !y.coldDue(a, 0, 300) || y.coldDue(a, 0, 301) { // no previous poll: the exact-block rule
		t.Fatal("exact rule")
	}
	if !y.coldDue(a, 140, 160) || y.coldDue(a, 151, 160) {
		t.Fatal("span rule")
	}
}
