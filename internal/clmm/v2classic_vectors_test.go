package clmm

import (
	"testing"

	"github.com/holiman/uint256"
)

// Ethereum Uniswap V2 / Sushi vectors for Classic pools (mevshare-dry), hand-computed with UniswapV2Library.getAmountOut:
//
//	1 WETH -> USDC on 1,000 WETH / 2,000,000 USDC: 997e18 x 2e12 / (1e21 x 1000 + 997e18) = 1,992.013962 USDC
//	570,666 in on (3,993,383 / 9,943,864): 568,954,002 x 9,943,864 / 4,562,337,002 = 1,240,066
//	   (the Aerodrome formula in - in x 30 / 10000 gives 1,240,068 here: the two are NOT interchangeable)
func TestClassicVectorsEthereum(t *testing.T) {
	for _, c := range []struct {
		r0, r1, in string
		zfo        bool
		want       string
	}{
		{"1000000000000000000000", "2000000000000", "1000000000000000000", true, "1992013962"},
		{"1000000000000000000000", "2000000000000", "5000000000", false, "2486302890046558951"},
		{"3993383", "9943864", "570666", true, "1240066"},
	} {
		p := &V2Pool{Classic: true, FeeBps: 30}
		p.R0.Set(u256(t, c.r0))
		p.R1.Set(u256(t, c.r1))
		got, err := p.AmountOut(u256(t, c.in), c.zfo)
		if err != nil || got.Dec() != c.want {
			t.Fatalf("%v: got %v (%v), want %s", c, got, err, c.want)
		}
	}
	aero := &V2Pool{FeeBps: 30}
	aero.R0.SetUint64(3993383)
	aero.R1.SetUint64(9943864)
	if got, _ := aero.AmountOut(uint256.NewInt(570666), true); got.Uint64() != 1240068 {
		t.Fatalf("aerodrome formula: %v", got)
	}
	p := &V2Pool{Classic: true, FeeBps: 30}
	p.R0.SetUint64(1000)
	p.R1.SetUint64(1000)
	if out, err := p.AmountOut(uint256.NewInt(1), true); err == nil && !out.IsZero() { // 997 x 1000 / 1000997 = 0
		t.Fatalf("zero output: got %v", out)
	}
}
