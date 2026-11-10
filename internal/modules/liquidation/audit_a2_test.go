package liquidation

import (
	"context"
	"testing"

	"github.com/dumidu/mev-sim/internal/bid"
	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/holiman/uint256"
)

// AUDIT A2-1. A loan token with 18 decimals worth $1 (DAI, USDS, eUSD ...).

var dai = morpho.Addr{0x0d}

type env18 struct{}

func (env18) Token(a morpho.Addr) (float64, uint8, bool) {
	switch a {
	case dai:
		return 1, 18, true
	case weth:
		return 2000, 18, true
	}
	return 0, 0, false
}
func (env18) Verified(morpho.ID, *morpho.Market) bool { return true }
func (env18) NativeUSD() float64                      { return 2000 }

// centQuoter sells 1 WETH for px / 100 DAI (both 18 decimals), no price impact.
type centQuoter struct{ px uint64 }

func (q centQuoter) Sell(_ context.Context, _, _ morpho.Addr, amounts []*uint256.Int, _ string) ([]Sale, error) {
	out := make([]Sale, len(amounts))
	for i, a := range amounts {
		v := new(uint256.Int).Mul(a, uint256.NewInt(q.px))
		out[i] = Sale{Out: v.Div(v, uint256.NewInt(100)), Route: dexquote.Route{}}
	}
	return out, nil
}

// The same position as hit(), in an 18-decimal loan token: 10 WETH at 2,000 DAI (price 2000e18 x 1e36 / 1e18 = 2e39),
// debt 18,000 DAI -> repay all, seize 18,000 x 1.043841336 / 2,000 = 9.394572 WETH.
//
//	sale     9.394572 WETH x 1,922.40 DAI      = 18,060.13 DAI  -> profit 60.13 DAI
//	slip     25 bps of the sale                =     45.15 DAI  -> minProfit from the sale alone 14.98 DAI
//	gas      1e15 wei x $2,000                 = $2.00
//	tip      floor 15.5 gwei x 600,000 gas     = 0.0093 ETH = $18.60
//	FLOOR    the contract must refuse a fill below gas + tip = $20.60 = 20.6e18 DAI units
//
// 20.6e18 does not fit uint64 (max 18.4e18): the float -> uint64 conversion gave 9.2e18 on amd64, so
// minProfit stayed 14.98 DAI and a fill earning $15 - $20.59 would land and LOSE up to $5.6 after gas + tip.
func TestMinProfitFloorWith18DecimalLoanToken(t *testing.T) {
	m := morpho.Market{Params: morpho.MarketParams{LoanToken: dai, CollateralToken: weth, Oracle: morpho.Addr{1},
		IRM: morpho.Addr{2}, LLTV: u("860000000000000000")},
		TotalBorrowAssets: u("18000000000000000000000"), TotalBorrowShares: u("18000000000000000000000000000")}
	p := morpho.Position{BorrowShares: u("18000000000000000000000000000"), Collateral: u("10000000000000000000")}
	price := u("2000000000000000000000000000000000000000")
	full, err := morpho.MaxLiq(&p, &m, &price)
	if err != nil || full.BySeize || full.RepaidAssets.Dec() != "18000000000000000000000" {
		t.Fatalf("hand check: repay all 18,000 DAI, got %s by-seize %v err %v", full.RepaidAssets.Dec(), full.BySeize, err)
	}
	h := liq.MorphoHit{Key: morpho.PosKey{Market: m.Params.ID(), User: user}, Liq: full, Price: price, Market: m, Pos: p}
	m1 := New(Config{SlipBps: 25, Liquidator: morpho.Addr{0x77}, Bid: bid.Rule{ShareBps: 300, FloorWei: 15_500_000_000, CapWei: 20_000_000_000}},
		env18{}, centQuoter{px: 192240}, gas{wei: 1e15}, router{})
	o := m1.Detect(context.Background(), strategy.Event{Chain: "base",
		Payload: &Batch{Block: chain.Header{Number: 100, Hash: "0xb", Timestamp: 1_000}, Hits: []liq.MorphoHit{h}}})
	if len(o) != 1 {
		t.Fatalf("want 1 opportunity, got %d", len(o))
	}
	pl, err := m1.Simulate(context.Background(), o[0])
	if err != nil {
		t.Fatal(err)
	}
	if pl.GasCostCents != 200+1860 || pl.TipCents != 1860 {
		t.Fatalf("hand check: gas + tip = $2.00 + $18.60, got %d¢ (tip %d¢)", pl.GasCostCents, pl.TipCents)
	}
	floor := u("20600000000000000000") // $20.60 in DAI units
	if got := pl.Payload.(*plan).minProfit; got.Lt(&floor) {
		t.Fatalf("minProfit %s DAI units is below gas + tip %s: a fill that loses money would land", got.Dec(), floor.Dec())
	}
}

// loanUnitsUp never goes through uint64 and never rounds below the true value (a float64 input carries
// ~1e-16 of error, so the answer may sit a hair ABOVE the decimal one: at most 1e-12 of it + 1 unit).
func TestLoanUnitsUp(t *testing.T) {
	for _, c := range []struct {
		usd, px float64
		dec     uint8
		want    string
	}{
		{20.60, 1, 18, "20600000000000000000"},   // > 2^64 - 1
		{2, 1, 6, "2000000"},                     // USDC
		{0.2, 2000, 18, "100000000000000"},       // WETH loan: 0.0001 WETH
		{1, 3, 6, "333334"},                      // rounded UP
		{40, 0.02, 18, "2000000000000000000000"}, // a $0.02 token: 2,000 tokens
		{0, 1, 18, "0"},
	} {
		want := u(c.want)
		hi := new(uint256.Int).Div(&want, uint256.NewInt(1e12))
		hi.Add(hi, &want).AddUint64(hi, 1)
		if got := loanUnitsUp(c.usd, c.px, c.dec); got.Lt(&want) || got.Gt(hi) {
			t.Errorf("loanUnitsUp(%v, %v, %d) = %s, want %s (or a hair above)", c.usd, c.px, c.dec, got.Dec(), c.want)
		}
	}
	// no usable price: a floor nothing can reach (the plan is refused), never 0
	for _, px := range []float64{0, -1} {
		if got := loanUnitsUp(5, px, 18); !got.Eq(new(uint256.Int).SetAllOne()) {
			t.Errorf("loanUnitsUp with price %v = %s, want the max", px, got.Dec())
		}
	}
}
