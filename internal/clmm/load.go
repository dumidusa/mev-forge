package clmm

// Load reads one pool's swap state at ONE block (every call pinned to the same block): slot0, liquidity, fee,
// tickSpacing, the bitmap words around the price, then ticks(t).liquidityNet of every set bit. Works for
// Uniswap V3 pools and Aerodrome Slipstream CL pools (same getters for what the swap reads; Slipstream's ticks()
// also puts liquidityNet second; its slot0 has no feeProtocol, but sqrtPriceX96 and tick are words 0 and 1).
// Cost: 2 multicalls (+1 per 200 initialized ticks). Not on the hot path: step 2 keeps it fresh from events.

import (
	"context"
	"fmt"
	"math/bits"

	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/holiman/uint256"
)

// Selectors, keccak-checked (load_test.go pins them).
var (
	selSlot0       = []byte{0x38, 0x50, 0xc7, 0xbd} // slot0()
	selLiquidity   = []byte{0x1a, 0x68, 0x65, 0x02} // liquidity()
	selFee         = []byte{0xdd, 0xca, 0x3f, 0x43} // fee()
	selTickSpacing = []byte{0xd0, 0xc9, 0x3a, 0x7c} // tickSpacing()
	selTickBitmap  = []byte{0x53, 0x39, 0xc2, 0x96} // tickBitmap(int16)
	selTicks       = []byte{0xf3, 0x0d, 0xba, 0x93} // ticks(int24)
)

// word32 is a signed int (int16 / int24) as a 32-byte ABI word (two's complement).
func word32(v int) []byte {
	var b [32]byte
	u := uint64(int64(v))
	fill := byte(0)
	if v < 0 {
		fill = 0xff
	}
	for i := 0; i < 24; i++ {
		b[i] = fill
	}
	for i := 0; i < 8; i++ {
		b[31-i] = byte(u >> (8 * i))
	}
	return b[:]
}

func callWith(sel []byte, arg int) []byte { return append(append([]byte{}, sel...), word32(arg)...) }

// signedWord decodes a two's complement 256-bit word.
func signedWord(b []byte) Signed {
	var v uint256.Int
	v.SetBytes32(b)
	if b[0]&0x80 == 0 {
		return Signed{Abs: v}
	}
	v.Neg(&v)
	return Signed{Neg: true, Abs: v}
}

// smallInt decodes a sign-extended int24 / int16 / uint24 word; errors if it does not fit an int32.
func smallInt(b []byte) (int, error) {
	s := signedWord(b)
	if !s.Abs.IsUint64() || s.Abs.Uint64() > 1<<31 {
		return 0, fmt.Errorf("clmm: value does not fit int32")
	}
	if s.Neg {
		return -int(s.Abs.Uint64()), nil
	}
	return int(s.Abs.Uint64()), nil
}

func ok32(r multicall.Result, n int) bool { return r.OK && len(r.Data) >= 32*n }

// Load reads pool at block (an eth_call block param: "0x.." number, "latest", or {"blockHash": ..}) with span
// bitmap words each side of the current word (span 2 = 5 words = 1,280 tick spacings around the price).
func Load(ctx context.Context, rpc multicall.Caller, mc, pool string, block any, span int) (*Snapshot, error) {
	if span < 0 || span > 64 {
		return nil, fmt.Errorf("clmm: span %d (0..64)", span)
	}
	res, err := multicall.Do(ctx, rpc, mc, []multicall.Call{
		{Target: pool, Data: selSlot0}, {Target: pool, Data: selLiquidity},
		{Target: pool, Data: selFee}, {Target: pool, Data: selTickSpacing},
	}, block)
	if err != nil {
		return nil, err
	}
	if !ok32(res[0], 2) || !ok32(res[1], 1) || !ok32(res[2], 1) || !ok32(res[3], 1) {
		return nil, fmt.Errorf("clmm: %s is not a V3 / CL pool (getter failed)", pool)
	}
	s := &Snapshot{Net: map[int]Signed{}, Gross: map[int]uint256.Int{}}
	s.SqrtPriceX96.SetBytes32(res[0].Data[:32])
	if s.Tick, err = smallInt(res[0].Data[32:64]); err != nil {
		return nil, err
	}
	s.Liquidity.SetBytes32(res[1].Data[:32])
	fee, err := smallInt(res[2].Data[:32])
	if err != nil || fee < 0 || fee >= 1_000_000 {
		return nil, fmt.Errorf("clmm: %s fee %d", pool, fee)
	}
	s.FeePips = uint64(fee)
	if s.TickSpacing, err = smallInt(res[3].Data[:32]); err != nil || s.TickSpacing <= 0 {
		return nil, fmt.Errorf("clmm: %s tick spacing %d", pool, s.TickSpacing)
	}
	if s.SqrtPriceX96.Lt(MinSqrtRatio) || !s.SqrtPriceX96.Lt(MaxSqrtRatio) {
		return nil, fmt.Errorf("clmm: %s price out of range (not initialized?)", pool)
	}
	w := floorDiv(s.Tick, s.TickSpacing) >> 8
	s.WordLo, s.WordHi = w-span, w+span
	lo, hi := floorDiv(MinTick, s.TickSpacing)>>8, (MaxTick/s.TickSpacing)>>8 // the words that can hold ticks
	s.WordLo, s.WordHi = max(s.WordLo, lo), min(s.WordHi, hi)
	var calls []multicall.Call
	for p := s.WordLo; p <= s.WordHi; p++ {
		calls = append(calls, multicall.Call{Target: pool, Data: callWith(selTickBitmap, p)})
	}
	if res, err = multicall.Do(ctx, rpc, mc, calls, block); err != nil {
		return nil, err
	}
	var ticks []int
	for i, r := range res {
		if !ok32(r, 1) {
			return nil, fmt.Errorf("clmm: %s tickBitmap(%d) failed", pool, s.WordLo+i)
		}
		for j := 0; j < 4; j++ { // the word's 4 uint64 limbs, bit 0 = lowest
			limb := uint64(0)
			for k := 0; k < 8; k++ {
				limb |= uint64(r.Data[31-8*j-k]) << (8 * k)
			}
			for limb != 0 {
				bit := bits.TrailingZeros64(limb)
				limb &= limb - 1
				ticks = append(ticks, ((s.WordLo+i)*256+64*j+bit)*s.TickSpacing)
			}
		}
	}
	for at := 0; at < len(ticks); at += 200 {
		part := ticks[at:min(at+200, len(ticks))]
		calls = calls[:0]
		for _, t := range part {
			calls = append(calls, multicall.Call{Target: pool, Data: callWith(selTicks, t)})
		}
		if res, err = multicall.Do(ctx, rpc, mc, calls, block); err != nil {
			return nil, err
		}
		for i, r := range res {
			if !ok32(r, 2) {
				return nil, fmt.Errorf("clmm: %s ticks(%d) failed", pool, part[i])
			}
			var g uint256.Int // (uint128 liquidityGross, int128 liquidityNet, ...)
			g.SetBytes32(r.Data[:32])
			if g.IsZero() {
				return nil, fmt.Errorf("clmm: %s tick %d is in the bitmap but has no liquidityGross", pool, part[i])
			}
			s.Gross[part[i]] = g
			s.Net[part[i]] = signedWord(r.Data[32:64])
		}
	}
	return s, nil
}
