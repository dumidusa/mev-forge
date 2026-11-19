package main

import (
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/pnl"
)

func TestSummarizeLedgerByDay(t *testing.T) {
	d1 := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	d2 := d1.Add(24 * time.Hour)
	mv := summarizeLedger([]pnl.Row{
		{Time: d2, Status: "landed", NetCents: 11299, GasCents: 1827},
		{Time: d1, Status: "not-included"},
		{Time: d2, Status: "reverted", NetCents: -750, GasCents: 750},
		{Time: d1, Status: "not-included"},
	})
	if len(mv.Days) != 2 || mv.Days[0].Day != "2026-11-12" || mv.Days[0].Lost != 2 || mv.Days[1].Won != 1 || mv.Days[1].Reverted != 1 {
		t.Fatalf("days %+v", mv.Days)
	}
	// hand: 112.99 - 7.50 = 105.49 NET; gas 18.27 + 7.50 = 25.77
	if mv.AllTx != 4 || mv.AllWon != 1 || mv.AllRev != 1 || int(mv.AllNet*100+0.5) != 10549 || int(mv.AllGas*100+0.5) != 2577 {
		t.Fatalf("all %+v", mv)
	}
}

func TestDecideMs(t *testing.T) {
	for line, want := range map[string]int64{
		"DECIDE M1w v:0x0ca1… block 5: simulate: quote · NET - · size - · gas -  [53947 ms, LIVE]": 53947,
		"DECIDE M1 x  [4 ms, DRY]": 4,
		"LIQ    morpho [12 ms":     -1,
		"DECIDE no bracket":        -1,
	} {
		if got := decideMs(line); got != want {
			t.Fatalf("%q: %d, want %d", line, got, want)
		}
	}
}

func TestRaceFeedWinnerEitherOrder(t *testing.T) {
	var f raceFeed
	f.winner("0xa", 612.5, 27, false) // winner read before the race row
	f.add(raceView{Tx: "0xa"})
	f.add(raceView{Tx: "0xb"})
	f.winner("0xb", 15, 1, true) // after
	rs := f.snapshot()
	if rs[0].WinGwei != 612.5 || rs[0].WinLiqs != 27 || rs[1].WinGwei != 15 {
		t.Fatalf("%+v", rs)
	}
	for i := 0; i < raceRing+10; i++ {
		f.add(raceView{})
	}
	if n := len(f.snapshot()); n != raceRing {
		t.Fatalf("ring %d", n)
	}
	var g raceFeed
	g.add(raceView{Tx: "0xc"})
	if g.snapshot()[0].WinGwei != -1 {
		t.Fatal("unknown winner must read -1")
	}
}
