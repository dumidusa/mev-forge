package backrun

import (
	"testing"

	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/holiman/uint256"
)

func syncLog(pool string, tx, idx uint64, r0, r1 uint64) eth.Log {
	d := make([]byte, 64)
	uint256.NewInt(r0).WriteToSlice(d[:32])
	uint256.NewInt(r1).WriteToSlice(d[32:])
	return eth.Log{Address: pool, Topics: []string{clmm.TopicSyncV2}, Data: d, TxIndex: tx, LogIndex: idx, TxHash: "0xt" + string(rune('0'+tx))}
}

// pair 0: pools A, B (X = token0, Y = token1, 30 bps); pair 1: pool C (alone, never a gap)
func replay() *Replay {
	return &Replay{
		Pairs: []*Pair{
			{Name: "X/Y", YIs0: false, Probe: uint256.NewInt(100), Max: uint256.NewInt(1e6), MinGross: uint256.NewInt(10)},
			{Name: "Z/Y", YIs0: false, Probe: uint256.NewInt(100), Max: uint256.NewInt(1e6), MinGross: uint256.NewInt(10)},
		},
		Pools: []*Pool{
			{Addr: "0xa", Pair: 0, V2: cp(1e6, 1e6, 30)},
			{Addr: "0xb", Pair: 0, V2: cp(1e6, 1e6, 30)},
			{Addr: "0xc", Pair: 1, V2: cp(1e6, 1e6, 30)},
		},
	}
}

// Block 1: tx 0 dumps X into A (X now ~10 % cheaper there) -> a gap: buy X on A, sell on B. tx 1 touches only C
// (other pair): nothing. tx 2 swaps back on A -> the gap closes, and tx 2 was the first to touch its pools.
// Expected profit by brute force on the post-tx-0 pools (the replay must equal a fresh Best on those states).
func TestReplayBackrunClosed(t *testing.T) {
	r := replay()
	logs := []eth.Log{
		syncLog("0xa", 2, 2, 1e6, 1e6),           // out of order on purpose: sorted by log index
		syncLog("0xa", 0, 0, 1_050_000, 952_381), // ~ k kept: 1.05e6 x 952,381
		syncLog("0xc", 1, 1, 1_000_100, 999_900),
	}
	opps, bad := r.Block(7, logs)
	if bad != 0 || len(opps) != 1 {
		t.Fatalf("%d opps %d bad: %+v", len(opps), bad, opps)
	}
	o := opps[0]
	want := Best(V2Leg(cp(1_050_000, 952_381, 30), false), V2Leg(cp(1e6, 1e6, 30), true), uint256.NewInt(1e6))
	_, bp := brute(V2Leg(cp(1_050_000, 952_381, 30), false), V2Leg(cp(1e6, 1e6, 30), true), 1e6)
	if o.Buy != "0xa" || o.Sell != "0xb" || o.TxIndex != 0 || !o.Profit.Eq(want.Profit) || o.Profit.Uint64()+2 < bp {
		t.Fatalf("opp %+v (want %s, brute %d)", o, want.Profit.Dec(), bp)
	}
	if o.ClosedBy != 2 || !o.ClosedNext || o.ClosedTxHash != "0xt2" {
		t.Fatalf("closed by %d next %v %s", o.ClosedBy, o.ClosedNext, o.ClosedTxHash)
	}
	if r.Pools[0].V2.R0.Uint64() != 1e6 || r.Pools[2].V2.R0.Uint64() != 1_000_100 {
		t.Fatal("pools must end at the block's state")
	}
}

// The gap stays open to the block end (nobody took it) -> ClosedBy -1. A small move (inside the 0.6 % fees) is no gap.
// A partial close (profit still > 1/5 of the peak) keeps it open.
func TestReplayOpenAndSmall(t *testing.T) {
	r := replay()
	opps, _ := r.Block(8, []eth.Log{syncLog("0xb", 0, 0, 1_002_000, 998_004)}) // ~0.4 % move
	if len(opps) != 0 {
		t.Fatalf("0.4 %% move is inside the fees: %+v", opps[0])
	}
	r = replay()
	opps, _ = r.Block(9, []eth.Log{
		syncLog("0xa", 0, 0, 1_050_000, 952_381),
		syncLog("0xa", 3, 1, 1_040_000, 961_538), // a small partial swap back: gap still > 1/5
	})
	if len(opps) != 1 || opps[0].ClosedBy != -1 {
		t.Fatalf("open: %+v", opps)
	}
}

// A log that does not fit a pool -> that pool sits out the rest of the block; its open gaps end as unknown (-2).
func TestReplayBadLog(t *testing.T) {
	r := replay()
	short := syncLog("0xa", 1, 1, 1, 1)
	short.Data = short.Data[:40]
	opps, bad := r.Block(10, []eth.Log{syncLog("0xa", 0, 0, 1_050_000, 952_381), short})
	if bad != 1 || len(opps) != 1 || opps[0].ClosedBy != -2 {
		t.Fatalf("bad %d %+v", bad, opps)
	}
	if r.Pools[0].bad {
		t.Fatal("bad flag is per block")
	}
}
