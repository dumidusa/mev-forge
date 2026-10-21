package liqtx

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

func TestSelector(t *testing.T) {
	h := keccak.Sum256([]byte("liquidateMorpho((address,address,address,address,uint256),address,uint256,uint256,uint256,uint256,bytes)"))
	if !bytes.Equal(h[:4], SelLiquidateMorpho[:]) {
		t.Fatalf("selector %x, keccak says %x", SelLiquidateMorpho, h[:4])
	}
}

func a(s string) (x morpho.Addr) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 20 {
		panic(s)
	}
	copy(x[:], b)
	return
}

// The vector is from an independent encoder (foundry `cast calldata`, 2026-10-21):
// USDC loan / cbBTC collateral, LLTV 86%, seized 1e6, repaidShares 0, minProfit 5,
// deadline 1760000000, one AeroV2 hop (pool 0x..c1 -> token 0x..d1).
const want = "3271fa6f" +
	"000000000000000000000000833589fcd6edb6e08f4c7c32d4f71b54bda02913" +
	"000000000000000000000000cb585250f852c6c6bf90434ab21a00f02833a4af" +
	"0000000000000000000000000000000000000000000000000000000000000001" +
	"00000000000000000000000046415998764c29ab2a25cbea6254146d50d22687" +
	"0000000000000000000000000000000000000000000000000bef55718ad60000" +
	"00000000000000000000000000000000000000000000000000000000000000b0" +
	"00000000000000000000000000000000000000000000000000000000000f4240" +
	"0000000000000000000000000000000000000000000000000000000000000000" +
	"0000000000000000000000000000000000000000000000000000000000000005" +
	"0000000000000000000000000000000000000000000000000000000068e77800" +
	"0000000000000000000000000000000000000000000000000000000000000160" +
	"0000000000000000000000000000000000000000000000000000000000000029" +
	"00000000000000000000000000000000000000c10200000000000000000000000000000000000000d10000000000000000000000000000000000000000000000"

func TestAppendLiquidateMorpho(t *testing.T) {
	mp := morpho.MarketParams{
		LoanToken:       a("833589fcd6edb6e08f4c7c32d4f71b54bda02913"),
		CollateralToken: a("cb585250f852c6c6bf90434ab21a00f02833a4af"),
		Oracle:          a("0000000000000000000000000000000000000001"),
		IRM:             a("46415998764c29ab2a25cbea6254146d50d22687"),
	}
	mp.LLTV.SetUint64(860000000000000000)
	route := AppendHop(nil, a("00000000000000000000000000000000000000c1"), FlagAeroV2, a("00000000000000000000000000000000000000d1"))
	if len(route) != hopLen {
		t.Fatalf("hop %d bytes, want %d", len(route), hopLen)
	}
	buf := make([]byte, 0, 512)
	got := AppendLiquidateMorpho(buf, &mp, a("00000000000000000000000000000000000000b0"),
		uint256.NewInt(1_000_000), new(uint256.Int), uint256.NewInt(5), 1760000000, route)
	if hex.EncodeToString(got) != want {
		t.Fatalf("calldata\n got %x\nwant %s", got, want)
	}
	if n := testing.AllocsPerRun(100, func() {
		AppendLiquidateMorpho(buf[:0], &mp, mp.Oracle, uint256.NewInt(1), uint256.NewInt(2), uint256.NewInt(3), 4, route)
	}); n > 3 { // NewInt args + padding; the buffer itself is reused
		t.Fatalf("%v allocs per call", n)
	}
}

func BenchmarkAppendLiquidateMorpho(b *testing.B) {
	var mp morpho.MarketParams
	route := AppendHop(AppendHop(nil, mp.Oracle, 0, mp.IRM), mp.Oracle, FlagAeroV2, mp.LoanToken)
	buf := make([]byte, 0, 512)
	seized, zero := uint256.NewInt(1_000_000), new(uint256.Int)
	for i := 0; i < b.N; i++ {
		buf = AppendLiquidateMorpho(buf[:0], &mp, mp.Oracle, seized, zero, zero, 1760000000, route)
	}
}
