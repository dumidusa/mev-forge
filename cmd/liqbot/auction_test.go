package main

import (
	"path/filepath"
	"testing"

	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

// the live tx 0xdce50c… (2026-11-19): to Atlas, first log SecondaryRoundIdUpdated -> auction
func TestIsAuctionTxOnTheRealAtlasWin(t *testing.T) {
	if !isAuctionTx("0x583DCFEF0D240DC80753F0F0B26513FEE27D9B77", nil) {
		t.Fatal("a tx to Atlas is an auction win")
	}
	if !isAuctionTx("0x1111111111111111111111111111111111111111", []string{"0xddf252ad", topicSecondaryRoundIDUpdated}) {
		t.Fatal("a tx that writes an SVR secondary round is an auction win")
	}
	if isAuctionTx("0x1111111111111111111111111111111111111111", []string{"0xa4946ede00"}) {
		t.Fatal("a plain public liquidation is not")
	}
}

// hand numbers: 10 auction of 10 -> (0+1)/(10+2) = 0.0833 · 0 of 4 -> 5/6 · unknown market -> weight 1, not ok
func TestAuctionWeightAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auc.json")
	a := newAuctionStats(path)
	var cb, pub morpho.ID
	cb[0], pub[0] = 1, 2
	for i := 0; i < 10; i++ {
		tx := "0xA" + string(rune('0'+i))
		a.note(tx, cb)
		a.onWinner(tx, true)
	}
	for i := 0; i < 4; i++ {
		tx := "0xb" + string(rune('0'+i))
		a.note(tx, pub)
		a.onWinner(tx, false)
	}
	a.onWinner("0xunknown", true) // a winner without a race row changes nothing
	if w, ok := a.weight(cb); !ok || w < 0.083 || w > 0.084 {
		t.Fatalf("auction market weight %v %v, want 1/12", w, ok)
	}
	if w, ok := a.weight(pub); !ok || w < 0.833 || w > 0.834 {
		t.Fatalf("public market weight %v, want 5/6", w)
	}
	var none morpho.ID
	if w, ok := a.weight(none); ok || w != 1 {
		t.Fatal("no data must not change the priority")
	}
	b := newAuctionStats(path) // after a restart the counts are back
	if w, ok := b.weight(cb); !ok || w > 0.084 {
		t.Fatalf("restart lost the counts: %v %v", w, ok)
	}
}
