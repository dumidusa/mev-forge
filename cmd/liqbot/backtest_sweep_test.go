package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/bid"
)

// ETH $4,000 -> 1 cent = 2.5e12 wei. Every plan: 500,000 gas (limit 750,000), base fee 0.01 gwei, gas alone 10 cents.
//
//	A  waiting, NET before bid $200, same-block race, winner 16 gwei
//	B  waiting, NET before bid $3,   same-block race, winner 15 gwei
//	C  waiting, NET before bid $100, winner came blocks later (SEEN) -> parked tx first; a batch: wins 2 races
func sweepFixture() []btResult {
	mk := func(seq int, before int64) *btSend {
		return &btSend{Seq: seq, Block: 100, Waiting: true, Liqs: 1, NetCents: before - 50, TipCents: 50, GasCents: 60, TipWei: g,
			GasUnits: 500_000, BaseFee: 10_000_000, NativeUSD: 4000}
	}
	win := func(gw uint64) btWinner { return btWinner{Known: true, PrioOK: true, PrioWei: gw * g, Liqs: 1} }
	c := mk(3, 10_000)
	return []btResult{
		{Race: btRace{Block: 103, Class: ClsSameBlock, Pair: "A"}, Win: win(16), Plan: mk(1, 20_000)},
		{Race: btRace{Block: 103, Class: ClsSameBlock, Pair: "B"}, Win: win(15), Plan: mk(2, 300)},
		{Race: btRace{Block: 110, Class: ClsSeen, Pair: "C"}, Win: win(60), Plan: c},
		{Race: btRace{Block: 110, Class: ClsSeen, Pair: "C"}, Win: win(60), Plan: c},
		{Race: btRace{Block: 120, Race: "no-plan"}, Win: win(15), Verdict: vNoPlan}, // no in-time plan: not in the sweep
	}
}

func TestBidSweep(t *testing.T) {
	base := bid.Rule{ShareBps: 2000, FloorWei: 1 * g, CapWei: 20 * g}
	rules := sweepRules(base)
	if len(rules) != 8 || rules[0].Rule.FloorWei != 15_500_000_000 || rules[0].Rule.CapWei != 15_500_000_000 ||
		rules[1].Rule.CapWei != 17*g || rules[4].Rule.CapWei != 60*g || rules[5].Rule.ShareBps != 300 || rules[7].Rule.ShareBps != 2000 {
		t.Fatalf("rules %+v", rules)
	}
	rows := bidSweepRun(sweepFixture(), rules, 2, 200_000)
	by := map[string]sweepRow{}
	for _, r := range rows {
		by[r.Name] = r
	}

	// flat 15.5 gwei x 500k gas = 7.75e15 wei = $31.00 per tx
	//   A: NET 200 - 31 = 169 but 15.5 < 16 gwei -> outbid · B: $31 >= $3 -> not sent · C: 100 - 31 = $69, wins both races, counted once
	f := by["flat 15.5 gwei"]
	if f.InTime != 4 || f.Skipped != 1 || f.Won != 2 || f.Plans != 1 || f.FeeRaces != 1 || f.FeeWon != 0 || f.NetCents != 6900 || f.TipCents != 3100 {
		t.Fatalf("flat: %+v", f)
	}
	// lane: 750,000 x (4 x 0.01 + 15.5 gwei) = 750,000 x 15.54e9 = 1.1655e16 wei
	// worst: gas 10 + tip 3100 = 3110 cents · lost race at 200k of 500k gas: 3110 x 2/5 = 1244
	if f.TipP50Wei != 15_500_000_000 || f.LaneMaxWei.String() != "11655000000000000" || f.WorstMax != 3110 || f.LostMax != 1244 {
		t.Fatalf("flat per tx: tip %d lane %s worst %d lost %d", f.TipP50Wei, f.LaneMaxWei, f.WorstMax, f.LostMax)
	}

	// cap 17 (20 % of NET, floor 1):
	//   A: $40 = 1e16 wei / 500k = 20 gwei -> cap 17 > 16 -> WIN bid, cost 8.5e15 wei = $34, NET $166
	//   B: $0.60 -> 0.3 gwei -> floor 1 gwei = $2, NET $1, 1 < 15 gwei -> outbid
	//   C: $20 -> 10 gwei, NET $80 -> first
	c := by["cap 17 gwei"]
	if c.InTime != 4 || c.Skipped != 0 || c.Won != 3 || c.Plans != 2 || c.FeeRaces != 2 || c.FeeWon != 1 || c.NetCents != 16_600+8_000 || c.TipCents != 3400+2000 {
		t.Fatalf("cap 17: %+v", c)
	}
	// tips 17, 1, 10 gwei -> p50 10 · lane max 750,000 x 17.04e9 = 1.278e16 · worst max 10 + 3400
	if c.TipP50Wei != 10*g || c.LaneMaxWei.String() != "12780000000000000" || c.WorstMax != 3410 || c.WorstP50 != 2010 {
		t.Fatalf("cap 17 per tx: %+v", c)
	}

	// 3 % of NET (floor 1, cap 20): A $6 -> 3 gwei, outbid · B floor, outbid · C $3 -> 1.5 gwei = $3, NET $97 -> first
	s := by["3 % of NET"]
	if s.Won != 2 || s.Plans != 1 || s.FeeWon != 0 || s.NetCents != 9700 || s.TipCents != 300 {
		t.Fatalf("3 %%: %+v", s)
	}

	var buf bytes.Buffer
	writeBidSweep(&buf, rows, base, 200_000)
	for _, want := range []string{"flat 15.5 gwei", "cap 60 gwei", "20 % of NET", "$246.00", "0.01166", "$31.10", "$12.44", "OBSERVED", "ESTIMATED"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("table misses %q:\n%s", want, buf.String())
		}
	}
	buf.Reset()
	writeBidSweepCSV(&buf, rows)
	if n := strings.Count(buf.String(), "\n"); n != 9 {
		t.Fatalf("csv: %d lines, want header + 8", n)
	}
}

// A plan without a native price (not an M1 plan) cannot be re-priced: left out, never booked at $0.
func TestBidSweepSkipsUnpricedPlans(t *testing.T) {
	rs := sweepFixture()[:1]
	p := *rs[0].Plan
	p.NativeUSD = 0
	rs[0].Plan = &p
	if r := bidSweepRun(rs, sweepRules(bid.Rule{ShareBps: 300, FloorWei: g, CapWei: 6 * g}), 2, 0)[0]; r.InTime != 0 || r.Won != 0 || r.NetCents != 0 {
		t.Fatalf("%+v", r)
	}
}
