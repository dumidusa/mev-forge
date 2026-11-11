package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/bid"
)

// ETH $4,000 -> 1 cent = 2.5e12 wei. Every single plan: 500,000 gas, gas alone 10 cents, base fee 0.01 gwei.
// Each extra borrower in a batch: 100,000 gas.
//
//	market M, all three races in block 103, same block as the price update (the fee decides):
//	   A  NET before bid $200, winner 16 gwei
//	   B  NET before bid $3,   winner 15 gwei
//	   C  NET before bid $50,  winner 12 gwei
//	market N, block 110, SEEN: D NET before bid $100 (alone: stays a single tx)
func batchFixture() []btResult {
	mk := func(seq int, before int64) *btSend {
		return &btSend{Seq: seq, Block: 100, Waiting: true, Liqs: 1, NetCents: before - 50, TipCents: 50, GasCents: 60, TipWei: g,
			GasUnits: 500_000, BaseFee: 10_000_000, NativeUSD: 4000}
	}
	win := func(gw uint64) btWinner { return btWinner{Known: true, PrioOK: true, PrioWei: gw * g, Liqs: 1} }
	return []btResult{
		{Race: btRace{Block: 103, Class: ClsSameBlock, Key: "0xmarketM:0xa", Pair: "M"}, Win: win(16), Plan: mk(1, 20_000)},
		{Race: btRace{Block: 103, Class: ClsSameBlock, Key: "0xmarketM:0xb", Pair: "M"}, Win: win(15), Plan: mk(2, 300)},
		{Race: btRace{Block: 103, Class: ClsSameBlock, Key: "0xmarketM:0xc", Pair: "M"}, Win: win(12), Plan: mk(3, 5_000)},
		{Race: btRace{Block: 110, Class: ClsSeen, Key: "0xmarketN:0xd", Pair: "N"}, Win: win(60), Plan: mk(4, 10_000)},
		{Race: btRace{Block: 120, Race: "no-plan"}, Win: win(15), Verdict: vNoPlan},
	}
}

func TestBidSweepBatch(t *testing.T) {
	base := bid.Rule{ShareBps: 2000, FloorWei: 1 * g, CapWei: 20 * g}
	rows := bidSweepBatchRun(batchFixture(), sweepRules(base), 2, 200_000, 100_000)
	by := map[string]batchRow{}
	for _, r := range rows {
		by[r.Name] = r
	}

	// The batch M@103: gas 500k + 2 x 100k = 700k -> gas alone 10 x 7/5 = 14 cents
	//   profit before gas: 20,010 + 310 + 5,010 = 25,330 cents -> NET before bid 25,316
	//
	// cap 17 (20 % of NET, floor 1): 5,063.2 cents = 1.2658e16 wei / 700k = 18.08 gwei -> cap 17
	//   tip cost 17e9 x 700k = 1.19e16 wei = $47.60 · 17 > 16, 15, 12 -> all three won
	//   batch NET = 25,330 - 14 - 4,760 = 20,556 · D alone: $20 -> 10 gwei, NET $80 (first) -> total 28,556, 4 wins, 2 txs
	//   single: A 17 > 16 wins $166 · B floor 1 gwei outbid · C 5 gwei < 12 outbid · D $80 -> 2 wins, 24,600
	c := by["cap 17 gwei"]
	if c.InTime != 4 || c.Skipped != 0 || c.Txs != 2 || c.Won != 4 || c.Plans != 2 || c.FeeRaces != 3 || c.FeeWon != 3 ||
		c.NetCents != 28_556 || c.TipCents != 4760+2000 || c.SizeP50 != 3 || c.SizeMax != 3 {
		t.Fatalf("cap 17: %+v", c)
	}
	if c.Single.Won != 2 || c.Single.NetCents != 24_600 {
		t.Fatalf("cap 17 single: %+v", c.Single)
	}
	// lane: 1,050,000 x (0.04 + 17 gwei) = 1.7892e16 wei · worst 14 + 4,760 · lost race at 200k of 700k: 4,774 x 2/7 = 1,364
	if c.TipP50Wei != 17*g || c.LaneMaxWei.String() != "17892000000000000" || c.WorstMax != 4774 || c.LostMax != 1364 {
		t.Fatalf("cap 17 per tx: tip %d lane %s worst %d lost %d", c.TipP50Wei, c.LaneMaxWei, c.WorstMax, c.LostMax)
	}

	// flat 15.5 gwei: batch tip cost 15.5e9 x 700k = 1.085e16 wei = $43.40 · 15.5 < 16 -> A is lost: the contract
	//   skips A, B + C stay: 310 + 5,010 - 14 - 4,340 = 966 · D: 100 - 31 = $69 -> 3 wins, 7,866
	//   single: A outbid · B $31 >= $3 not sent · C 50 - 31 = $19 (15.5 > 12) · D $69 -> 2 wins, 8,800
	//   -> here the batch wins one more race but EARNS LESS: it pays the tip on 700k gas for $53 of profit
	f := by["flat 15.5 gwei"]
	if f.Won != 3 || f.Plans != 2 || f.FeeRaces != 3 || f.FeeWon != 2 || f.NetCents != 7866 || f.Skipped != 0 {
		t.Fatalf("flat: %+v", f)
	}
	if f.Single.Won != 2 || f.Single.NetCents != 8800 || f.Single.Skipped != 1 {
		t.Fatalf("flat single: %+v", f.Single)
	}

	var buf bytes.Buffer
	writeBidSweepBatch(&buf, rows, base, 200_000, 100_000)
	for _, want := range []string{"BATCH mode", "cap 17 gwei", "$285.56", "+2 wins, +$39.56", "+1 wins, -$9.34", "0.01789", "$47.74", "ASSUMED", "NOT on the tape"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("table misses %q:\n%s", want, buf.String())
		}
	}
	buf.Reset()
	writeBidSweepBatchCSV(&buf, rows)
	if n := strings.Count(buf.String(), "\n"); n != 9 {
		t.Fatalf("csv: %d lines, want header + 8", n)
	}
}

// What is left after the lost borrowers is below zero -> minProfit reverts the tx: no win is booked.
func TestBidSweepBatchLeftoverBelowZero(t *testing.T) {
	rs := batchFixture()[:2] // A (winner 16 gwei) + B ($3, winner 15 gwei)
	// flat 15.5: gas 600k -> 12 cents, tip 15.5e9 x 600k = 9.3e15 wei = $37.20 · A lost, B alone: 310 - 12 - 3,720 < 0
	r := bidSweepBatchRun(rs, sweepRules(bid.Rule{ShareBps: 2000, FloorWei: g, CapWei: 20 * g})[:1], 2, 0, 100_000)[0]
	if r.Txs != 1 || r.Won != 0 || r.Plans != 0 || r.NetCents != 0 || r.WorstMax != 3732 || r.LostMax != 3732 {
		t.Fatalf("%+v", r)
	}
}

// No two races share a market and a block -> batch mode must give exactly the single-tx sweep.
func TestBidSweepBatchEqualsSingleWithoutGroups(t *testing.T) {
	rules := sweepRules(bid.Rule{ShareBps: 2000, FloorWei: g, CapWei: 20 * g})
	for i, r := range bidSweepBatchRun(sweepFixture(), rules, 2, 200_000, 150_000) {
		s := r.Single
		if r.Won != s.Won || r.NetCents != s.NetCents || r.TipCents != s.TipCents || r.Plans != s.Plans || r.Skipped != s.Skipped || r.InTime != s.InTime ||
			r.FeeRaces != s.FeeRaces || r.FeeWon != s.FeeWon || r.WorstMax != s.WorstMax || r.LostMax != s.LostMax || r.LaneMaxWei.Cmp(s.LaneMaxWei) != 0 || r.SizeMax != 1 {
			t.Fatalf("rule %d %s: batch %+v != single %+v", i, r.Name, r.sweepRow, s)
		}
	}
}

// The contract takes at most 32 borrowers: 40 races of one market in one block = 2 txs (32 + 8).
func TestBidSweepBatchMax32(t *testing.T) {
	var rs []btResult
	for i := 0; i < 40; i++ {
		rs = append(rs, btResult{Race: btRace{Block: 103, Class: ClsSeen, Key: fmt.Sprintf("0xm:0x%02d", i)}, Win: btWinner{Known: true},
			Plan: &btSend{Seq: i + 1, Block: 100, Waiting: true, Liqs: 1, NetCents: 1000, GasCents: 10, GasUnits: 500_000, NativeUSD: 4000}})
	}
	gs := batchGroups(rs)
	if len(gs) != 2 || gs[0].liqs != 32 || gs[1].liqs != 8 {
		t.Fatalf("groups %d", len(gs))
	}
}
