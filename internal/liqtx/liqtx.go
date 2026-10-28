// Package liqtx builds the calldata for our Liquidator contract
// (contracts/src/Liquidator.sol). Appends into a caller buffer: no
// allocation on the hot path once the buffer has grown (W3.4 / W5).
package liqtx

import (
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

// SelLiquidateMorpho = keccak256("liquidateMorpho((address,address,address,address,uint256),address,uint256,uint256,uint256,uint256,bytes)")[:4]
// (pinned in liqtx_test.go; same as `cast sig`).
var SelLiquidateMorpho = [4]byte{0x32, 0x71, 0xfa, 0x6f}

// SelLiquidateMorphoBatch = keccak256("liquidateMorphoBatch((address,address,address,address,uint256),(address,uint256,uint256)[],uint256,uint256,uint256,bytes)")[:4]
// (W5.1e, pinned in liqtx_test.go).
var SelLiquidateMorphoBatch = [4]byte{0x16, 0x54, 0x5e, 0x5d}

// BatchLiq is one borrower of a batch: exactly one of Seized / RepaidShares is non-zero (Morpho rule).
type BatchLiq struct {
	Borrower     morpho.Addr
	Seized       uint256.Int
	RepaidShares uint256.Int
}

// MaxBatch = Liquidator.MAX_BATCH.
const MaxBatch = 32

// Hop flags (one byte per hop, Liquidator._sellNew).
const FlagAeroV2 = 1 << 1

const hopLen = 41 // pool(20) | flags(1) | tokenOut(20)

// AppendHop adds one sell hop to a route.
func AppendHop(route []byte, pool morpho.Addr, flags byte, tokenOut morpho.Addr) []byte {
	route = append(route, pool[:]...)
	route = append(route, flags)
	return append(route, tokenOut[:]...)
}

// AppendLiquidateMorpho appends liquidateMorpho(mp, borrower, seized,
// repaidShares, minProfit, deadline, route) to dst (ABI v2).
func AppendLiquidateMorpho(dst []byte, mp *morpho.MarketParams, borrower morpho.Addr,
	seized, repaidShares, minProfit *uint256.Int, deadline uint64, route []byte) []byte {
	dst = append(dst, SelLiquidateMorpho[:]...)
	for _, a := range []morpho.Addr{mp.LoanToken, mp.CollateralToken, mp.Oracle, mp.IRM} {
		dst = addr(dst, a)
	}
	dst = word(dst, &mp.LLTV)
	dst = addr(dst, borrower)
	dst = word(dst, seized)
	dst = word(dst, repaidShares)
	dst = word(dst, minProfit)
	dst = word(dst, uint256.NewInt(deadline))
	dst = word(dst, uint256.NewInt(11*32)) // offset of `route`: 11 head words
	dst = word(dst, uint256.NewInt(uint64(len(route))))
	dst = append(dst, route...)
	if r := len(route) % 32; r != 0 {
		dst = append(dst, make([]byte, 32-r)...)
	}
	return dst
}

// AppendLiquidateMorphoBatch appends liquidateMorphoBatch(mp, liqs, flashAssets, minProfit, deadline, route)
// (ABI v2: 10 head words, then the liqs array (static tuples inline), then the route bytes).
func AppendLiquidateMorphoBatch(dst []byte, mp *morpho.MarketParams, liqs []BatchLiq,
	flashAssets, minProfit *uint256.Int, deadline uint64, route []byte) []byte {
	dst = append(dst, SelLiquidateMorphoBatch[:]...)
	for _, a := range []morpho.Addr{mp.LoanToken, mp.CollateralToken, mp.Oracle, mp.IRM} {
		dst = addr(dst, a)
	}
	dst = word(dst, &mp.LLTV)
	const head = 10 * 32
	dst = word(dst, uint256.NewInt(head)) // offset of liqs
	dst = word(dst, flashAssets)
	dst = word(dst, minProfit)
	dst = word(dst, uint256.NewInt(deadline))
	dst = word(dst, uint256.NewInt(uint64(head+32+96*len(liqs)))) // offset of route
	dst = word(dst, uint256.NewInt(uint64(len(liqs))))
	for i := range liqs {
		dst = addr(dst, liqs[i].Borrower)
		dst = word(dst, &liqs[i].Seized)
		dst = word(dst, &liqs[i].RepaidShares)
	}
	dst = word(dst, uint256.NewInt(uint64(len(route))))
	dst = append(dst, route...)
	if r := len(route) % 32; r != 0 {
		dst = append(dst, make([]byte, 32-r)...)
	}
	return dst
}

func addr(dst []byte, a morpho.Addr) []byte {
	dst = append(dst, make([]byte, 12)...)
	return append(dst, a[:]...)
}

func word(dst []byte, x *uint256.Int) []byte {
	b := x.Bytes32()
	return append(dst, b[:]...)
}
