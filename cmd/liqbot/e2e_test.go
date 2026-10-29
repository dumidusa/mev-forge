package main

import (
	"bytes"
	"testing"

	"github.com/dumidu/mev-sim/internal/keccak"
)

func TestE2ECalldata(t *testing.T) {
	for sig, sel := range map[string][]byte{"set(uint256)": selSet, "hit()": selHit} {
		h := keccak.Sum256([]byte(sig))
		if !bytes.Equal(h[:4], sel) {
			t.Fatalf("%s selector %x, keccak %x", sig, sel, h[:4])
		}
	}
	// set(1) = selector + one 32-byte word with value 1 (hand-encoded ABI)
	want := append(append([]byte{}, selSet...), make([]byte, 31)...)
	want = append(want, 1)
	if got := setCall(1); !bytes.Equal(got, want) || len(got) != 36 {
		t.Fatalf("set(1) = %x", got)
	}
}
