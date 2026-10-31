package backrun

import (
	"testing"

	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/holiman/uint256"
)

// token0 = X, token1 = Y (the token we start and end with)
func cp(x, y, fee uint64) *clmm.V2Pool {
	p := &clmm.V2Pool{FeeBps: fee}
	p.R0.SetUint64(x)
	p.R1.SetUint64(y)
	p.Dec0.SetUint64(1)
	p.Dec1.SetUint64(1)
	return p
}

// brute: every input in [1, max]
func brute(buy, sell Leg, max uint64) (in, profit uint64) {
	for x := uint64(1); x <= max; x++ {
		out := cycle(buy, sell, uint256.NewInt(x)).Uint64()
		if out > x && out-x > profit {
			in, profit = x, out-x
		}
	}
	return
}

// By hand, no fee: A = 1e6 X / 1e6 Y (X costs 1 Y), B = 1e6 X / 1.21e6 Y (X costs 1.21 Y).
// Both legs together = a*y / (b + c*y), a = xA*yB = 1.21e12, b = xB*yA = 1e12, c = xA + xB = 2e6
// -> best y = (sqrt(a*b) - b) / c = (1.1e12 - 1e12) / 2e6 = 50,000 Y in; real-number out 55,000 -> profit 5,000.
// Integer pools floor each leg: brute force over every input gives the exact best.
func TestBestByHand(t *testing.T) {
	buy, sell := V2Leg(cp(1e6, 1e6, 0), false), V2Leg(cp(1e6, 1_210_000, 0), true)
	r := Best(buy, sell, uint256.NewInt(1e6))
	bi, bp := brute(buy, sell, 1e6)
	if r.Profit.Uint64()+2 < bp || r.Profit.Uint64() > bp || bp < 4_998 || bp > 5_000 {
		t.Fatalf("best in %s profit %s; brute in %d profit %d", r.In.Dec(), r.Profit.Dec(), bi, bp)
	}
	if r.In.Uint64() < 49_000 || r.In.Uint64() > 51_000 || !new(uint256.Int).Sub(r.Out, r.In).Eq(r.Profit) {
		t.Fatalf("size %s (hand: 50,000)", r.In.Dec())
	}
}

// With the 30 bps fee each way the gap must beat ~0.6 %: 21 % gap -> profit; 0.5 % gap -> none.
func TestBestFees(t *testing.T) {
	buy, sell := V2Leg(cp(1e6, 1e6, 30), false), V2Leg(cp(1e6, 1_210_000, 30), true)
	r := Best(buy, sell, uint256.NewInt(1e6))
	_, bp := brute(buy, sell, 1e6)
	if r.Profit.Uint64()+2 < bp || r.Profit.Uint64() > bp || bp == 0 || bp >= 5_000 { // within 2 units: see Best
		t.Fatalf("fee case: %s vs brute %d", r.Profit.Dec(), bp)
	}
	none := Best(V2Leg(cp(1e6, 1e6, 30), false), V2Leg(cp(1e6, 1_005_000, 30), true), uint256.NewInt(1e6))
	if !none.Profit.IsZero() || !none.In.IsZero() {
		t.Fatalf("0.5 %% gap < 0.6 %% fees: %s", none.Profit.Dec())
	}
	// wrong way round (sell where it is cheap) -> nothing
	if r := Best(V2Leg(cp(1e6, 1_210_000, 30), false), V2Leg(cp(1e6, 1e6, 30), true), uint256.NewInt(1e6)); !r.Profit.IsZero() {
		t.Fatal("reversed cycle must lose")
	}
	// the cap binds: best at most max
	if r := Best(buy, sell, uint256.NewInt(10_000)); r.In.Uint64() > 10_000 || r.Profit.IsZero() {
		t.Fatalf("capped: %s", r.In.Dec())
	}
}

// A real-size cycle on a CL pool (V3 maths) and a V2 pool: Best equals brute force over a coarse grid around it,
// and no input the grid tries beats it (unimodal search finds the top).
func TestBestCLvsV2(t *testing.T) {
	q96 := new(uint256.Int).Lsh(uint256.NewInt(1), 96)
	s := &clmm.Snapshot{FeePips: 500, TickSpacing: 10, WordLo: -2, WordHi: 1, Net: map[int]clmm.Signed{}}
	s.SqrtPriceX96.Set(q96) // price 1, one range, L = 1e18
	s.Liquidity.SetUint64(1e18)
	// the CL pool sells X (token0) for Y at 1; the V2 pool pays ~1.01 Y per X: buy on CL (Y in = oneForZero), sell on V2
	buy := CLLeg(s, false)
	v := &clmm.V2Pool{FeeBps: 5}
	v.R0.SetUint64(1e18)
	v.R1.SetUint64(1_010_000_000_000_000_000)
	v.Dec0.SetUint64(1)
	v.Dec1.SetUint64(1)
	sell := V2Leg(v, true)
	max := uint256.NewInt(1e17)
	r := Best(buy, sell, max)
	if r.Profit.IsZero() {
		t.Fatal("1 % gap, 0.1 % fees: must pay")
	}
	step := uint64(1e17 / 20_000)
	for x := step; x <= 1e17; x += step {
		out := cycle(buy, sell, uint256.NewInt(x))
		if out.Gt(uint256.NewInt(x)) && better(out, uint256.NewInt(x), r.Out, r.In) {
			t.Fatalf("grid input %d beats Best (%s): %s", x, r.In.Dec(), new(uint256.Int).Sub(out, uint256.NewInt(x)).Dec())
		}
	}
	if s.Liquidity.Uint64() != 1e18 || v.R0.Uint64() != 1e18 {
		t.Fatal("Best must not change the pools")
	}
}

func TestBestEdges(t *testing.T) {
	buy, sell := V2Leg(cp(1e6, 1e6, 0), false), V2Leg(cp(1e6, 1_210_000, 0), true)
	for _, m := range []*uint256.Int{nil, new(uint256.Int), uint256.NewInt(1), uint256.NewInt(2)} {
		r := Best(buy, sell, m)
		if r.Profit == nil || r.In == nil {
			t.Fatal("never nil")
		}
	}
	bad := Leg(func(*uint256.Int) (*uint256.Int, error) { return nil, errPartial })
	if r := Best(bad, sell, uint256.NewInt(1e6)); !r.Profit.IsZero() {
		t.Fatal("a refusing leg = no trade")
	}
}
