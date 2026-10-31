// Package backrun is M3 (DRY-RUN ONLY for now): after a swap moves one pool of a pair, the same pair's other pools
// are mispriced; buying the cheap side and selling it in the dear pool closes the gap. R9 (results/12): 94-98 % of
// Base arbs are such same-block backruns of ONE swap. This package finds them and sizes them EXACTLY with the
// local pool maths (internal/clmm: Uniswap V3 / Slipstream / Aerodrome V2, wei-exact vs the chain). It never sends.
//
//	pool A (cheap X) ── Y in ──► X ──► pool B (dear X) ──► Y out        profit = out − in   (concave in `in`)
package backrun

import (
	"errors"

	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/holiman/uint256"
)

// Leg is one exact-input swap in a fixed direction on one pool: in -> out (an error = the pool would revert / the
// swap leaves the ticks we hold: that size is not usable).
type Leg func(in *uint256.Int) (*uint256.Int, error)

// CLLeg is a Uniswap V3 / Slipstream pool from a snapshot (zeroForOne = sell token0). A partial fill is refused.
func CLLeg(s *clmm.Snapshot, zeroForOne bool) Leg {
	return func(in *uint256.Int) (*uint256.Int, error) {
		q, err := s.ExactIn(in, zeroForOne)
		if err != nil {
			return nil, err
		}
		if !q.In.Eq(in) {
			return nil, errPartial
		}
		return q.Out, nil
	}
}

// V2Leg is an Aerodrome V2 pool (volatile or stable).
func V2Leg(p *clmm.V2Pool, zeroForOne bool) Leg {
	return func(in *uint256.Int) (*uint256.Int, error) { return p.AmountOut(in, zeroForOne) }
}

var errPartial = errors.New("backrun: partial fill")

// Result is the best cycle found: put In (token Y) into buy, its output into sell, get Out (token Y) back.
type Result struct {
	In, Out, Profit *uint256.Int // Profit = Out - In (0 when no size makes money)
}

// value of the cycle at x: out (0 when a leg refuses x)
func cycle(buy, sell Leg, x *uint256.Int) *uint256.Int {
	if x.IsZero() {
		return new(uint256.Int)
	}
	mid, err := buy(x)
	if err != nil || mid.IsZero() {
		return new(uint256.Int)
	}
	out, err := sell(mid)
	if err != nil {
		return new(uint256.Int)
	}
	return out
}

// better: out1 - x1 > out2 - x2, with no signed maths (both sides moved: out1 + x2 > out2 + x1)
func better(out1, x1, out2, x2 *uint256.Int) bool {
	return new(uint256.Int).Add(out1, x2).Gt(new(uint256.Int).Add(out2, x1))
}

// Best searches the input in [1, max] that maximises sell(buy(in)) - in. Constant-product and concentrated-liquidity
// outputs are concave in the input, so profit is unimodal: ternary search on integers (~2 log1.5(max) evaluations,
// each two exact local quotes = microseconds), then a scan of the last few points. The profit returned is the pools'
// EXACT answer at the input returned; the input itself can sit a few wei below the true top, because each leg floors
// and the curve's flat top is bumpy at the wei level (tests: within 2 units of brute force).
func Best(buy, sell Leg, max *uint256.Int) Result {
	none := Result{In: new(uint256.Int), Out: new(uint256.Int), Profit: new(uint256.Int)}
	if max == nil || max.IsZero() {
		return none
	}
	lo, hi := uint256.NewInt(1), new(uint256.Int).Set(max)
	three := uint256.NewInt(3)
	for {
		span := new(uint256.Int).Sub(hi, lo)
		if span.Lt(three) {
			break
		}
		third := new(uint256.Int).Div(span, three)
		m1 := new(uint256.Int).Add(lo, third)
		m2 := new(uint256.Int).Sub(hi, third)
		if better(cycle(buy, sell, m2), m2, cycle(buy, sell, m1), m1) {
			lo = m1
		} else {
			hi = m2
		}
	}
	best := none
	for x := new(uint256.Int).Set(lo); !x.Gt(hi); x = new(uint256.Int).AddUint64(x, 1) {
		out := cycle(buy, sell, x)
		if out.Gt(x) && (best.Profit.IsZero() || better(out, x, best.Out, best.In)) {
			best = Result{In: new(uint256.Int).Set(x), Out: out, Profit: new(uint256.Int).Sub(out, x)}
		}
	}
	return best
}
