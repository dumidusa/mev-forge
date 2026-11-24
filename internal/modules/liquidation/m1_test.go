package liquidation

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/bid"
	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/liqtx"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/holiman/uint256"
)

var (
	usdc = morpho.Addr{0x0c}
	weth = morpho.Addr{0x0e}
	user = morpho.Addr{0xbb}
)

func u(s string) uint256.Int { var x uint256.Int; _ = x.SetFromDecimal(s); return x }

// The position (hand-set): 10 WETH collateral at 2,000 USDC (oracle 2000e6 * 1e36 / 1e18 = 2e27),
// LLTV 86 % -> max borrow 17,200 USDC; debt 18,000 USDC -> unhealthy. Repaying all 18,000 seizes
// 18,000 x LIF / 2,000 WETH, LIF = 1 / (1 - 0.3 x 0.14) = 1.04384 -> 9.3946 WETH < 10: "repay all".
func hit(t *testing.T) liq.MorphoHit {
	t.Helper()
	m := morpho.Market{Params: morpho.MarketParams{LoanToken: usdc, CollateralToken: weth, Oracle: morpho.Addr{1},
		IRM: morpho.Addr{2}, LLTV: u("860000000000000000")},
		TotalBorrowAssets: u("18000000000"), TotalBorrowShares: u("18000000000000000")}
	p := morpho.Position{BorrowShares: u("18000000000000000"), Collateral: u("10000000000000000000")}
	price := u("2000000000000000000000000000")
	full, err := morpho.MaxLiq(&p, &m, &price)
	if err != nil {
		t.Fatal(err)
	}
	if full.BySeize || full.RepaidAssets.Uint64() != 18_000_000_000 {
		t.Fatalf("hand check: repay all 18,000 USDC, got %s by-seize %v", full.RepaidAssets.Dec(), full.BySeize)
	}
	return liq.MorphoHit{Key: morpho.PosKey{Market: m.Params.ID(), User: user}, Liq: full, Price: price, Market: m, Pos: p}
}

type env struct{ unverified bool }

func (e env) Token(a morpho.Addr) (float64, uint8, bool) {
	switch a {
	case usdc:
		return 1, 6, true
	case weth:
		return 2000, 18, true
	}
	return 0, 0, false
}
func (e env) Verified(morpho.ID, *morpho.Market) bool { return !e.unverified }
func (e env) NativeUSD() float64                      { return 2000 }

// quoter sells WETH at `px` USDC per WETH minus `impact` bps per whole WETH sold (concave, like a pool).
type quoter struct {
	px, impact uint64
	none       bool
	err        error
	swapGas    uint64 // W6.7: the quoter's gas estimate on every sale (0 = unknown)
}

func (q quoter) Sell(_ context.Context, _, _ morpho.Addr, amounts []*uint256.Int, _ string) ([]Sale, error) {
	if q.err != nil {
		return nil, q.err
	}
	out := make([]Sale, len(amounts))
	for i, a := range amounts {
		if q.none {
			continue
		}
		// out = a * px / 1e12 * (1 - impact * a / 1e18 / 10000)   [USDC units, rounded down]
		v := new(uint256.Int).Mul(a, uint256.NewInt(q.px))
		v.Div(v, uint256.NewInt(1e12))
		cut := new(uint256.Int).Mul(v, new(uint256.Int).Mul(a, uint256.NewInt(q.impact)))
		cut.Div(cut, new(uint256.Int).Mul(uint256.NewInt(1e18), uint256.NewInt(10_000)))
		out[i] = Sale{Out: v.Sub(v, cut), Route: dexquote.Route{}, SwapGas: q.swapGas}
	}
	return out, nil
}

// gas: wei per tx + perLiq for every extra borrower (batch)
type gas struct{ wei, perLiq uint64 }

func (g gas) Used(liqs int) uint64 { return 600_000 + 150_000*uint64(liqs-1) }

func (g gas) CostWei(_ context.Context, _ chain.Header, liqs int) (*uint256.Int, error) {
	return uint256.NewInt(g.wei + g.perLiq*uint64(liqs-1)), nil
}

// gasFor (W6.7) prices gas per unit: used x 1 gwei (no L1 fee), so a plan's own gas shows in its cost.
type gasFor struct{ gas }

func (g gasFor) CostWeiFor(_ context.Context, _ chain.Header, _ int, used uint64) (*uint256.Int, error) {
	return uint256.NewInt(used * 1e9), nil
}

func (g gasFor) CostWei(ctx context.Context, b chain.Header, liqs int) (*uint256.Int, error) {
	return g.CostWeiFor(ctx, b, liqs, g.Used(liqs))
}

type router struct{}

func (router) Encode(context.Context, dexquote.Route) ([]byte, error) { return []byte{0xaa, 0xbb}, nil }

func batch(t *testing.T) *Batch {
	return &Batch{Block: chain.Header{Number: 100, Hash: "0xb", Timestamp: 1_000}, Hits: []liq.MorphoHit{hit(t)}}
}

func detectOne(t *testing.T, m *M1) strategy.Opportunity {
	t.Helper()
	o := m.Detect(context.Background(), strategy.Event{Chain: "base", Payload: batch(t)})
	if len(o) != 1 {
		t.Fatalf("want 1 opportunity, got %d", len(o))
	}
	return o[0]
}

func TestDetect(t *testing.T) {
	h := hit(t)
	m := New(Config{MinGrossUSD: 1}, env{}, quoter{}, gas{}, nil)
	o := detectOne(t, m)
	// estimate = GROSS bonus at the oracle price, in cents
	if want := int64(h.Liq.Bonus.Uint64() / 10_000); o.EstNetCents != want || o.Block != 100 || o.Module != Name || o.Waiting {
		t.Fatalf("estimate %d want %d (%+v)", o.EstNetCents, want, o)
	}
	if got := New(Config{MinGrossUSD: 1}, env{unverified: true}, quoter{}, gas{}, nil).Detect(context.Background(),
		strategy.Event{Payload: batch(t)}); len(got) != 0 {
		t.Fatal("unverified market must be skipped")
	}
	if got := New(Config{MinGrossUSD: 1e9}, env{}, quoter{}, gas{}, nil).Detect(context.Background(),
		strategy.Event{Payload: batch(t)}); len(got) != 0 {
		t.Fatal("dust must be skipped")
	}
	if m.Detect(context.Background(), strategy.Event{Payload: "not a batch"}) != nil {
		t.Fatal("foreign payload must give nothing")
	}
}

// Linear sale at 1,995 USDC/WETH (0.25 % below the oracle), gas 0.0001 ETH = $0.20, slippage buffer 1 %:
// every size makes the same % -> the biggest (100 %) wins.
// 100 %: seized S = 18,000 x LIF / 2,000 WETH; out = S x 1,995; NET = out - 18,000 - 0.20.
func TestSimulateLinearPicksFull(t *testing.T) {
	h := hit(t)
	m := New(Config{SlipBps: 100}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	p, err := m.Simulate(context.Background(), detectOne(t, m))
	if err != nil {
		t.Fatal(err)
	}
	pl := p.Payload.(*plan)
	out := new(uint256.Int).Div(new(uint256.Int).Mul(&h.Liq.SeizedAssets, uint256.NewInt(1995)), uint256.NewInt(1e12))
	if len(pl.liqs) != 1 || !pl.repaid.Eq(&h.Liq.RepaidAssets) {
		t.Fatal("one hit = one liquidation, repaid = its repay")
	}
	profit := new(uint256.Int).Sub(out, &h.Liq.RepaidAssets) // USDC units
	wantNet := int64((profit.Uint64()+5_000)/10_000) - 20    // cents, gas $0.20
	if pl.sizeBps != 10000 || p.NetCents != wantNet || p.GasCostCents != 20 || p.SizeCents != 1_800_000 {
		t.Fatalf("size %d net %d (want %d) gas %d size %d", pl.sizeBps, p.NetCents, wantNet, p.GasCostCents, p.SizeCents)
	}
	// minProfit = profit - 1 % of the sale (EXACT integer)
	slip := new(uint256.Int).Div(new(uint256.Int).Mul(out, uint256.NewInt(100)), uint256.NewInt(10_000))
	if want := new(uint256.Int).Sub(profit, slip); !pl.minProfit.Eq(want) {
		t.Fatalf("minProfit %s want %s", pl.minProfit.Dec(), want.Dec())
	}
}

// W5.2: the bid is a share of NET over the gas used, capped. ETH $2,000 -> 1 cent = 5e12 wei; 600k gas.
// 10 % of NET (> $12) is above the cap -> tip = cap 1 gwei, cost = 1e9 x 600k = 6e14 wei = $1.20.
func TestSimulateBid(t *testing.T) {
	plain := New(Config{SlipBps: 100}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	p0, _ := plain.Simulate(context.Background(), detectOne(t, plain))
	m := New(Config{SlipBps: 100, Liquidator: morpho.Addr{0x77}, Bid: bid.Rule{ShareBps: 1000, FloorWei: 2e6, CapWei: 1e9}},
		env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	p, err := m.Simulate(context.Background(), detectOne(t, m))
	if err != nil {
		t.Fatal(err)
	}
	if p.NetCents != p0.NetCents-120 || p.GasCostCents != 20+120 {
		t.Fatalf("net %d (no bid %d) gas %d", p.NetCents, p0.NetCents, p.GasCostCents)
	}
	tx, err := m.Build(context.Background(), p)
	if err != nil || tx.MaxPriorityWei != 1e9 {
		t.Fatalf("tip %d %v", tx.MaxPriorityWei, err)
	}
	if p0.Payload.(*plan).tipWei != 0 {
		t.Fatal("no Rule = no tip")
	}
	// a high floor that costs more than the plan nets -> skip
	m = New(Config{Bid: bid.Rule{ShareBps: 1000, FloorWei: 1e15, CapWei: 1e15}}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	if _, err := m.Simulate(context.Background(), detectOne(t, m)); !errors.Is(err, ErrNoMargin) {
		t.Fatalf("bid above NET: %v", err)
	}
}

// Concave sale: the price drops 60 bps per WETH sold -> selling all ~9.4 WETH loses ~5.6 % (more than the
// ~4.4 % bonus); a smaller size sells with less impact and keeps more.
func TestSimulateConcavePicksSmaller(t *testing.T) {
	m := New(Config{}, env{}, quoter{px: 1995, impact: 60}, gas{wei: 1e14}, router{})
	p, err := m.Simulate(context.Background(), detectOne(t, m))
	if err != nil {
		t.Fatal(err)
	}
	if b := p.Payload.(*plan).sizeBps; b == 10000 {
		t.Fatalf("with price impact the best size must be below 100 %%, got %d", b)
	}
}

func TestSimulateErrors(t *testing.T) {
	cases := []struct {
		name string
		q    quoter
		g    uint64
		want error
	}{
		{"no route", quoter{none: true}, 1e14, ErrNoRoute},
		{"sale below repaid", quoter{px: 1900}, 1e14, ErrNoMargin}, // 5 % below the oracle > 4.4 % bonus
		{"gas eats it", quoter{px: 1995}, 1e18, ErrNoMargin},       // 1 ETH gas = $2,000
		{"quote error", quoter{err: errors.New("rpc down")}, 1e14, nil},
	}
	for _, c := range cases {
		m := New(Config{}, env{}, c.q, gas{wei: c.g}, router{})
		_, err := m.Simulate(context.Background(), detectOne(t, m))
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: got %v want %v", c.name, err, c.want)
		}
	}
}

func TestBuild(t *testing.T) {
	h := hit(t)
	m := New(Config{Liquidator: morpho.Addr{0x77}, DeadlineSec: 10}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	p, err := m.Simulate(context.Background(), detectOne(t, m))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := m.Build(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	pl := p.Payload.(*plan)
	// full "repay all": seizedAssets = 0, repaidShares = the debt's shares
	want := liqtx.AppendLiquidateMorpho(nil, &h.Market.Params, user, &uint256.Int{}, &h.Liq.RepaidShares,
		&pl.minProfit, 1_010, []byte{0xaa, 0xbb})
	if !bytes.Equal(tx.Data, want) || tx.Deadline != 1_010 || tx.To != (morpho.Addr{0x77}) {
		t.Fatalf("calldata / deadline / to mismatch: deadline %d", tx.Deadline)
	}
	if !bytes.Equal(tx.Data[:4], liqtx.SelLiquidateMorpho[:]) {
		t.Fatal("selector")
	}
	if tx.GasLimit != 900_000 { // 600k x 1.5 (the sender refuses a tx without a limit)
		t.Fatalf("gas limit %d", tx.GasLimit)
	}
	// a partial size passes seizedAssets instead
	pl.sizeBps = 5000
	tx2, _ := m.Build(context.Background(), p)
	if bytes.Equal(tx2.Data, tx.Data) {
		t.Fatal("a partial size must pass seizedAssets, not repaidShares")
	}
	if !bytes.Equal(tx.Data, want) {
		t.Fatal("the first Tx must not change when the calldata buffer is reused")
	}
	if _, err := New(Config{}, env{}, quoter{px: 1995}, gas{wei: 1e14}, nil).Build(context.Background(), p); err == nil ||
		!strings.Contains(err.Error(), "W5.1d") {
		t.Fatalf("no router must be a clear build error, got %v", err)
	}
}

// End to end through the Runner in dry-run: the safety layer sees M1's plan.
func TestThroughRunner(t *testing.T) {
	r := strategy.NewRunner(nil, nil, nil)
	_ = r.Add(New(Config{SlipBps: 50}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{}),
		strategy.Limits{Enabled: true, MinNetCents: 100, MaxSizeCents: 2_000_000, MaxGasDayCents: 10_000})
	d := r.Handle(context.Background(), strategy.Event{Chain: "base", Kind: strategy.NewBlock, Payload: batch(t)})
	if len(d) != 1 || d[0].Action != "dry-run" || d[0].Plan.NetCents <= 0 {
		t.Fatalf("%+v", d)
	}
	r2 := strategy.NewRunner(nil, nil, nil)
	_ = r2.Add(New(Config{}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{}),
		strategy.Limits{Enabled: true, MinNetCents: 100, MaxSizeCents: 1_000_000, MaxGasDayCents: 10_000})
	if d := r2.Handle(context.Background(), strategy.Event{Payload: batch(t)}); len(d) != 1 ||
		!strings.HasPrefix(d[0].Action, "size") {
		t.Fatalf("18,000 USDC repaid is above a $10k cap: %+v", d)
	}
}

// X10b: M1 knows the cap. The 18,000 USDC position above (refused whole under a $10k cap) is now sized to the
// largest share that fits: 10000 x $10,000 / $18,000 = 5555 bps (floored) -> $9,999 repaid, under the cap,
// and more than the 50 % grid size ($9,000).
func TestSizeToTheCap(t *testing.T) {
	r := strategy.NewRunner(nil, nil, nil)
	_ = r.Add(New(Config{MaxSizeCents: 1_000_000}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{}),
		strategy.Limits{Enabled: true, MinNetCents: 100, MaxSizeCents: 1_000_000, MaxGasDayCents: 10_000})
	d := r.Handle(context.Background(), strategy.Event{Payload: batch(t)})
	if len(d) != 1 || d[0].Action != "dry-run" {
		t.Fatalf("a cap-sized plan must pass the Runner: %+v", d)
	}
	pl := d[0].Plan.Payload.(*plan)
	if pl.sizeBps != 5555 || d[0].Plan.SizeCents > 1_000_000 || d[0].Plan.SizeCents < 999_000 {
		t.Fatalf("size %d bps, %d¢", pl.sizeBps, d[0].Plan.SizeCents)
	}
	// a cap above the full size changes nothing: 100 %
	m := New(Config{MaxSizeCents: 5_000_000}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	r2 := strategy.NewRunner(nil, nil, nil)
	_ = r2.Add(m, strategy.Limits{Enabled: true, MinNetCents: 100, MaxSizeCents: 5_000_000, MaxGasDayCents: 10_000})
	if d := r2.Handle(context.Background(), strategy.Event{Payload: batch(t)}); len(d) != 1 || d[0].Plan.Payload.(*plan).sizeBps != 10000 {
		t.Fatalf("under a big cap the full size: %+v", d)
	}
}

// two borrowers of the same market (the same hand-set position twice) and one of another market
func twoMarkets(t *testing.T) *Batch {
	h1 := hit(t)
	h2 := h1
	h2.Key.User = morpho.Addr{0xcc}
	h3 := h1
	h3.Market.Params.Oracle = morpho.Addr{9} // another market
	h3.Key.Market = h3.Market.Params.ID()
	return &Batch{Block: chain.Header{Number: 100, Hash: "0xb", Timestamp: 1_000}, Hits: []liq.MorphoHit{h1, h2, h3}}
}

func TestDetectGroupsByMarket(t *testing.T) {
	m := New(Config{MinGrossUSD: 1}, env{}, quoter{}, gas{}, nil)
	o := m.Detect(context.Background(), strategy.Event{Payload: twoMarkets(t)})
	if len(o) != 2 {
		t.Fatalf("2 markets -> 2 opportunities, got %d", len(o))
	}
	if c := o[0].Payload.(*cand); len(c.hits) != 2 || !strings.HasSuffix(o[0].Key, ":batch2") {
		t.Fatalf("first market: a batch of 2, key %s", o[0].Key)
	}
	if c := o[1].Payload.(*cand); len(c.hits) != 1 || strings.Contains(o[1].Key, "batch") {
		t.Fatalf("second market: a single, key %s", o[1].Key)
	}
	if d := o[0].EstNetCents - 2*o[1].EstNetCents; d < -1 || d > 1 { // cents of the sum vs 2 x rounded cents
		t.Fatalf("batch estimate = sum of its GROSS bonuses: %d vs 2 x %d", o[0].EstNetCents, o[1].EstNetCents)
	}
}

// O5: every opportunity names its positions (Groups); a borrower in a revert cooldown is left out of the
// batch while the other borrower of that market still goes.
func TestDetectCoolingAndGroups(t *testing.T) {
	b := twoMarkets(t)
	m := New(Config{MinGrossUSD: 1}, env{}, quoter{}, gas{}, nil)
	o := m.Detect(context.Background(), strategy.Event{Payload: b})
	g1, g2 := PosGroup(b.Hits[0].Key), PosGroup(b.Hits[1].Key)
	if len(o) != 2 || len(o[0].Groups) != 2 || o[0].Groups[0] != g1 || o[0].Groups[1] != g2 || len(o[1].Groups) != 1 {
		t.Fatalf("groups: %+v / %+v", o[0].Groups, o[1].Groups)
	}
	if g1 != b.Hits[0].Key.Market.String()+":"+b.Hits[0].Key.User.String() {
		t.Fatalf("group = market:user, got %s", g1)
	}
	m.SetCooling(func(g string) bool { return g == g1 })
	o = m.Detect(context.Background(), strategy.Event{Payload: b})
	if len(o) != 2 || len(o[0].Payload.(*cand).hits) != 1 || o[0].Groups[0] != g2 || strings.Contains(o[0].Key, "batch") {
		t.Fatalf("the cooling borrower leaves the batch, the other one goes alone: %s %+v", o[0].Key, o[0].Groups)
	}
}

// Batch of 2 identical positions, linear sale at 1,995: NET = 2 x (out - repaid) - gas, where batch gas =
// 0.0001 ETH + 0.00005 ETH for the 2nd borrower = $0.30 at $2,000 (two singles would be $0.40).
func TestSimulateAndBuildBatch(t *testing.T) {
	h := hit(t)
	m := New(Config{Liquidator: morpho.Addr{0x77}}, env{}, quoter{px: 1995}, gas{wei: 1e14, perLiq: 5e13}, router{})
	o := m.Detect(context.Background(), strategy.Event{Payload: twoMarkets(t)})[0]
	p, err := m.Simulate(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	pl := p.Payload.(*plan)
	seized2 := new(uint256.Int).Mul(&h.Liq.SeizedAssets, uint256.NewInt(2))
	out := new(uint256.Int).Div(new(uint256.Int).Mul(seized2, uint256.NewInt(1995)), uint256.NewInt(1e12))
	repaid2 := new(uint256.Int).Mul(&h.Liq.RepaidAssets, uint256.NewInt(2))
	profit := new(uint256.Int).Sub(out, repaid2)
	wantNet := int64((profit.Uint64()+5_000)/10_000) - 30
	if len(pl.liqs) != 2 || pl.sizeBps != 10000 || !pl.repaid.Eq(repaid2) || p.NetCents != wantNet || p.GasCostCents != 30 {
		t.Fatalf("liqs %d size %d repaid %s net %d (want %d) gas %d", len(pl.liqs), pl.sizeBps, pl.repaid.Dec(), p.NetCents, wantNet, p.GasCostCents)
	}
	tx, err := m.Build(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	// both are "repay all" -> repaidShares mode; flash = 36,000 USDC + 0.01 % + 1 unit
	bl := []liqtx.BatchLiq{{Borrower: user, RepaidShares: h.Liq.RepaidShares}, {Borrower: morpho.Addr{0xcc}, RepaidShares: h.Liq.RepaidShares}}
	flash := FlashAssets(repaid2, 1)
	if flash.Uint64() != 36_000_000_000+3_600_000+1 {
		t.Fatalf("flash %s", flash.Dec())
	}
	want := liqtx.AppendLiquidateMorphoBatch(nil, &h.Market.Params, bl, flash, &pl.minProfit, 1_010, []byte{0xaa, 0xbb})
	if !bytes.Equal(tx.Data, want) || !bytes.Equal(tx.Data[:4], liqtx.SelLiquidateMorphoBatch[:]) {
		t.Fatal("batch calldata mismatch")
	}
	if tx.GasLimit != 1_125_000 { // (600k + 150k) x 1.5
		t.Fatalf("batch gas limit %d", tx.GasLimit)
	}
}

func TestFlashAssets(t *testing.T) {
	if got := FlashAssets(uint256.NewInt(8_100_000_000), 1).Uint64(); got != 8_100_000_000+810_000+1 { // 8,100 USDC + 0.01 % + 1
		t.Fatalf("%d", got)
	}
}

// AUDIT A1-1: the Liquidator pays Morpho from an allowance the OWNER set per loan token (approveSpender).
// A market whose loan token was never approved cannot be liquidated by our contract: Morpho's transferFrom
// reverts at the very end (after the liquidation and the sale ran) -> full gas paid, nothing won.
// The module must drop such a market before it builds a tx.
func TestSimulateLoanNotApproved(t *testing.T) {
	asked := morpho.Addr{}
	cfg := Config{LoanOK: func(_ context.Context, loan morpho.Addr) (bool, error) { asked = loan; return false, nil }}
	m := New(cfg, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	if _, err := m.Simulate(context.Background(), detectOne(t, m)); !errors.Is(err, ErrLoanNotApproved) {
		t.Fatalf("no allowance: got %v, want ErrLoanNotApproved", err)
	}
	if asked != usdc {
		t.Fatalf("asked about %x, want the market's loan token", asked)
	}
	cfg.LoanOK = func(context.Context, morpho.Addr) (bool, error) { return true, nil }
	m = New(cfg, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	if _, err := m.Simulate(context.Background(), detectOne(t, m)); err != nil {
		t.Fatalf("approved loan token: %v", err)
	}
	// census 2026-11-14: an allowance that could not be READ (RPC timeout) was printed as "not approved" (7 x).
	// It is still dropped (fail closed), but under its own name, so the scanner hands the position again
	cfg.LoanOK = func(context.Context, morpho.Addr) (bool, error) { return false, errors.New("rpc down") }
	m = New(cfg, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	_, err := m.Simulate(context.Background(), detectOne(t, m))
	if !errors.Is(err, ErrLoanUnread) || errors.Is(err, ErrLoanNotApproved) || !strings.HasPrefix(err.Error(), "loan approval not readable") {
		t.Fatalf("unreadable allowance: got %v, want ErrLoanUnread (not ErrLoanNotApproved)", err)
	}
}

// W6.7 (results/59-race-gas): a plan's gas = GasBase + the quoter's swap gas estimate, not the flat Used().
// Hand numbers: GasBase 200k + swap 100k = 300k gas at 1 gwei = 3e14 wei = $0.60 (ETH $2,000); the flat model
// says 600k = $1.20. Bid 10 % of NET, cap far away: the tip per gas is NET x 10 % / 300k, twice the flat one.
// Gas limit = 300k x 1.5 = 450k (flat: 900k).
func TestPlanGasFromTheQuoter(t *testing.T) {
	h := hit(t)
	rule := bid.Rule{ShareBps: 1000, FloorWei: 1, CapWei: 1e15}
	mk := func(base, swap uint64) (*M1, strategy.Plan, strategy.Tx) {
		m := New(Config{SlipBps: 100, Liquidator: morpho.Addr{0x77}, GasBase: base, Bid: rule},
			env{}, quoter{px: 1995, swapGas: swap}, gasFor{}, router{})
		p, err := m.Simulate(context.Background(), detectOne(t, m))
		if err != nil {
			t.Fatal(err)
		}
		tx, err := m.Build(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		return m, p, tx
	}
	out := new(uint256.Int).Div(new(uint256.Int).Mul(&h.Liq.SeizedAssets, uint256.NewInt(1995)), uint256.NewInt(1e12))
	profitC := int64((new(uint256.Int).Sub(out, &h.Liq.RepaidAssets).Uint64() + 5_000) / 10_000) // cents

	_, p, tx := mk(200_000, 100_000)
	if p.GasUnits != 300_000 || tx.GasLimit != 450_000 {
		t.Fatalf("plan gas %d limit %d, want 300000 / 450000", p.GasUnits, tx.GasLimit)
	}
	netBefore := profitC - 60 // $0.60 of gas
	if p.GasCostCents-p.TipCents != 60 {
		t.Fatalf("gas without tip %d cents, want 60", p.GasCostCents-p.TipCents)
	}
	if d := p.TipCents - netBefore/10; d < -1 || d > 1 {
		t.Fatalf("tip %d cents, want 10 %% of %d", p.TipCents, netBefore)
	}
	// tip per gas = tip $ / ETH $2,000 x 1e18 / 300k gas (wei), within rounding
	want := float64(netBefore) / 10 / 100 / 2000 * 1e18 / 300_000
	if got := float64(tx.MaxPriorityWei); got < want*0.98 || got > want*1.02 {
		t.Fatalf("tip per gas %.0f wei, want ~%.0f", got, want)
	}

	// unknown swap gas (Aerodrome V2, local quote) -> the flat model, exactly as before W6.7
	_, pf, txf := mk(200_000, 0)
	if pf.GasUnits != 600_000 || txf.GasLimit != 900_000 || pf.GasCostCents-pf.TipCents != 120 {
		t.Fatalf("fallback: gas %d limit %d cost %d", pf.GasUnits, txf.GasLimit, pf.GasCostCents-pf.TipCents)
	}
	// GasBase 0 = off: the swap estimate is ignored (today's behaviour)
	_, po, txo := mk(0, 100_000)
	if po.GasUnits != 600_000 || txo.GasLimit != 900_000 {
		t.Fatalf("off: gas %d limit %d", po.GasUnits, txo.GasLimit)
	}
	// the same NET share buys a higher bid per gas when the gas is smaller
	if tx.MaxPriorityWei <= txf.MaxPriorityWei {
		t.Fatalf("per-plan tip %d must beat the flat one %d", tx.MaxPriorityWei, txf.MaxPriorityWei)
	}
}

// W6.7: a batch adds GasPerExtra per extra borrower on top of base + swap (one sale for all).
func TestPlanGasBatch(t *testing.T) {
	m := New(Config{GasBase: 200_000, GasPerExtra: 150_000}, env{}, quoter{}, gasFor{}, router{})
	if g := m.planGas(3, 100_000); g != 200_000+100_000+2*150_000 {
		t.Fatalf("batch of 3: %d", g)
	}
	if g := m.planGas(3, 0); g != m.gas.Used(3) {
		t.Fatalf("unknown swap gas -> flat %d, got %d", m.gas.Used(3), g)
	}
}

// 2026-11-14: an RPC error in the approval check is reported as such, not as "not approved".
func TestLoanCheckErrorIsNotNotApproved(t *testing.T) {
	m := New(Config{SlipBps: 100, LoanOK: func(context.Context, morpho.Addr) (bool, error) { return false, errors.New("http 402") }},
		env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	_, err := m.Simulate(context.Background(), detectOne(t, m))
	if err == nil || errors.Is(err, ErrLoanNotApproved) || !errors.Is(err, ErrLoanUnread) {
		t.Fatalf("got %v", err)
	}
	m = New(Config{SlipBps: 100, LoanOK: func(context.Context, morpho.Addr) (bool, error) { return false, nil }},
		env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
	if _, err := m.Simulate(context.Background(), detectOne(t, m)); !errors.Is(err, ErrLoanNotApproved) {
		t.Fatalf("a real 'no allowance' stays ErrLoanNotApproved: %v", err)
	}
}

// Live 2026-11-15: lanes with 0.0177 ETH were refused at start (need 1,125,000 x 23.02 gwei = 0.0259 ETH) although
// -gas-base 175000 plans use ~560-690k limits. Hand numbers: (175,000 + 300,000) x 1.5 = 712,500; off = 750,000 x 1.5.
func TestLaneGasLimitFollowsGasBase(t *testing.T) {
	on := New(Config{GasFirst: 750_000, GasBase: 175_000}, nil, nil, nil, nil)
	if g := on.LaneGasLimit(); g != 712_500 {
		t.Fatalf("gas-base on: %d, want 712500", g)
	}
	off := New(Config{GasFirst: 750_000}, nil, nil, nil, nil)
	if g := off.LaneGasLimit(); g != 1_125_000 {
		t.Fatalf("gas-base off: %d, want 1125000", g)
	}
	// 712,500 x 23.02 gwei = 0.01640 ETH <= 0.0177 (lane 2, OBSERVED): the live lanes pass
	if need := float64(on.LaneGasLimit()) * 23.02e-9; need > 0.0177 {
		t.Fatalf("one park needs %.5f ETH > 0.0177", need)
	}
}
