package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
)

const g = uint64(1e9) // 1 gwei

// Hand-made races, one per branch of the decision tree in backtest_eval.go.
func TestJudge(t *testing.T) {
	win15 := btWinner{Known: true, PrioOK: true, PrioWei: 15 * g, Gas: 2_889_000, Liqs: 27, From: "0x583dcf0000000000000000000000000000000001"}
	waiting := btSend{Seq: 1, Block: 100, Waiting: true, TipWei: 15*g + g/2, NetCents: 4900, Liqs: 1}
	cases := []struct {
		name    string
		race    btRace
		sends   []btSend
		win     btWinner
		delay   uint64
		verdict string
		won     bool
	}{
		// parked at 100, 2 blocks to reach the sequencer, the update + the winner in block 103: 15.5 > 15.0 gwei
		{"waiting plan out-bids the winner", btRace{Block: 103, Class: ClsSameBlock}, []btSend{waiting}, win15, 2, vWinBid, true},
		// same plan, but block 102: 100 + 2 is not < 102 -> our tx was not there yet
		{"one block too late", btRace{Block: 102, Class: ClsSameBlock}, []btSend{waiting}, win15, 2, vLate, false},
		{"equal fee = order unknown, not a win", btRace{Block: 103, Class: ClsSameBlock},
			[]btSend{{Seq: 2, Block: 100, Waiting: true, TipWei: 15 * g}}, win15, 2, vTie, false},
		{"winner bid 60 gwei", btRace{Block: 103, Class: ClsSameBlock}, []btSend{waiting},
			btWinner{Known: true, PrioOK: true, PrioWei: 60 * g, Liqs: 1}, 2, vOutbid, false},
		// SVR: the price is written inside the winner's tx, a parked validity tx never sees a public update first
		{"svr auction", btRace{Block: 103, Class: ClsSameBlock}, []btSend{waiting},
			btWinner{Known: true, PrioOK: true, PrioWei: 1, SVR: true, Liqs: 1}, 2, vSVR, false},
		// the winner came blocks AFTER the update (detector class SEEN): our parked tx is promoted first, the fee does not matter
		{"winner late, parked tx first", btRace{Block: 110, Class: ClsSeen}, []btSend{{Seq: 3, Block: 100, Waiting: true, TipWei: 1}},
			btWinner{Known: true, PrioOK: true, PrioWei: 60 * g, Liqs: 1}, 2, vWinFirst, true},
		{"normal plan lands before the winner's block", btRace{Block: 110, Class: ClsSeen}, []btSend{{Seq: 4, Block: 105, TipWei: 0}}, win15, 2, vWinFirst, true},
		{"no receipt = no claim", btRace{Block: 103, Class: ClsSameBlock}, []btSend{waiting}, btWinner{}, 2, vUnknown, false},
		{"runner dropped it", btRace{Block: 103, Race: "dropped", LastAction: "size 900000¢ above cap 200000¢"}, nil, win15, 2, vDropped, false},
		{"never seen", btRace{Block: 103, Race: "no-plan"}, nil, win15, 2, vNoPlan, false},
	}
	for _, c := range cases {
		got := judge(c.race, c.sends, c.win, c.delay, nil)
		if got.Verdict != c.verdict || got.Won != c.won {
			t.Errorf("%s: got %q won=%v, want %q won=%v", c.name, got.Verdict, got.Won, c.verdict, c.won)
		}
	}
}

// The NEWEST plan that was out in time is the one that counts (a re-priced plan replaces the parked one).
func TestPickPlanNewestInTime(t *testing.T) {
	sends := []btSend{{Seq: 1, Block: 90, TipWei: 1}, {Seq: 2, Block: 100, TipWei: 2}, {Seq: 3, Block: 102, TipWei: 3}}
	if p := pickPlan(sends, 103, 2); p == nil || p.Seq != 2 {
		t.Fatalf("got %+v, want the plan of block 100 (102 + 2 is not < 103)", p)
	}
	if p := pickPlan(sends, 105, 2); p == nil || p.Seq != 3 {
		t.Fatalf("got %+v, want the plan of block 102", p)
	}
	if p := pickPlan(sends, 92, 2); p != nil {
		t.Fatalf("got %+v, want none (90 + 2 is not < 92)", p)
	}
}

// 5 races: one batch plan (seq 1, NET $90) wins 3 of them, one single plan (seq 2, NET $10) wins 1, 1 is out-bid.
// NET = 90 + 10 = $100 (the batch counts ONCE) · top market cbXRP/USDC 90 % · biggest plan 90 %
// fee races = WIN bid x4... no: 3 batch wins + 1 single win are "WIN bid", + 1 outbid = 5 fee races, 4 beat.
func TestSummarizeCountsABatchOnce(t *testing.T) {
	batch := &btSend{Seq: 1, Block: 100, Waiting: true, Liqs: 3, NetCents: 9000, TipWei: 16 * g}
	single := &btSend{Seq: 2, Block: 100, Waiting: true, Liqs: 1, NetCents: 1000, TipWei: 16 * g}
	lost := &btSend{Seq: 3, Block: 100, Waiting: true, Liqs: 1, NetCents: 5000, TipWei: 16 * g}
	w := func(prio uint64) btWinner {
		return btWinner{Known: true, PrioOK: true, PrioWei: prio * g, Gas: 300_000, Liqs: 2}
	}
	rs := []btResult{
		{Race: btRace{Pair: "cbXRP/USDC"}, Plan: batch, Win: w(15), Verdict: vWinBid, Won: true},
		{Race: btRace{Pair: "cbXRP/USDC"}, Plan: batch, Win: w(15), Verdict: vWinBid, Won: true},
		{Race: btRace{Pair: "cbXRP/USDC"}, Plan: batch, Win: w(15), Verdict: vWinBid, Won: true},
		{Race: btRace{Pair: "WETH/USDC"}, Plan: single, Win: w(3), Verdict: vWinBid, Won: true},
		{Race: btRace{Pair: "WETH/USDC"}, Plan: lost, Win: w(60), Verdict: vOutbid},
	}
	s := summarize(rs)
	if s.Races != 5 || s.Won != 4 || s.Plans != 2 || s.NetCents != 10000 {
		t.Fatalf("races %d won %d plans %d net %d, want 5 / 4 / 2 / 10000", s.Races, s.Won, s.Plans, s.NetCents)
	}
	if s.TopMarket != "cbXRP/USDC" || s.TopMarketShare != 0.9 || s.TopPlanShare != 0.9 {
		t.Fatalf("concentration %s %.2f %.2f, want cbXRP/USDC 0.90 0.90", s.TopMarket, s.TopMarketShare, s.TopPlanShare)
	}
	if s.FeeRaces != 5 || s.Beat != 4 || s.OurTipP50 != 16*g || s.WinPrioP50 != 15*g || s.WinPrioP90 != 60*g {
		t.Fatalf("fee races %d beat %d ours %d winners %d / %d", s.FeeRaces, s.Beat, s.OurTipP50, s.WinPrioP50, s.WinPrioP90)
	}
	if s.P50 != 1000 && s.P50 != 9000 || s.P10 != 1000 || s.P90 != 9000 || s.GasWinP50 != 150_000 {
		t.Fatalf("quantiles %d %d %d gas %d", s.P10, s.P50, s.P90, s.GasWinP50)
	}
	if e := summarize(nil); e.Races != 0 || e.NetCents != 0 || e.TopMarket != "" {
		t.Fatalf("empty summary: %+v", e)
	}
}

// Live dry run vs replay: same key near the same block.
//
//	A  live dry-run @1000 NET 4900 · replay dry-run @1003 NET 4850 -> matched, same action, |diff| 50
//	B  live "size 9¢ above cap" @1000 · replay "size 8¢ above cap" @1004 -> same kind of drop
//	C  live dry-run @1000 · replay "net 5¢ below min" @1001 -> matched, DIFFERENT
//	D  live dry-run @1000 · replay only @1200 (tol 50) -> not found
//	E  live @5000: outside the replayed range, not counted
func TestCompareDecisions(t *testing.T) {
	live := []btDecision{{1000, "A", "dry-run", 4900}, {1000, "B", "size 9¢ above cap 5¢", 0}, {1000, "C", "dry-run", 300},
		{1000, "D", "dry-run", 100}, {5000, "E", "dry-run", 100}}
	bt := []btDecision{{1003, "A", "dry-run", 4850}, {900, "A", "dry-run", 1}, {1004, "B", "size 8¢ above cap 5¢", 0},
		{1001, "C", "net 5¢ below min 100¢", 5}, {1200, "D", "dry-run", 100}}
	c := compareDecisions(live, bt, 900, 2000, 50)
	if c.Live != 4 || c.Matched != 3 || c.SameAction != 2 || c.NetPairs != 1 || c.NetDiffP50 != 50 || len(c.Examples) != 2 {
		t.Fatalf("%+v", c)
	}
}

func TestRaceLineHasEveryNumber(t *testing.T) {
	r := judge(btRace{Block: 103, Pair: "cbXRP/USDC", Class: ClsSameBlock, Key: "0x12345678:0x00000000000000000000000000000000000000aa"},
		[]btSend{{Seq: 1, Block: 100, Waiting: true, Liqs: 1, TipWei: 15*g + g/2, NetCents: 4912}},
		btWinner{Known: true, PrioOK: true, PrioWei: 15 * g, Liqs: 27, From: "0x583dcf0000000000000000000000000000000001"}, 2, nil)
	l := r.line()
	for _, want := range []string{"block 103", "cbXRP/USDC", "plan waiting @100", "our bid 15.5000 gwei", "winner 15.0000 gwei", "batch 27", "WOULD WIN", "NET $49.12"} {
		if !strings.Contains(l, want) {
			t.Errorf("line misses %q: %s", want, l)
		}
	}
}

func TestBtRangeFromRacesCSV(t *testing.T) {
	p := filepath.Join(t.TempDir(), "races.csv")
	os.WriteFile(p, []byte("block,tx,key\n38000120,0xa,k1\n38000100,0xb,k2\n,0xc,k3\n38000900,0xd,k4\n"), 0o644)
	lo, hi, n, err := btRange(p)
	if err != nil || lo != 38000100 || hi != 38000900 || n != 3 {
		t.Fatalf("got %d..%d n=%d err=%v", lo, hi, n, err)
	}
}

// fakeM1 stands in for the module under the tap.
type fakeM1 struct{ deadline uint64 }

func (fakeM1) Name() string                                                  { return "m1" }
func (fakeM1) Detect(context.Context, strategy.Event) []strategy.Opportunity { return nil }
func (fakeM1) Simulate(context.Context, strategy.Opportunity) (strategy.Plan, error) {
	return strategy.Plan{}, nil
}
func (f fakeM1) Build(context.Context, strategy.Plan) (strategy.Tx, error) {
	return strategy.Tx{Deadline: f.deadline}, nil
}

// The tap must never change what the module returns, and must not record a plan it cannot name
// (a foreign payload) or one the Runner will refuse (no deadline).
func TestTapIsTransparent(t *testing.T) {
	tap := &btTap{Strategy: fakeM1{deadline: 9}, sends: map[string][]btSend{}}
	tap.Detect(context.Background(), strategy.Event{Block: 77})
	tx, err := tap.Build(context.Background(), strategy.Plan{NetCents: 5})
	if err != nil || tx.Deadline != 9 || tap.block != 77 || len(tap.sends) != 0 {
		t.Fatalf("tx %+v err %v block %d sends %d", tx, err, tap.block, len(tap.sends))
	}
	var k morpho.PosKey
	k.Market[0], k.User[19] = 0xab, 0x01
	if got := raceKey(k); got != "0xab000000:0x0000000000000000000000000000000000000001" {
		t.Fatalf("race key %q does not match the races.csv format", got)
	}
}
