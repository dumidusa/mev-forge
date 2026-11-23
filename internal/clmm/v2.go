package clmm

// Aerodrome V2 (Solidly-style) pools in the local book. A 1:1 port of aerodrome-finance/contracts Pool.sol
// (main, read 2026-10-31): getAmountOut / _getAmountOut / _k / _f / _d / _get_y, every rounding and the quirks
// kept as they are, e.g. `_get_y` checks `_k(x0, y + 1)`, which divides by decimals AGAIN although x0 / y are
// already 1e18-scaled. The pool's state is just (reserve0, reserve1): every swap / mint / burn / sync ends
// with `Sync(reserve0, reserve1)`, so one log is the full new state. The fee comes from
// PoolFactory.getFee(pool, stable) (governance can change it, with no pool event): read every block.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/holiman/uint256"
)

var (
	selMetadata = sel4v("metadata()")
	selFactory  = sel4v("factory()")
	selGetFeeV2 = sel4v("getFee(address,bool)")
	TopicSyncV2 = topic("Sync(uint256,uint256)")
	// TopicSyncClassic: Uniswap V2 and its forks (HyperSwap V2 on HyperEVM) emit Sync(uint112, uint112): another topic,
	// the same two data words (each uint112 padded to 32 bytes).
	TopicSyncClassic = topic("Sync(uint112,uint112)")
	selToken0        = sel4v("token0()")
	selToken1        = sel4v("token1()")
	selGetReserves   = sel4v("getReserves()")
	e18              = uint256.NewInt(1e18)
	ErrNotV2         = errors.New("clmm: not an Aerodrome V2 pool")
	errV2Overflow    = fmt.Errorf("%w (v2 maths)", ErrMath)
)

func sel4v(sig string) []byte { t := topic(sig); b, _ := eth.ParseBytes(t); return b[:4] }

// V2Pool is one Aerodrome V2 pool (volatile x·y = k or stable x³y + y³x = k).
type V2Pool struct {
	Token0, Token1 string // lowercase
	Stable         bool
	Dec0, Dec1     uint256.Int // 10 ** decimals (as the pool stores them)
	R0, R1         uint256.Int
	FeeBps         uint64 // getFee: out of 10,000
	Factory        string
	// Classic = a Uniswap V2 fork (x·y = k, fee hard-coded in the pair's swap()): AmountOut is UniswapV2Library's
	// getAmountOut, Apply takes Sync(uint112,uint112), FeeBps is a setting (never read on-chain), Stable is false.
	Classic bool
}

func mul(a, b *uint256.Int) (*uint256.Int, error) {
	z, of := new(uint256.Int).MulOverflow(a, b)
	if of {
		return nil, errV2Overflow
	}
	return z, nil
}

func div(a, b *uint256.Int) (*uint256.Int, error) {
	if b.IsZero() {
		return nil, errV2Overflow
	}
	return new(uint256.Int).Div(a, b), nil
}

// mulDiv18 = (a * b) / 1e18 with overflow checks (Solidity 0.8 reverts on overflow).
func mulDiv18(a, b *uint256.Int) (*uint256.Int, error) {
	z, err := mul(a, b)
	if err != nil {
		return nil, err
	}
	return div(z, e18)
}

func (p *V2Pool) k(x, y *uint256.Int) (*uint256.Int, error) { // _k
	if !p.Stable {
		return mul(x, y)
	}
	xs, err := mul(x, e18)
	if err != nil {
		return nil, err
	}
	if xs, err = div(xs, &p.Dec0); err != nil {
		return nil, err
	}
	ys, err := mul(y, e18)
	if err != nil {
		return nil, err
	}
	if ys, err = div(ys, &p.Dec1); err != nil {
		return nil, err
	}
	return f(xs, ys)
}

func f(x0, y *uint256.Int) (*uint256.Int, error) { // _f: a = x0*y/1e18; b = x0*x0/1e18 + y*y/1e18; a*b/1e18
	a, err := mulDiv18(x0, y)
	if err != nil {
		return nil, err
	}
	xx, err := mulDiv18(x0, x0)
	if err != nil {
		return nil, err
	}
	yy, err := mulDiv18(y, y)
	if err != nil {
		return nil, err
	}
	b, of := new(uint256.Int).AddOverflow(xx, yy)
	if of {
		return nil, errV2Overflow
	}
	return mulDiv18(a, b)
}

func d(x0, y *uint256.Int) (*uint256.Int, error) { // _d: 3*x0*(y*y/1e18)/1e18 + (x0*x0/1e18)*x0/1e18
	yy, err := mulDiv18(y, y)
	if err != nil {
		return nil, err
	}
	t, err := mul(uint256.NewInt(3), x0)
	if err != nil {
		return nil, err
	}
	first, err := mulDiv18(t, yy)
	if err != nil {
		return nil, err
	}
	xx, err := mulDiv18(x0, x0)
	if err != nil {
		return nil, err
	}
	second, err := mulDiv18(xx, x0)
	if err != nil {
		return nil, err
	}
	s, of := new(uint256.Int).AddOverflow(first, second)
	if of {
		return nil, errV2Overflow
	}
	return s, nil
}

func (p *V2Pool) getY(x0, xy, y0 *uint256.Int) (*uint256.Int, error) { // _get_y, 255 Newton steps max
	y := new(uint256.Int).Set(y0)
	one := uint256.NewInt(1)
	for i := 0; i < 255; i++ {
		k, err := f(x0, y)
		if err != nil {
			return nil, err
		}
		dd, err := d(x0, y)
		if err != nil {
			return nil, err
		}
		if k.Lt(xy) {
			num, err := mul(new(uint256.Int).Sub(xy, k), e18)
			if err != nil {
				return nil, err
			}
			dy, err := div(num, dd)
			if err != nil {
				return nil, err
			}
			if dy.IsZero() {
				if k.Eq(xy) {
					return y, nil
				}
				k1, err := p.k(x0, new(uint256.Int).Add(y, one)) // the pool's quirk: _k, not _f
				if err != nil {
					return nil, err
				}
				if k1.Gt(xy) {
					return new(uint256.Int).Add(y, one), nil
				}
				dy = new(uint256.Int).Set(one)
			}
			if _, of := y.AddOverflow(y, dy); of {
				return nil, errV2Overflow
			}
		} else {
			num, err := mul(new(uint256.Int).Sub(k, xy), e18)
			if err != nil {
				return nil, err
			}
			dy, err := div(num, dd)
			if err != nil {
				return nil, err
			}
			if dy.IsZero() {
				if k.Eq(xy) {
					return y, nil
				}
				if y.IsZero() {
					return nil, errV2Overflow // y - 1 underflows: the pool reverts
				}
				fm, err := f(x0, new(uint256.Int).Sub(y, one))
				if err != nil {
					return nil, err
				}
				if fm.Lt(xy) {
					return y, nil
				}
				dy = new(uint256.Int).Set(one)
			}
			if y.Lt(dy) {
				return nil, errV2Overflow
			}
			y.Sub(y, dy)
		}
	}
	return nil, fmt.Errorf("%w: !y", ErrMath)
}

// AmountOut = Pool.getAmountOut(amountIn, tokenIn); zeroForOne = tokenIn is token0.
func (p *V2Pool) AmountOut(amountIn *uint256.Int, zeroForOne bool) (*uint256.Int, error) {
	if amountIn == nil || amountIn.IsZero() {
		return nil, ErrBadInput
	}
	if p.Classic {
		return p.classicOut(amountIn, zeroForOne)
	}
	fee, err := mul(amountIn, uint256.NewInt(p.FeeBps))
	if err != nil {
		return nil, err
	}
	in := new(uint256.Int).Sub(amountIn, new(uint256.Int).Div(fee, uint256.NewInt(10_000)))
	r0, r1 := &p.R0, &p.R1
	if !p.Stable {
		rA, rB := r0, r1
		if !zeroForOne {
			rA, rB = r1, r0
		}
		num, err := mul(in, rB)
		if err != nil {
			return nil, err
		}
		den, of := new(uint256.Int).AddOverflow(rA, in)
		if of {
			return nil, errV2Overflow
		}
		return div(num, den)
	}
	xy, err := p.k(r0, r1)
	if err != nil {
		return nil, err
	}
	n0, err := mul(r0, e18)
	if err != nil {
		return nil, err
	}
	if n0, err = div(n0, &p.Dec0); err != nil {
		return nil, err
	}
	n1, err := mul(r1, e18)
	if err != nil {
		return nil, err
	}
	if n1, err = div(n1, &p.Dec1); err != nil {
		return nil, err
	}
	rA, rB, decIn, decOut := n0, n1, &p.Dec0, &p.Dec1
	if !zeroForOne {
		rA, rB, decIn, decOut = n1, n0, &p.Dec1, &p.Dec0
	}
	inN, err := mul(in, e18)
	if err != nil {
		return nil, err
	}
	if inN, err = div(inN, decIn); err != nil {
		return nil, err
	}
	x0, of := new(uint256.Int).AddOverflow(inN, rA)
	if of {
		return nil, errV2Overflow
	}
	y, err := p.getY(x0, xy, rB)
	if err != nil {
		return nil, err
	}
	if rB.Lt(y) {
		return nil, errV2Overflow
	}
	out, err := mul(new(uint256.Int).Sub(rB, y), decOut)
	if err != nil {
		return nil, err
	}
	return div(out, e18)
}

// classicOut = UniswapV2Library.getAmountOut with the fee in basis points: in·(10,000 − fee)·rOut /
// (rIn·10,000 + in·(10,000 − fee)). For fee 30 this is the same floor as Uniswap's in·997·rOut / (rIn·1,000 + in·997)
// (numerator and denominator are both ×10). The pair reverts on zero reserves: ErrBadInput.
func (p *V2Pool) classicOut(amountIn *uint256.Int, zeroForOne bool) (*uint256.Int, error) {
	if p.FeeBps >= 10_000 {
		return nil, errV2Overflow
	}
	rIn, rOut := &p.R0, &p.R1
	if !zeroForOne {
		rIn, rOut = &p.R1, &p.R0
	}
	if rIn.IsZero() || rOut.IsZero() {
		return nil, ErrBadInput
	}
	withFee, err := mul(amountIn, uint256.NewInt(10_000-p.FeeBps))
	if err != nil {
		return nil, err
	}
	num, err := mul(withFee, rOut)
	if err != nil {
		return nil, err
	}
	den, err := mul(rIn, uint256.NewInt(10_000))
	if err != nil {
		return nil, err
	}
	den, of := den.AddOverflow(den, withFee)
	if of {
		return nil, errV2Overflow
	}
	return div(num, den)
}

// Apply a Sync log (the only event that changes what a swap reads). Other logs: no change.
func (p *V2Pool) Apply(l eth.Log) (bool, error) {
	want := TopicSyncV2
	if p.Classic {
		want = TopicSyncClassic
	}
	if len(l.Topics) == 0 || strings.ToLower(l.Topics[0]) != want {
		return false, nil
	}
	if len(l.Data) < 64 {
		return false, ErrBadLog
	}
	p.R0.SetBytes32(l.Data[:32])
	p.R1.SetBytes32(l.Data[32:64])
	return true, nil
}

func word20(b []byte) string { return "0x" + strings.ToLower(fmt.Sprintf("%x", b[12:32])) }

// LoadV2 reads one Aerodrome V2 pool at block: metadata() + factory(), then factory.getFee(pool, stable).
func LoadV2(ctx context.Context, rpc multicall.Caller, mc, pool string, block any) (*V2Pool, error) {
	res, err := multicall.Do(ctx, rpc, mc, []multicall.Call{{Target: pool, Data: selMetadata}, {Target: pool, Data: selFactory}}, block)
	if err != nil {
		return nil, err
	}
	if !ok32(res[0], 7) || !ok32(res[1], 1) {
		return nil, fmt.Errorf("%w: %s", ErrNotV2, pool)
	}
	m := res[0].Data
	p := &V2Pool{Stable: new(uint256.Int).SetBytes32(m[128:160]).Uint64() == 1, Token0: word20(m[160:192]),
		Token1: word20(m[192:224]), Factory: word20(res[1].Data[:32])}
	p.Dec0.SetBytes32(m[:32])
	p.Dec1.SetBytes32(m[32:64])
	p.R0.SetBytes32(m[64:96])
	p.R1.SetBytes32(m[96:128])
	if p.Dec0.IsZero() || p.Dec1.IsZero() {
		return nil, fmt.Errorf("%w: %s has no decimals", ErrNotV2, pool)
	}
	fee, err := multicall.Do(ctx, rpc, mc, []multicall.Call{{Target: p.Factory, Data: p.feeCall(pool)}}, block)
	if err != nil {
		return nil, err
	}
	if !ok32(fee[0], 1) {
		return nil, fmt.Errorf("%w: %s getFee failed", ErrNotV2, pool)
	}
	f := new(uint256.Int).SetBytes32(fee[0].Data[:32])
	if !f.IsUint64() || f.Uint64() >= 10_000 {
		return nil, fmt.Errorf("%w: %s fee %s", ErrNotV2, pool, f.Dec())
	}
	p.FeeBps = f.Uint64()
	return p, nil
}

// LoadV2Classic reads one Uniswap V2 fork pair at block: token0(), token1(), getReserves(), factory(). feeBps is the
// fork's hard-coded swap fee (a setting: check it against real swaps, e.g. liqbot hyper-arb's V2 fee check).
func LoadV2Classic(ctx context.Context, rpc multicall.Caller, mc, pool string, block any, feeBps uint64) (*V2Pool, error) {
	if feeBps >= 10_000 {
		return nil, fmt.Errorf("%w: fee %d bps", ErrNotV2, feeBps)
	}
	res, err := multicall.Do(ctx, rpc, mc, []multicall.Call{{Target: pool, Data: selToken0}, {Target: pool, Data: selToken1},
		{Target: pool, Data: selGetReserves}, {Target: pool, Data: selFactory}}, block)
	if err != nil {
		return nil, err
	}
	if !ok32(res[0], 1) || !ok32(res[1], 1) || !ok32(res[2], 3) || !ok32(res[3], 1) {
		return nil, fmt.Errorf("%w: %s is not a Uniswap V2 pair (getter failed)", ErrNotV2, pool)
	}
	p := &V2Pool{Classic: true, FeeBps: feeBps, Token0: word20(res[0].Data[:32]), Token1: word20(res[1].Data[:32]),
		Factory: word20(res[3].Data[:32])}
	p.R0.SetBytes32(res[2].Data[:32])
	p.R1.SetBytes32(res[2].Data[32:64])
	p.Dec0.SetOne() // not used by the x·y = k maths
	p.Dec1.SetOne()
	return p, nil
}

// feeCall = PoolFactory.getFee(pool, stable).
func (p *V2Pool) feeCall(pool string) []byte {
	a, _ := eth.ParseBytes(pool)
	var w [64]byte
	copy(w[12:32], a)
	if p.Stable {
		w[63] = 1
	}
	return append(append([]byte{}, selGetFeeV2...), w[:]...)
}
