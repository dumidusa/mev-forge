package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/keccak"
)

func TestRaceSelectors(t *testing.T) {
	for sig, sel := range map[string][]byte{"open()": selOpen, "setGate(uint256)": selSetGate, "take()": selTake} {
		h := keccak.Sum256([]byte(sig))
		if !bytes.Equal(h[:4], sel) {
			t.Fatalf("%s selector %x, keccak %x", sig, sel, h[:4])
		}
	}
	want := append(append([]byte{}, selSetGate...), make([]byte, 31)...)
	if got := setGateCall(1); !bytes.Equal(got, append(want, 1)) {
		t.Fatalf("setGate(1) = %x", got)
	}
}

// Every outcome of one gated race, by hand. Rival tip higher unless usHigh.
func TestJudgeRace(t *testing.T) {
	won := func(blk, idx uint64) racer { return racer{included: true, block: blk, index: idx, status: 1} }
	reverted := func(blk, idx uint64) racer { return racer{included: true, block: blk, index: idx, status: 0} }
	none := racer{}
	cases := []struct {
		name        string
		gate        bool
		us, rival   racer
		usHigh      bool
		want, inWhy string
	}{
		{"loss-free: rival first, ours never included", true, none, won(10, 3), false, "PASS", "$0"},
		{"no re-check: ours included and reverted", true, reverted(10, 4), won(10, 3), false, "FAIL", "REVERTED"},
		{"fee order broken: our lower tip took it", true, won(10, 3), none, false, "FAIL", "LOWER tip"},
		{"fee order broken, both included", true, won(10, 2), reverted(10, 3), false, "FAIL", "REVERTED"},
		{"win: our higher tip, rival not included", true, won(10, 3), none, true, "PASS", "ours (higher tip)"},
		{"win, but the rival paid gas", true, won(10, 3), reverted(10, 4), true, "FAIL", "rival (lower tip) was INCLUDED and REVERTED"},
		{"gate never mined", false, none, none, false, "INVALID", "gate"},
		{"nobody included", true, none, none, false, "INVALID", "neither"},
		{"setup broken: the winner reverted", true, none, reverted(10, 3), false, "INVALID", "setup"},
	}
	for _, c := range cases {
		v, why := judgeRace(c.gate, c.us, c.rival, c.usHigh)
		if v != c.want || !strings.Contains(why, c.inWhy) {
			t.Errorf("%s: %s %q, want %s containing %q", c.name, v, why, c.want, c.inWhy)
		}
	}
}
