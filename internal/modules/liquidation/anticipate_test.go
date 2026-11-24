package liquidation

import (
	"bytes"
	"context"
	"encoding/hex"
	"github.com/dumidu/mev-sim/internal/bid"
	"math"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/liqtx"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/holiman/uint256"
)

// The test position of m1_test.go (10 WETH, 18,000 USDC debt, LLTV 86 %) behind a Chainlink oracle
// price = answer x 1e16 (answer 8 decimals: 2,200e8 -> 2.2e27 = $2,200). Healthy at $2,200.
// Hand trigger (EXACT, Morpho rounding): borrowed = toAssetsUp(18e15 shares) = 18,000,000,000;
// maxBorrow = floor(floor(10e18 x answer x 1e16 / 1e36) x 0.86): the value floors to 0.1 x answer
// rounded down, so 209,302,325,589 -> 20,930,232,558 x 0.86 = 17,999,999,999 (liquidatable) and
// 209,302,325,590 -> 18,000,000,000 (healthy). X = 209,302,325,589 (~$2,093.02).
func waiting(t *testing.T) (*oracle.Oracle, liq.MorphoHit, validity.Trigger) {
	h := hit(t)
	o := &oracle.Oracle{Kind: oracle.KindChainlinkV2, Scale: *uint256.NewInt(1e16), BaseAssets: *uint256.NewInt(1), QuoteAssets: *uint256.NewInt(1)}
	o.Feeds[0] = &oracle.Feed{Answer: *uint256.NewInt(2200e8)}
	tr, err := validity.FindTrigger(o, 0, &h.Pos, &h.Market)
	if err != nil || tr.AlreadyIn {
		t.Fatalf("trigger: %v %+v", err, tr)
	}
	if x := tr.Answer.Uint64(); x != 209_302_325_589 {
		t.Fatalf("trigger %d, hand 209,302,325,589", x)
	}
	return o, h, tr
}

func TestVirtualHit(t *testing.T) {
	o, h, tr := waiting(t)
	v, err := VirtualHit(o, tr, h.Key, &h.Pos, &h.Market)
	if err != nil {
		t.Fatal(err)
	}
	want := new(uint256.Int).Mul(&tr.Answer, uint256.NewInt(1e16))
	if !v.Price.Eq(want) || v.Health.Healthy || v.Liq.SeizedAssets.IsZero() || v.Liq.RepaidAssets.Uint64() < 17_999_000_000 {
		t.Fatalf("price %s healthy %v repaid %s", v.Price.Dec(), v.Health.Healthy, v.Liq.RepaidAssets.Dec())
	}
	// one unit above the trigger the position is healthy -> no virtual hit (exact edge)
	up := tr
	up.Answer.AddUint64(&tr.Answer, 1)
	if _, err := VirtualHit(o, up, h.Key, &h.Pos, &h.Market); err == nil {
		t.Fatal("healthy at X+1 must be refused")
	}
	if _, err := VirtualHit(o, validity.Trigger{AlreadyIn: true}, h.Key, &h.Pos, &h.Market); err == nil {
		t.Fatal("already liquidatable = a normal tx")
	}
}

// End to end: virtual hit -> Detect -> Simulate -> Build gives a tx that WAITS: 3 predicates, 360 s deadline.
func TestWaitingTx(t *testing.T) {
	o, h, tr := waiting(t)
	v, err := VirtualHit(o, tr, h.Key, &h.Pos, &h.Market)
	if err != nil {
		t.Fatal(err)
	}
	m := New(Config{Liquidator: morpho.Addr{0x77}, MinGrossUSD: 1}, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
	blk := chain.Header{Number: 500, Timestamp: 1_000, BaseFee: 5_000_000}
	w := Watch{Aggregator: "0xagg", TxSlotBase: 43, NextRound: 8, Morpho: "0xmorpho", Trigger: tr}
	ops := m.Detect(context.Background(), strategy.Event{Payload: &Anticipated{Block: blk, Hits: []liq.MorphoHit{v}, Watches: []Watch{w}}})
	if len(ops) != 1 || !strings.HasPrefix(ops[0].Key, "v:") || !strings.HasSuffix(ops[0].Key, ":r8") || !ops[0].Waiting {
		t.Fatalf("ops %+v (a waiting chance must say so: validity-only refuses the others before Simulate)", ops)
	}
	p, err := m.Simulate(context.Background(), ops[0])
	if err != nil {
		t.Fatal(err)
	}
	tx, err := m.Build(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := tx.Cond.(*validity.Cond)
	// the lane key is the position without the round (one position = one lane across rounds)
	if !ok || c.Key != strings.TrimSuffix(ops[0].Key, ":r8") || c.Head.Number != 500 || len(c.Preds) != 3 || tx.Deadline != 1_360 {
		t.Fatalf("cond %+v deadline %d", tx.Cond, tx.Deadline)
	}
	// predicate 2 = "answer of round 8 <= X"; predicate 3 = the position word as it is now
	slot := validity.TransmissionSlot(43, 8)
	if c.Preds[1].Params["op"] != "<=" || c.Preds[1].Params["value"] != tr.Answer.Hex() || c.Preds[1].Params["slot"] != slot.Hex() {
		t.Fatalf("pred 2 %+v", c.Preds[1])
	}
	pw := validity.MorphoPositionWord(&h.Pos)
	if c.Preds[2].Params["value"] != pw.Hex() || c.Preds[2].Params["address"] != "0xmorpho" {
		t.Fatalf("pred 3 %+v", c.Preds[2])
	}
	// 2026-11-13: the plan names its round (aggregator, slot base 43, round 8) so the sender can roll it to round 9
	if c.Round == nil || c.Round.R != 8 || c.Round.Base != 43 || !strings.EqualFold(c.Round.Aggregator, c.Preds[1].Params["address"]) {
		t.Fatalf("round %+v", c.Round)
	}
	// a normal hit still builds a normal tx
	pn, _ := m.Simulate(context.Background(), detectOne(t, New(Config{MinGrossUSD: 1}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})))
	if txn, _ := New(Config{Liquidator: morpho.Addr{0x77}}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{}).Build(context.Background(), pn); txn.Cond != nil {
		t.Fatal("a normal hit must not carry validity conditions")
	}
}

// PlanInfo (W6.1 shadow races): which positions a plan covers, its tip, waiting or not; also for a plan
// dropped before Simulate (only the opportunity is known).
func TestPlanInfo(t *testing.T) {
	o, h, tr := waiting(t)
	v, _ := VirtualHit(o, tr, h.Key, &h.Pos, &h.Market)
	m := New(Config{Liquidator: morpho.Addr{0x77}, MinGrossUSD: 1}, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
	ops := m.Detect(context.Background(), strategy.Event{Payload: &Anticipated{Block: chain.Header{Number: 5, BaseFee: 1},
		Hits: []liq.MorphoHit{v}, Watches: []Watch{{Trigger: tr}}}})
	keys, _, waiting, ok := PlanInfo(strategy.Plan{Opp: ops[0]}) // dropped before Simulate
	if !ok || !waiting || len(keys) != 1 || keys[0] != h.Key {
		t.Fatalf("from the opportunity: %v %v %v", keys, waiting, ok)
	}
	p, _ := m.Simulate(context.Background(), ops[0])
	keys, _, waiting, ok = PlanInfo(p)
	if !ok || !waiting || keys[0] != h.Key {
		t.Fatal("from the plan")
	}
	if _, _, _, ok := PlanInfo(strategy.Plan{}); ok {
		t.Fatal("not an M1 plan")
	}
}

// lane priority: NET x closeness; 0.5 % away = half, 2 % away = a fifth (hand-computed)
func TestLanePriority(t *testing.T) {
	for _, c := range []struct {
		net  int64
		gap  float64
		want int64
	}{{10_000, 0, 10_000}, {10_000, 0.005, 5_000}, {10_000, 0.02, 2_000}, {10_000, -0.01, 10_000}, {0, 0, 0}, {-5, 0, 0},
		{30_000, 0.01, 10_000}} { // $300 one step further away = $100 next to its trigger
		if got := LanePriority(c.net, c.gap); got != c.want {
			t.Errorf("LanePriority(%d, %v) = %d, want %d", c.net, c.gap, got, c.want)
		}
	}
}

// BidWaiting: a waiting plan bids with its own share (same floor / cap), a normal hit keeps Bid.
// The tip per gas is linear in the share (floor and cap not binding here): 10x the share = ~10x the tip.
func TestWaitingBidRule(t *testing.T) {
	o, h, tr := waiting(t)
	v, err := VirtualHit(o, tr, h.Key, &h.Pos, &h.Market)
	if err != nil {
		t.Fatal(err)
	}
	blk := chain.Header{Number: 500, Timestamp: 1_000, BaseFee: 5_000_000}
	w := Watch{Aggregator: "0xagg", TxSlotBase: 43, NextRound: 8, Morpho: "0xmorpho", Trigger: tr}
	tipOf := func(cfg Config) uint64 {
		m := New(cfg, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
		ops := m.Detect(context.Background(), strategy.Event{Payload: &Anticipated{Block: blk, Hits: []liq.MorphoHit{v}, Watches: []Watch{w}}})
		p, err := m.Simulate(context.Background(), ops[0])
		if err != nil {
			t.Fatal(err)
		}
		return p.Payload.(*plan).tipWei
	}
	normal := bid.Rule{ShareBps: 100, FloorWei: 1, CapWei: 1e15}
	wait := normal
	wait.ShareBps = 1_000
	a := tipOf(Config{MinGrossUSD: 1, Bid: normal})
	b := tipOf(Config{MinGrossUSD: 1, Bid: normal, BidWaiting: wait})
	if a == 0 || b < 10*a || b > 10*a+10 {
		t.Fatalf("waiting tip %d should be ~10 x %d", b, a)
	}
	// the normal path ignores BidWaiting
	m := New(Config{MinGrossUSD: 1, Bid: normal, BidWaiting: wait}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	pn, err := m.Simulate(context.Background(), detectOne(t, m))
	m0 := New(Config{MinGrossUSD: 1, Bid: normal}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	p0, err0 := m0.Simulate(context.Background(), detectOne(t, m0))
	if err != nil || err0 != nil || pn.Payload.(*plan).tipWei != p0.Payload.(*plan).tipWei {
		t.Fatalf("normal tip must not change: %v %v", err, err0)
	}
}

// X4: P(hit within t) = 2 Phi(-d / (sigma sqrt t)). With d = 1.96 sigma sqrt t -> 5 %; d = sigma sqrt t -> 31.73 %.
func TestFirstPassage(t *testing.T) {
	sigma, win := 0.001, 20.0
	st := sigma * math.Sqrt(win)
	gap := 1 - math.Exp(-1.96*st)
	if p := FirstPassageProb(gap, sigma, win); math.Abs(p-0.05) > 1e-3 {
		t.Fatalf("1.96 sigma away: %v", p)
	}
	if p := FirstPassageProb(1-math.Exp(-st), sigma, win); math.Abs(p-0.3173) > 1e-3 {
		t.Fatalf("1 sigma away: %v", p)
	}
	if FirstPassageProb(0, sigma, win) != 1 || FirstPassageProb(1, sigma, win) != 0 || FirstPassageProb(0.01, 0, win) != 0 {
		t.Fatal("edges")
	}
	if got := FirstPassagePriority(10_000, gap, sigma, win); math.Abs(float64(got)-5e8) > 1e7 {
		t.Fatalf("priority %d ~ 10,000 cents x 5 %% x 1e6", got)
	}
	// model choice: first-passage with a sigma, closeness without one
	m := New(Config{LaneModel: "first-passage"}, env{}, quoter{}, gas{}, nil)
	if m.lanePriority(10_000, &Watch{Gap: gap, Sigma: sigma}) != FirstPassagePriority(10_000, gap, sigma, 20) {
		t.Fatal("first-passage model")
	}
	if m.lanePriority(10_000, &Watch{Gap: 0.005}) != LanePriority(10_000, 0.005)*1_000_000 {
		t.Fatal("no sigma -> closeness fallback on the first-passage scale")
	}
	// same scale: a $100 plan right at its trigger (closeness 1, no sigma) vs a $100 plan with P = 5 %
	if m.lanePriority(10_000, &Watch{Gap: 0}) <= m.lanePriority(10_000, &Watch{Gap: gap, Sigma: sigma}) {
		t.Fatal("a sure plan without sigma must outrank a 5 % plan with sigma")
	}
	if New(Config{}, env{}, quoter{}, gas{}, nil).lanePriority(10_000, &Watch{Gap: 0.005, Sigma: 1}) != 5_000 {
		t.Fatal("default model = closeness")
	}
}

// rquoter: the test quoter that can also quote on ONE route (X6); the formula ignores the route.
type rquoter struct{ quoter }

func (q rquoter) SellOn(ctx context.Context, _ dexquote.Route, amounts []*uint256.Int, h string) ([]*uint256.Int, error) {
	s, err := q.quoter.Sell(ctx, morpho.Addr{}, morpho.Addr{}, amounts, h)
	if err != nil {
		return nil, err
	}
	out := make([]*uint256.Int, len(s))
	for i := range s {
		out[i] = s[i].Out
	}
	return out, nil
}

// X6 fixture: 3 waiting positions of one market on the same feed round (the same hand-made position, 3 users),
// on-chain gaps 0.1 %, 0.3 % and 1.2 %.
func batchEvent(t *testing.T) *Anticipated {
	o, h, tr := waiting(t)
	blk := chain.Header{Number: 500, Timestamp: 1_000, BaseFee: 5_000_000, Hash: "0xb"}
	ev := &Anticipated{Block: blk}
	for i, gap := range []float64{0.003, 0.001, 0.012} { // not sorted on purpose
		k := h.Key
		k.User = morpho.Addr{byte(0xa0 + i)}
		v, err := VirtualHit(o, tr, k, &h.Pos, &h.Market)
		if err != nil {
			t.Fatal(err)
		}
		ev.Hits = append(ev.Hits, v)
		ev.Watches = append(ev.Watches, Watch{Aggregator: "0xagg", TxSlotBase: 43, NextRound: 8, Morpho: "0xmorpho",
			Trigger: tr, Gap: gap, ChainGap: gap})
	}
	return ev
}

func TestWaitBatchGrouping(t *testing.T) {
	ev := batchEvent(t)
	off := New(Config{MinGrossUSD: 1}, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
	if ops := off.Detect(context.Background(), strategy.Event{Payload: ev}); len(ops) != 3 {
		t.Fatalf("batching off: one plan per position, got %d", len(ops))
	}
	on := New(Config{MinGrossUSD: 1, WaitBatch: true}, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
	ops := on.Detect(context.Background(), strategy.Event{Payload: ev})
	// step 0.5 %: the 0.1 % and 0.3 % positions fire together; the 1.2 % one is alone
	if len(ops) != 2 || len(ops[0].Payload.(*cand).hits) != 2 || len(ops[1].Payload.(*cand).hits) != 1 {
		t.Fatalf("groups: %d ops", len(ops))
	}
	first := ops[0].Payload.(*cand)
	if first.hits[0].Key.User != (morpho.Addr{0xa1}) || first.watch.ChainGap != 0.001 || len(ops[0].Groups) != 2 ||
		!strings.Contains(ops[0].Key, morpho.Addr{0xa1}.String()) {
		t.Fatalf("the closest position leads the batch and names it: %s", ops[0].Key)
	}
	// far leaders: a 1.2 % leader only takes positions <= max(1.2 %, 0.5 %) away -> 1.2 % / 1.25 % / 3 % = 3 singles
	ev.Watches[0].ChainGap, ev.Watches[1].ChainGap, ev.Watches[2].ChainGap = 0.012, 0.0125, 0.03
	if ops := on.Detect(context.Background(), strategy.Event{Payload: ev}); len(ops) != 3 {
		t.Fatalf("far leaders: 3 singles, got %d ops", len(ops))
	}
	ev.Watches[1].ChainGap = 0.012 // the same trigger distance as the leader -> they fire together
	if ops := on.Detect(context.Background(), strategy.Event{Payload: ev}); len(ops) != 2 || len(ops[0].Payload.(*cand).hits) != 2 {
		t.Fatalf("equal gaps batch together, got %d ops", len(ops))
	}
}

// The batch's minProfit is what the FIRST borrower alone earns on the batch route (minus the slippage buffer):
// a fire where the others are skipped can never revert on LowProfit. Without a RouteQuoter: the first alone.
func TestWaitBatchGuaranteesTheFirst(t *testing.T) {
	ev := batchEvent(t)
	cfg := Config{MinGrossUSD: 1, WaitBatch: true, SlipBps: 100, Liquidator: morpho.Addr{0x77}}
	m := New(cfg, env{}, rquoter{quoter{px: 2090}}, gas{wei: 1e14}, router{})
	ops := m.Detect(context.Background(), strategy.Event{Payload: ev})
	p, err := m.Simulate(context.Background(), ops[0])
	if err != nil {
		t.Fatal(err)
	}
	pl := p.Payload.(*plan)
	if len(pl.liqs) != 2 {
		t.Fatalf("a batch of 2, got %d", len(pl.liqs))
	}
	// hand: first-only out at the same quote formula, cut to the trigger price (A4-2: the first is 0.1 % away
	// = 10 bps), minus its repay, minus 1 % of the out
	l0 := pl.liqs[0]
	out0, _ := rquoter{quoter{px: 2090}}.SellOn(context.Background(), dexquote.Route{}, []*uint256.Int{&l0.SeizedAssets}, "")
	out0[0] = new(uint256.Int).Div(new(uint256.Int).Mul(out0[0], uint256.NewInt(9_990)), uint256.NewInt(10_000))
	want := new(uint256.Int).Sub(out0[0], &l0.RepaidAssets)
	want.Sub(want, new(uint256.Int).Div(new(uint256.Int).Mul(out0[0], uint256.NewInt(100)), uint256.NewInt(10_000)))
	if !pl.minProfit.Eq(want) {
		t.Fatalf("minProfit %s, want the first alone %s", pl.minProfit.Dec(), want.Dec())
	}
	all := new(uint256.Int).Sub(pl.sale.Out, &pl.repaid)
	if !pl.minProfit.Lt(all) {
		t.Fatal("the guarantee must be below what the whole batch earns")
	}
	tx, err := m.Build(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := tx.Cond.(*validity.Cond); !ok || len(c.Preds) != 3 || tx.GasLimit != m.GasLimit(2) {
		t.Fatalf("one waiting tx: the first's 3 predicates, batch gas limit; got %+v %d", tx.Cond, tx.GasLimit)
	}
	// no RouteQuoter -> no batch: the first alone
	m2 := New(cfg, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
	p2, err := m2.Simulate(context.Background(), m2.Detect(context.Background(), strategy.Event{Payload: batchEvent(t)})[0])
	if err != nil || len(p2.Payload.(*plan).liqs) != 1 || len(p2.Opp.Groups) != 1 {
		t.Fatalf("fallback to the first alone: %v", err)
	}
}

// X2: the experiment arm is FNV-1a(lowercase 0x address) mod n, the SAME numbers tools/test_bid_experiment.py checks
// (cross-language parity: 0x..aa -> 4147608831 -> arm 3 of 4; Anvil #0 -> 2760290792 -> arm 0 of 4).
func TestArmOfMatchesPython(t *testing.T) {
	var aa morpho.Addr
	aa[19] = 0xaa
	var anvil morpho.Addr
	b, _ := hex.DecodeString("f39fd6e51aad88f6f4ce6ab8827279cfffb92266")
	copy(anvil[:], b)
	if ArmOf(aa, 4) != 3 || ArmOf(anvil, 4) != 0 || ArmOf(aa, 1) != 0 || ArmOf(aa, 0) != 0 {
		t.Fatalf("arms %d %d", ArmOf(aa, 4), ArmOf(anvil, 4))
	}
}

// X2: with levels, a waiting plan bids its borrower's level; normal hits keep Bid.
func TestBidLevelsPickTheArm(t *testing.T) {
	o, h, tr := waiting(t)
	v, err := VirtualHit(o, tr, h.Key, &h.Pos, &h.Market)
	if err != nil {
		t.Fatal(err)
	}
	blk := chain.Header{Number: 500, Timestamp: 1_000, BaseFee: 5_000_000}
	w := Watch{Aggregator: "0xagg", TxSlotBase: 43, NextRound: 8, Morpho: "0xmorpho", Trigger: tr}
	normal := bid.Rule{ShareBps: 100, FloorWei: 1, CapWei: 1e15}
	tipOf := func(cfg Config) uint64 {
		m := New(cfg, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
		ops := m.Detect(context.Background(), strategy.Event{Payload: &Anticipated{Block: blk, Hits: []liq.MorphoHit{v}, Watches: []Watch{w}}})
		p, err := m.Simulate(context.Background(), ops[0])
		if err != nil {
			t.Fatal(err)
		}
		return p.Payload.(*plan).tipWei
	}
	arm := ArmOf(v.Key.User, 3)
	levels := []uint64{100, 100, 100}
	levels[arm] = 1_000 // only this borrower's arm bids 10x
	base := tipOf(Config{MinGrossUSD: 1, Bid: normal})
	got := tipOf(Config{MinGrossUSD: 1, Bid: normal, BidLevels: levels})
	if got < 10*base || got > 10*base+10 {
		t.Fatalf("arm %d: tip %d should be ~10 x %d", arm, got, base)
	}
	levels[arm] = 100
	if tipOf(Config{MinGrossUSD: 1, Bid: normal, BidLevels: levels}) != base {
		t.Fatal("same level = same tip")
	}
}

// AUDIT A4-2: a waiting tx fires AFTER the price fell to the trigger, so the collateral is sold at about the
// trigger price, not at the price the plan was quoted at. Position of waiting(): X = $2,093.02. Oracle and
// DEX now at $2,125 (gap 1.5 %, inside -m1-wait-near 2 %). The sale at the fire moment (DEX = $2,093):
//
//	seized  = 18,000 x 1.04384 / 2,093.02            = 8.977 WETH (virtual hit, EXACT in the code)
//	profit  = 8.977 x 2,093 - 18,000                 = ~ $789   <- what the contract will measure
//	old min = 8.977 x 2,125 x (1 - 0.5 %) - 18,000   = ~ $981   <- LowProfit revert, the whole gas is paid
func TestWaitingMinProfitHoldsAtTheTrigger(t *testing.T) {
	o, h, _ := waiting(t)
	o.Feeds[0].Answer = *uint256.NewInt(2125e8)
	tr, err := validity.FindTrigger(o, 0, &h.Pos, &h.Market)
	if err != nil || tr.AlreadyIn {
		t.Fatal(err)
	}
	v, err := VirtualHit(o, tr, h.Key, &h.Pos, &h.Market)
	if err != nil {
		t.Fatal(err)
	}
	gap := 1 - 2093.02325589/2125.0
	m := New(Config{Liquidator: morpho.Addr{0x77}, MinGrossUSD: 1, SlipBps: 50}, env{}, quoter{px: 2125}, gas{wei: 1e14}, router{})
	w := Watch{Aggregator: "0xagg", TxSlotBase: 43, NextRound: 8, Morpho: "0xmorpho", Trigger: tr, Gap: gap, ChainGap: gap}
	ops := m.Detect(context.Background(), strategy.Event{Payload: &Anticipated{Block: chain.Header{Number: 500, Timestamp: 1_000, BaseFee: 5_000_000},
		Hits: []liq.MorphoHit{v}, Watches: []Watch{w}}})
	p, err := m.Simulate(context.Background(), ops[0])
	if err != nil {
		t.Fatal(err)
	}
	pl := p.Payload.(*plan)
	// the same collateral sold when the DEX is at the trigger price ($2,093 per WETH, floor)
	var seized uint256.Int
	for i := range pl.liqs {
		seized.Add(&seized, &pl.liqs[i].SeizedAssets)
	}
	at, _ := quoter{px: 2093}.Sell(context.Background(), weth, usdc, []*uint256.Int{&seized}, "")
	profit := new(uint256.Int).Sub(at[0].Out, &pl.repaid)
	if profit.Lt(&pl.minProfit) {
		t.Fatalf("fires and reverts LowProfit: profit at the trigger price %s < minProfit %s (USDC units)", profit.Dec(), pl.minProfit.Dec())
	}
	// and the NET the Runner sees is the NET at the trigger price, not at today's price (ESTIMATED, +- $5)
	want := cents(amount(profit, 6) - 1e14/1e18*2000)
	if d := p.NetCents - want; d > 500 || d < -500 {
		t.Fatalf("NET %d c, at the trigger price %d c", p.NetCents, want)
	}
}

// a waiting plan without a gap (0) and a normal plan are priced as before
func TestAtTrigger(t *testing.T) {
	out := uint256.NewInt(1_000_000)
	if atTrigger(out, 0).Uint64() != 1_000_000 || atTrigger(out, -1).Uint64() != 1_000_000 {
		t.Fatal("no gap = no cut")
	}
	if atTrigger(out, 0.01501).Uint64() != 984_900 { // 150.1 bps -> rounded UP to 151 bps
		t.Fatalf("got %d", atTrigger(out, 0.01501).Uint64())
	}
	if !atTrigger(out, 2).IsZero() || atTrigger(nil, 0.5) != nil {
		t.Fatal("clamp / nil")
	}
	if out.Uint64() != 1_000_000 {
		t.Fatal("the quote itself must not change")
	}
}

func TestWaitViewOnlyForWaitingPlans(t *testing.T) {
	if _, _, _, _, ok := WaitView(strategy.Plan{}); ok {
		t.Fatal("an empty plan is not a waiting plan")
	}
	h := hit(t)
	pl := &plan{c: &cand{hits: []liq.MorphoHit{h}, watch: &Watch{ChainGap: 0.0018, Sigma: 0.0004, Trigger: validity.Trigger{Below: true}}}}
	mk, gap, below, p20, ok := WaitView(strategy.Plan{Payload: pl})
	if !ok || mk.LoanToken != usdc || gap != 0.0018 || !below {
		t.Fatalf("view %v %v %v %v", mk.LoanToken, gap, below, ok)
	}
	if want := FirstPassageProb(0.0018, 0.0004, 20); p20 != want || p20 <= 0 || p20 >= 1 {
		t.Fatalf("p20 %v want %v", p20, want)
	}
	pl.c.watch.Sigma = 0
	if _, _, _, p20, _ := WaitView(strategy.Plan{Payload: pl}); p20 != -1 {
		t.Fatal("no volatility yet = -1")
	}
}

// W6.6 step 2: an SVR leftover plan. The primary round 2242 of an SVR feed answered 209,000,000,000 ($2,090)
// while the oracle still shows $2,200 (hidden until the auction tx writes latestSecondaryRoundId = 2242).
// 209,000,000,000 <= X = 209,302,325,589 (waiting(): the hand trigger) -> liquidatable at that answer.
// The tx waits on slot 13 bits 80..111 == 2242 << 80 + the position word; deadline = block time + 60 s (SVR default).
func TestSVRLeftoverTx(t *testing.T) {
	o, h, _ := waiting(t)
	tr := validity.Trigger{Feed: 0, Answer: *uint256.NewInt(209_000_000_000), Below: true}
	v, err := VirtualHit(o, tr, h.Key, &h.Pos, &h.Market)
	if err != nil {
		t.Fatal(err)
	}
	agg := "0x57b823541ab83ecdcd0b25a23d8fd572764d4ad9"
	w := Watch{Aggregator: agg, Morpho: "0xmorpho", Trigger: tr, NextRound: 2242, SVRRound: 2242, ChainGap: 0.05}
	m := New(Config{Liquidator: morpho.Addr{0x77}, MinGrossUSD: 1, Bid: bid.Rule{ShareBps: 1000, CapWei: 17e9},
		BidWaiting: bid.Rule{ShareBps: 4000, CapWei: 23e9}}, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
	blk := chain.Header{Number: 56_493_100, Timestamp: 1_000, BaseFee: 5_000_000}
	ops := m.Detect(context.Background(), strategy.Event{Payload: &Anticipated{Block: blk, Hits: []liq.MorphoHit{v}, Watches: []Watch{w}}})
	want := "v:" + h.Key.Market.String() + ":" + h.Key.User.String() + ":s2242"
	if len(ops) != 1 || ops[0].Key != want {
		t.Fatalf("ops %+v, want key %s", ops, want)
	}
	p, err := m.Simulate(context.Background(), ops[0])
	if err != nil {
		t.Fatal(err)
	}
	if !p.Waiting {
		t.Fatal("an SVR leftover plan is a waiting (validity) plan")
	}
	tx, err := m.Build(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := tx.Cond.(*validity.Cond)
	if !ok || c.Key != want || len(c.Preds) != 2 || tx.Deadline != 1_060 {
		t.Fatalf("cond %+v deadline %d", tx.Cond, tx.Deadline)
	}
	r := c.Preds[0].Params
	if r["address"] != agg || r["slot"] != "0xd" || r["op"] != "=" || r["value"] != "0x8c2"+strings.Repeat("0", 20) || !c.Preds[0].Await {
		t.Fatalf("round predicate %+v", r)
	}
	pw := validity.MorphoPositionWord(&h.Pos)
	if c.Preds[1].Params["value"] != pw.Hex() || c.Preds[1].Params["address"] != "0xmorpho" {
		t.Fatalf("position predicate %+v", c.Preds[1])
	}
	// the WAITING bid rule (40 % of NET, cap 23 gwei), not the normal one: same as every waiting plan
	_, tip, waitingPlan, _ := PlanInfo(p)
	if !waitingPlan || tip == 0 || tip > 23e9 {
		t.Fatalf("tip %d", tip)
	}
	if a, round, ok := SVRInfo(p); !ok || a != agg || round != 2242 {
		t.Fatalf("SVRInfo %q %d %v", a, round, ok)
	}
	// a plain waiting plan is not an SVR plan; its deadline stays 360 s
	if _, _, ok := SVRInfo(strategy.Plan{Opp: strategy.Opportunity{Payload: &cand{watch: &Watch{NextRound: 8}}}}); ok {
		t.Fatal("not an SVR plan")
	}
	// a shorter configured deadline wins; a LONGER SVR deadline never exceeds WaitDeadlineSec
	m2 := New(Config{Liquidator: morpho.Addr{0x77}, MinGrossUSD: 1, SVRDeadlineSec: 500, WaitDeadlineSec: 360}, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
	p2, _ := m2.Simulate(context.Background(), ops[0])
	if tx2, _ := m2.Build(context.Background(), p2); tx2.Deadline != 1_360 {
		t.Fatalf("deadline %d: never above WaitDeadlineSec", tx2.Deadline)
	}
}

// W6.6: the SVR sale is capped at the ORACLE value at round r (seized x price_r / 1e36), not cut by the
// visible -> r gap: round r already is the market price (the nodes saw it before the transmit), so the A4-2 cut
// would count the move twice. Hand numbers (TestSVRLeftoverTx): repay all 18,000 USDC seizes 18,000 x 1.04384 /
// 2,090 = 8.990 WETH; at $2,090 the sale is 18,789 USDC -> profit ~$789.
//
//	DEX $2,200 (lagging, still at the old price)  -> capped at $2,090: the same NET as a DEX at $2,090
//	DEX $2,000 (below the oracle)                  -> the quote holds: 17,980 < 18,000 repaid -> no margin
func TestSVRSaleCappedAtTheOracle(t *testing.T) {
	o, h, _ := waiting(t)
	tr := validity.Trigger{Feed: 0, Answer: *uint256.NewInt(209_000_000_000), Below: true}
	v, err := VirtualHit(o, tr, h.Key, &h.Pos, &h.Market)
	if err != nil {
		t.Fatal(err)
	}
	w := Watch{Aggregator: "0xagg", Morpho: "0xmorpho", Trigger: tr, NextRound: 2242, SVRRound: 2242, ChainGap: 0.05}
	blk := chain.Header{Number: 7, Timestamp: 1_000, BaseFee: 5_000_000}
	net := func(px uint64) (int64, error) {
		m := New(Config{Liquidator: morpho.Addr{0x77}, MinGrossUSD: 1}, env{}, quoter{px: px}, gas{wei: 1e14}, router{})
		ops := m.Detect(context.Background(), strategy.Event{Payload: &Anticipated{Block: blk, Hits: []liq.MorphoHit{v}, Watches: []Watch{w}}})
		p, err := m.Simulate(context.Background(), ops[0])
		return p.NetCents, err
	}
	n2090, err := net(2090)
	if err != nil || n2090 < 78_000 || n2090 > 79_500 {
		t.Fatalf("NET at $2,090 = %d cents (%v), hand ~$789 minus $0.20 gas", n2090, err)
	}
	if n2200, err := net(2200); err != nil || n2200 != n2090 {
		t.Fatalf("a DEX above the oracle is capped: NET %d vs %d (%v)", n2200, n2090, err)
	}
	if _, err := net(2000); err != ErrNoMargin {
		t.Fatalf("a DEX below the oracle keeps its quote: want ErrNoMargin, got %v", err)
	}
}

// W6.6 step 3: one round's SVR leftovers of one market = ONE batch tx, even with -m1-wait-batch off (1 lane =
// 1 batch). Gas = GasBase + the quoter's swap gas + GasPerExtra per extra borrower; hand: 175,000 + 146,413 +
// 2 x 150,000 = 621,413, limit x 1.5 = 932,119. Predicates = the round write + the FIRST borrower's position word.
func TestSVRLeftoversBatch(t *testing.T) {
	ev := batchEvent(t)
	tr := validity.Trigger{Feed: 0, Answer: *uint256.NewInt(209_000_000_000), Below: true}
	o, _, _ := waiting(t)
	for i := range ev.Hits {
		v, err := VirtualHit(o, tr, ev.Hits[i].Key, &ev.Hits[i].Pos, &ev.Hits[i].Market)
		if err != nil {
			t.Fatal(err)
		}
		ev.Hits[i] = v
		ev.Watches[i] = Watch{Aggregator: "0xagg", Morpho: "0xmorpho", Trigger: tr, NextRound: 2242, SVRRound: 2242, ChainGap: 0.05}
	}
	cfg := Config{MinGrossUSD: 1, Liquidator: morpho.Addr{0x77}, GasBase: 175_000, GasPerExtra: 150_000}
	m := New(cfg, env{}, rquoter{quoter{px: 2090, swapGas: 146_413}}, gasFor{gas{wei: 1e14}}, router{})
	ops := m.Detect(context.Background(), strategy.Event{Payload: ev})
	if len(ops) != 1 || len(ops[0].Payload.(*cand).hits) != 3 || len(ops[0].Groups) != 3 || !strings.HasSuffix(ops[0].Key, ":s2242") {
		t.Fatalf("one batch for the round, got %d ops", len(ops))
	}
	if ops[0].Payload.(*cand).hits[0].Key.User != ev.Hits[0].Key.User {
		t.Fatal("the batch keeps the planner's order: its first = the planner's first")
	}
	p, err := m.Simulate(context.Background(), ops[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Payload.(*plan).liqs) != 3 || p.GasUnits != 621_413 {
		t.Fatalf("liqs %d gas %d, hand 621,413", len(p.Payload.(*plan).liqs), p.GasUnits)
	}
	tx, err := m.Build(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	c := tx.Cond.(*validity.Cond)
	pw := validity.MorphoPositionWord(&ev.Hits[0].Pos)
	ps := validity.MorphoPositionSlot(ev.Hits[0].Key.Market, ev.Hits[0].Key.User)
	if tx.GasLimit != 932_119 || !bytes.Equal(tx.Data[:4], liqtx.SelLiquidateMorphoBatch[:]) || len(c.Preds) != 2 ||
		c.Preds[0].Params["slot"] != "0xd" || c.Preds[1].Params["slot"] != ps.Hex() || c.Preds[1].Params["value"] != pw.Hex() {
		t.Fatalf("limit %d preds %+v", tx.GasLimit, c.Preds)
	}
	// a normal waiting event with batching off stays one plan per position (unchanged)
	if ops := New(Config{MinGrossUSD: 1}, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{}).Detect(context.Background(),
		strategy.Event{Payload: batchEvent(t)}); len(ops) != 3 {
		t.Fatalf("normal plans: %d ops", len(ops))
	}
}

// W6.6 step 4: lane priority = the old priority (NET x closeness) x P(win at our tip) when the model answers,
// else unchanged. Hand: gap 0.5 % -> closeness half -> LanePriority(NET) = NET/2; x 0.25.
func TestLanePriorityTimesWinP(t *testing.T) {
	o, h, tr := waiting(t)
	v, _ := VirtualHit(o, tr, h.Key, &h.Pos, &h.Market)
	blk := chain.Header{Number: 500, Timestamp: 1_000, BaseFee: 5_000_000}
	w := Watch{Aggregator: "0xagg", TxSlotBase: 43, NextRound: 8, Morpho: "0xmorpho", Trigger: tr, Gap: 0.005, ChainGap: 0.005}
	build := func(winP func(float64, uint64) (float64, bool)) (strategy.Plan, int64) {
		m := New(Config{Liquidator: morpho.Addr{0x77}, MinGrossUSD: 1, BidWaiting: bid.Rule{ShareBps: 4000, CapWei: 23e9}, WinP: winP},
			env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
		ops := m.Detect(context.Background(), strategy.Event{Payload: &Anticipated{Block: blk, Hits: []liq.MorphoHit{v}, Watches: []Watch{w}}})
		p, err := m.Simulate(context.Background(), ops[0])
		if err != nil {
			t.Fatal(err)
		}
		tx, err := m.Build(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		return p, tx.Cond.(*validity.Cond).Priority
	}
	p, old := build(nil)
	if want := LanePriority(p.NetCents, 0.005); old != want || old <= 0 {
		t.Fatalf("no model: %d, want the old %d", old, want)
	}
	var gotGross float64
	var gotTip uint64
	_, quarter := build(func(g float64, tip uint64) (float64, bool) { gotGross, gotTip = g, tip; return 0.25, true })
	if quarter != old/4 {
		t.Fatalf("x 0.25: %d, want %d", quarter, old/4)
	}
	_, tip, _, _ := PlanInfo(p)
	if gotTip != tip || gotGross != float64(p.Opp.EstNetCents)/100 || gotGross <= 0 {
		t.Fatalf("asked with GROSS %v tip %d, want GROSS %v (the opportunity's) tip %d", gotGross, gotTip, float64(p.Opp.EstNetCents)/100, tip)
	}
	if _, same := build(func(float64, uint64) (float64, bool) { return 0.25, false }); same != old {
		t.Fatal("no answer for this size: the old priority")
	}
	if _, zero := build(func(float64, uint64) (float64, bool) { return 0, true }); zero != 0 {
		t.Fatal("a race we always lose: priority 0 (it may still park on a free lane)")
	}
}
