package liquidation

import (
	"context"
	"encoding/hex"
	"github.com/dumidu/mev-sim/internal/bid"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/liq"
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
	if len(ops) != 1 || !strings.HasPrefix(ops[0].Key, "v:") || !strings.HasSuffix(ops[0].Key, ":r8") {
		t.Fatalf("ops %+v", ops)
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
	if !ok || c.Key != ops[0].Key || c.Head.Number != 500 || len(c.Preds) != 3 || tx.Deadline != 1_360 {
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
