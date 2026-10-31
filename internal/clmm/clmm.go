// Package clmm is an exact Go port of the Uniswap v3-core swap maths (TickMath, SqrtPriceMath, SwapMath,
// FullMath, TickBitmap.nextInitializedTickWithinOneWord, the UniswapV3Pool.swap loop for exact input), for
// local quotes without RPC (X5, Discovery Report D1). Aerodrome Slipstream pools use the same maths (their
// gauge / unstaked-fee split does not change swap amounts).
//
// EXACT means bit-for-bit the pool's answer: every step rounds like Solidity, and the loop stops at every
// bitmap word boundary like the pool (splitting a step changes rounding by a wei). A swap that would leave the
// ticks loaded in the Snapshot returns ErrRange instead of a guess.
package clmm

import (
	"errors"
	"sort"

	"github.com/holiman/uint256"
)

const (
	MinTick = -887272
	MaxTick = 887272
)

var (
	MinSqrtRatio, _ = uint256.FromDecimal("4295128739")
	MaxSqrtRatio, _ = uint256.FromDecimal("1461446703485210103287273052203988822378723970342")
	q96             = new(uint256.Int).Lsh(uint256.NewInt(1), 96)
	maxU160         = new(uint256.Int).Sub(new(uint256.Int).Lsh(uint256.NewInt(1), 160), uint256.NewInt(1))
	maxU256         = new(uint256.Int).SetAllOne()

	ErrRange    = errors.New("clmm: the swap leaves the ticks loaded in the snapshot")
	ErrMath     = errors.New("clmm: overflow (the pool would revert)")
	ErrNoLiq    = errors.New("clmm: no liquidity")
	ErrBadInput = errors.New("clmm: bad input")
)

func hexU(s string) *uint256.Int { v, _ := uint256.FromHex(s); return v }

// TickMath.getSqrtRatioAtTick constants (Uniswap v3-core TickMath.sol).
var tickMul = [...]*uint256.Int{
	hexU("0xfff97272373d413259a46990580e213a"), hexU("0xfff2e50f5f656932ef12357cf3c7fdcc"),
	hexU("0xffe5caca7e10e4e61c3624eaa0941cd0"), hexU("0xffcb9843d60f6159c9db58835c926644"),
	hexU("0xff973b41fa98c081472e6896dfb254c0"), hexU("0xff2ea16466c96a3843ec78b326b52861"),
	hexU("0xfe5dee046a99a2a811c461f1969c3053"), hexU("0xfcbe86c7900a88aedcffc83b479aa3a4"),
	hexU("0xf987a7253ac413176f2b074cf7815e54"), hexU("0xf3392b0822b70005940c7a398e4b70f3"),
	hexU("0xe7159475a2c29b7443b29c7fa6e889d9"), hexU("0xd097f3bdfd2022b8845ad8f792aa5825"),
	hexU("0xa9f746462d870fdf8a65dc1f90e061e5"), hexU("0x70d869a156d2a1b890bb3df62baf32f7"),
	hexU("0x31be135f97d08fd981231505542fcfa6"), hexU("0x9aa508b5b7a84e1c677de54f3e99bc9"),
	hexU("0x5d6af8dedb81196699c329225ee604"), hexU("0x2216e584f5fa1ea926041bedfe98"),
	hexU("0x48a170391f7dc42444e8fa2"),
}

// SqrtRatioAtTick = TickMath.getSqrtRatioAtTick: sqrt(1.0001^tick) x 2^96, rounded up.
func SqrtRatioAtTick(tick int) (*uint256.Int, error) {
	abs := tick
	if abs < 0 {
		abs = -abs
	}
	if abs > MaxTick {
		return nil, ErrBadInput
	}
	var ratio *uint256.Int
	if abs&1 != 0 {
		ratio = hexU("0xfffcb933bd6fad37aa2d162d1a594001")
	} else {
		ratio = new(uint256.Int).Lsh(uint256.NewInt(1), 128)
	}
	for i, m := range tickMul {
		if abs&(2<<i) != 0 {
			ratio.Mul(ratio, m)
			ratio.Rsh(ratio, 128)
		}
	}
	if tick > 0 {
		ratio = new(uint256.Int).Div(maxU256, ratio)
	}
	rem := new(uint256.Int).And(ratio, uint256.NewInt(1<<32-1))
	out := new(uint256.Int).Rsh(ratio, 32)
	if !rem.IsZero() {
		out.AddUint64(out, 1)
	}
	return out, nil
}

// TickAtSqrtRatio = TickMath.getTickAtSqrtRatio by definition: the greatest tick whose sqrt ratio is <= the
// price (binary search over the exact SqrtRatioAtTick: 21 steps, no log constants to get wrong).
func TickAtSqrtRatio(sp *uint256.Int) (int, error) {
	if sp.Lt(MinSqrtRatio) || !sp.Lt(MaxSqrtRatio) {
		return 0, ErrBadInput
	}
	lo, hi := MinTick, MaxTick
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		r, _ := SqrtRatioAtTick(mid)
		if r.Gt(sp) {
			hi = mid - 1
		} else {
			lo = mid
		}
	}
	return lo, nil
}

// FullMath.mulDiv / mulDivRoundingUp (512-bit intermediate).
func mulDiv(a, b, d *uint256.Int) (*uint256.Int, error) {
	if d.IsZero() {
		return nil, ErrMath
	}
	z, overflow := new(uint256.Int).MulDivOverflow(a, b, d)
	if overflow {
		return nil, ErrMath
	}
	return z, nil
}

func mulDivUp(a, b, d *uint256.Int) (*uint256.Int, error) {
	z, err := mulDiv(a, b, d)
	if err != nil {
		return nil, err
	}
	if !new(uint256.Int).MulMod(a, b, d).IsZero() {
		if z.Eq(maxU256) {
			return nil, ErrMath
		}
		z.AddUint64(z, 1)
	}
	return z, nil
}

func divUp(a, b *uint256.Int) *uint256.Int { // UnsafeMath.divRoundingUp
	q, r := new(uint256.Int).DivMod(a, b, new(uint256.Int))
	if !r.IsZero() {
		q.AddUint64(q, 1)
	}
	return q
}

// Amount0Delta = SqrtPriceMath.getAmount0Delta (unsigned).
func Amount0Delta(a, b, liq *uint256.Int, up bool) (*uint256.Int, error) {
	if a.Gt(b) {
		a, b = b, a
	}
	if a.IsZero() {
		return nil, ErrMath
	}
	n1 := new(uint256.Int).Lsh(liq, 96)
	n2 := new(uint256.Int).Sub(b, a)
	if up {
		x, err := mulDivUp(n1, n2, b)
		if err != nil {
			return nil, err
		}
		return divUp(x, a), nil
	}
	x, err := mulDiv(n1, n2, b)
	if err != nil {
		return nil, err
	}
	return x.Div(x, a), nil
}

// Amount1Delta = SqrtPriceMath.getAmount1Delta (unsigned).
func Amount1Delta(a, b, liq *uint256.Int, up bool) (*uint256.Int, error) {
	if a.Gt(b) {
		a, b = b, a
	}
	d := new(uint256.Int).Sub(b, a)
	if up {
		return mulDivUp(liq, d, q96)
	}
	return mulDiv(liq, d, q96)
}

// nextSqrtPriceFromInput = SqrtPriceMath.getNextSqrtPriceFromInput (exact input only: add = true).
func nextSqrtPriceFromInput(sp, liq, amount *uint256.Int, zeroForOne bool) (*uint256.Int, error) {
	if sp.IsZero() || liq.IsZero() {
		return nil, ErrNoLiq
	}
	if amount.IsZero() {
		return new(uint256.Int).Set(sp), nil
	}
	if zeroForOne { // getNextSqrtPriceFromAmount0RoundingUp(add)
		n1 := new(uint256.Int).Lsh(liq, 96)
		product, of := new(uint256.Int).MulOverflow(amount, sp)
		if !of {
			den, of2 := new(uint256.Int).AddOverflow(n1, product)
			if !of2 && !den.Lt(n1) {
				r, err := mulDivUp(n1, sp, den)
				if err != nil {
					return nil, err
				}
				if r.Gt(maxU160) {
					return nil, ErrMath
				}
				return r, nil
			}
		}
		den, of3 := new(uint256.Int).AddOverflow(new(uint256.Int).Div(n1, sp), amount)
		if of3 {
			return nil, ErrMath
		}
		r := divUp(n1, den)
		if r.Gt(maxU160) {
			return nil, ErrMath
		}
		return r, nil
	}
	// getNextSqrtPriceFromAmount1RoundingDown(add)
	var quotient *uint256.Int
	if !amount.Gt(maxU160) {
		quotient = new(uint256.Int).Lsh(amount, 96)
		quotient.Div(quotient, liq)
	} else {
		var err error
		if quotient, err = mulDiv(amount, q96, liq); err != nil {
			return nil, err
		}
	}
	r, of := new(uint256.Int).AddOverflow(sp, quotient)
	if of || r.Gt(maxU160) {
		return nil, ErrMath
	}
	return r, nil
}

// step = SwapMath.computeSwapStep for exact input.
func step(cur, target, liq, remaining *uint256.Int, feePips uint64) (next, in, out, fee *uint256.Int, err error) {
	zeroForOne := !cur.Lt(target)
	lessFee, err := mulDiv(remaining, uint256.NewInt(1_000_000-feePips), uint256.NewInt(1_000_000))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if zeroForOne {
		in, err = Amount0Delta(target, cur, liq, true)
	} else {
		in, err = Amount1Delta(cur, target, liq, true)
	}
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if !lessFee.Lt(in) {
		next = new(uint256.Int).Set(target)
	} else if next, err = nextSqrtPriceFromInput(cur, liq, lessFee, zeroForOne); err != nil {
		return nil, nil, nil, nil, err
	}
	max := target.Eq(next)
	if zeroForOne {
		if !max {
			if in, err = Amount0Delta(next, cur, liq, true); err != nil {
				return nil, nil, nil, nil, err
			}
		}
		out, err = Amount1Delta(next, cur, liq, false)
	} else {
		if !max {
			if in, err = Amount1Delta(cur, next, liq, true); err != nil {
				return nil, nil, nil, nil, err
			}
		}
		out, err = Amount0Delta(cur, next, liq, false)
	}
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if !next.Eq(target) {
		fee = new(uint256.Int).Sub(remaining, in)
	} else if fee, err = mulDivUp(in, uint256.NewInt(feePips), uint256.NewInt(1_000_000-feePips)); err != nil {
		return nil, nil, nil, nil, err
	}
	return next, in, out, fee, nil
}

// Snapshot is one pool's swap state at a block: what UniswapV3Pool.swap reads.
type Snapshot struct {
	SqrtPriceX96 uint256.Int
	Tick         int
	Liquidity    uint256.Int
	FeePips      uint64 // 500 = 0.05 %
	TickSpacing  int
	// Net is liquidityNet per INITIALIZED tick (the bitmap's set bits); the pool's ticks(t).liquidityNet
	Net map[int]Signed
	// Gross is ticks(t).liquidityGross (Load fills it; Apply needs it to know when a tick is cleared)
	Gross map[int]uint256.Int
	// WordLo..WordHi: the bitmap words (compressed tick >> 8) that were read; a swap that needs another word = ErrRange
	WordLo, WordHi int
	sorted         []int // compressed initialized ticks, ascending (built on first use)
}

// Signed is an int128 liquidityNet: Neg = the sign, Abs = |value|.
type Signed struct {
	Neg bool
	Abs uint256.Int
}

func floorDiv(a, b int) int {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

func (s *Snapshot) index() {
	if s.sorted != nil {
		return
	}
	s.sorted = make([]int, 0, len(s.Net))
	for t := range s.Net {
		s.sorted = append(s.sorted, floorDiv(t, s.TickSpacing))
	}
	sort.Ints(s.sorted)
}

// nextInitialized = TickBitmap.nextInitializedTickWithinOneWord over the loaded words.
func (s *Snapshot) nextInitialized(tick int, lte bool) (int, bool, error) {
	s.index()
	compressed := floorDiv(tick, s.TickSpacing)
	if lte {
		wordStart := (compressed >> 8) << 8
		if compressed>>8 < s.WordLo || compressed>>8 > s.WordHi {
			return 0, false, ErrRange
		}
		i := sort.SearchInts(s.sorted, compressed+1) - 1 // greatest <= compressed
		if i >= 0 && s.sorted[i] >= wordStart {
			return s.sorted[i] * s.TickSpacing, true, nil
		}
		return wordStart * s.TickSpacing, false, nil
	}
	c := compressed + 1
	if c>>8 < s.WordLo || c>>8 > s.WordHi {
		return 0, false, ErrRange
	}
	wordEnd := (c>>8)<<8 + 255
	i := sort.SearchInts(s.sorted, c) // smallest >= c
	if i < len(s.sorted) && s.sorted[i] <= wordEnd {
		return s.sorted[i] * s.TickSpacing, true, nil
	}
	return wordEnd * s.TickSpacing, false, nil
}

// Quote is one exact-input swap: what the pool returns (= QuoterV2 amountOut, sqrtPriceX96After) and its state after.
type Quote struct {
	Out, In   *uint256.Int // In < the amount asked only when the price hit the limit (the pool ran dry that way)
	SqrtAfter *uint256.Int
	TickAfter int
	LiqAfter  *uint256.Int
	Crossed   int // initialized ticks crossed (the swap's gas grows with it)
}

var maxU128 = new(uint256.Int).Sub(new(uint256.Int).Lsh(uint256.NewInt(1), 128), uint256.NewInt(1))

// ExactIn is UniswapV3Pool.swap(zeroForOne, +amountIn, no price limit) as QuoterV2 runs it. The Snapshot is not changed.
func (s *Snapshot) ExactIn(amountIn *uint256.Int, zeroForOne bool) (Quote, error) {
	if amountIn == nil || amountIn.IsZero() || s.TickSpacing <= 0 || s.FeePips >= 1_000_000 {
		return Quote{}, ErrBadInput
	}
	limit := new(uint256.Int).AddUint64(MinSqrtRatio, 1)
	if !zeroForOne {
		limit = new(uint256.Int).SubUint64(MaxSqrtRatio, 1)
	}
	remaining := new(uint256.Int).Set(amountIn)
	q := Quote{Out: new(uint256.Int), SqrtAfter: new(uint256.Int).Set(&s.SqrtPriceX96), TickAfter: s.Tick,
		LiqAfter: new(uint256.Int).Set(&s.Liquidity)}
	sp, liq := q.SqrtAfter, q.LiqAfter
	for !remaining.IsZero() && !sp.Eq(limit) {
		start := new(uint256.Int).Set(sp)
		next, initialized, err := s.nextInitialized(q.TickAfter, zeroForOne)
		if err != nil {
			return q, err
		}
		next = max(MinTick, min(MaxTick, next))
		spNext, _ := SqrtRatioAtTick(next)
		target := spNext
		if (zeroForOne && spNext.Lt(limit)) || (!zeroForOne && spNext.Gt(limit)) {
			target = limit
		}
		if liq.IsZero() { // computeSwapStep with zero liquidity: in = out = fee = 0, the price jumps to the target
			sp.Set(target)
		} else {
			nsp, in, o, fee, err := step(sp, target, liq, remaining, s.FeePips)
			if err != nil {
				return q, err
			}
			used := new(uint256.Int).Add(in, fee)
			if used.Gt(remaining) {
				return q, ErrMath
			}
			remaining.Sub(remaining, used)
			q.Out.Add(q.Out, o)
			sp.Set(nsp)
		}
		if sp.Eq(spNext) {
			if initialized {
				net := s.Net[next]
				if zeroForOne {
					net.Neg = !net.Neg
				}
				if net.Neg { // LiquidityMath.addDelta
					if liq.Lt(&net.Abs) {
						return q, ErrMath // 'LS'
					}
					liq.Sub(liq, &net.Abs)
				} else if liq.Add(liq, &net.Abs); liq.Gt(maxU128) {
					return q, ErrMath // 'LA'
				}
				q.Crossed++
			}
			if zeroForOne {
				q.TickAfter = next - 1
			} else {
				q.TickAfter = next
			}
		} else if !sp.Eq(start) {
			t, err := TickAtSqrtRatio(sp)
			if err != nil {
				return q, err
			}
			q.TickAfter = t
		}
	}
	q.In = new(uint256.Int).Sub(amountIn, remaining)
	return q, nil
}
