package clmm

// Uniswap V2 pairs (and exact forks with the same code: SushiSwap on Ethereum) in the local book, as a V2Pool with
// Uni = true. UniswapV2Pair.sol + UniswapV2Library.getAmountOut (v2-core / v2-periphery, read 2026-11-23):
//
//	amountInWithFee = amountIn * 997
//	amountOut       = amountInWithFee * reserveOut / (reserveIn * 1000 + amountInWithFee)        (floored)
//
// The fee is fixed in the bytecode (0.3 %), so nothing is read per block. Every swap / mint / burn / sync ends with
// Sync(uint112 reserve0, uint112 reserve1): one log is the full new state (a different topic from Aerodrome's
// Sync(uint256,uint256)).

import (
	"context"
	"fmt"

	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/holiman/uint256"
)

var (
	TopicSyncUniV2 = topic("Sync(uint112,uint112)")
	selToken0      = sel4v("token0()")
	selToken1      = sel4v("token1()")
	selReserves    = sel4v("getReserves()")
)

// uniAmountOut = UniswapV2Library.getAmountOut (the pair reverts on a zero output: an error here).
func (p *V2Pool) uniAmountOut(amountIn *uint256.Int, zeroForOne bool) (*uint256.Int, error) {
	rIn, rOut := &p.R0, &p.R1
	if !zeroForOne {
		rIn, rOut = &p.R1, &p.R0
	}
	if rIn.IsZero() || rOut.IsZero() {
		return nil, fmt.Errorf("%w: no liquidity", ErrBadInput)
	}
	withFee, err := mul(amountIn, uint256.NewInt(997))
	if err != nil {
		return nil, err
	}
	num, err := mul(withFee, rOut)
	if err != nil {
		return nil, err
	}
	den, err := mul(rIn, uint256.NewInt(1000))
	if err != nil {
		return nil, err
	}
	if _, of := den.AddOverflow(den, withFee); of {
		return nil, errV2Overflow
	}
	out, err := div(num, den)
	if err != nil {
		return nil, err
	}
	if out.IsZero() {
		return nil, fmt.Errorf("%w: zero output", ErrBadInput)
	}
	return out, nil
}

// LoadUniV2 reads one Uniswap V2 pair at block: token0 / token1 / getReserves / factory in one multicall.
func LoadUniV2(ctx context.Context, rpc multicall.Caller, mc, pool string, block any) (*V2Pool, error) {
	res, err := multicall.Do(ctx, rpc, mc, []multicall.Call{{Target: pool, Data: selToken0}, {Target: pool, Data: selToken1},
		{Target: pool, Data: selReserves}, {Target: pool, Data: selFactory}}, block)
	if err != nil {
		return nil, err
	}
	if !ok32(res[0], 1) || !ok32(res[1], 1) || !ok32(res[2], 3) || !ok32(res[3], 1) {
		return nil, fmt.Errorf("clmm: %s is not a Uniswap V2 pair", pool)
	}
	p := &V2Pool{Uni: true, FeeBps: 30, Token0: word20(res[0].Data[:32]), Token1: word20(res[1].Data[:32]),
		Factory: word20(res[3].Data[:32])}
	p.R0.SetBytes32(res[2].Data[:32])
	p.R1.SetBytes32(res[2].Data[32:64])
	return p, nil
}
