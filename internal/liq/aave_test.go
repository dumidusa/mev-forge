package liq

import (
	"math"
	"testing"

	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/holiman/uint256"
)

// config word: LT << 16 | LB << 32 | decimals << 48 | protocol fee << 152
func cfgWord(lt, lb, dec, fee uint64) uint256.Int {
	var c, x uint256.Int
	for _, f := range []struct{ v, at uint64 }{{lt, 16}, {lb, 32}, {dec, 48}, {fee, 152}} {
		x.SetUint64(f.v)
		x.Lsh(&x, uint(f.at))
		c.Or(&c, &x)
	}
	return c
}

// Hand-computed: 1 WETH ($3000, LT 83%, bonus 5%, fee 10%) vs 2500 USDC debt.
// HF = 3000*0.83/2500 = 0.996. Close factor 50% (HF > 0.95, both legs >= $2000):
// cover = min(1250, 3000/1.05) = $1250; bonus = 1250 * 0.05 * 0.9 = $56.25 GROSS.
func TestAaveHandComputed(t *testing.T) {
	s := aave.NewState()
	var weth, usdc, user aave.Addr
	weth[0], usdc[0], user[0] = 1, 2, 9
	ray := *uint256.MustFromDecimal("1000000000000000000000000000")
	s.SetReserve(aave.Reserve{Asset: weth, ID: 0, Config: cfgWord(8300, 10500, 18, 1000), LiquidityIndex: ray, VariableBorrowIndex: ray, LastUpdate: 100})
	s.SetReserve(aave.Reserve{Asset: usdc, ID: 1, Config: cfgWord(7800, 10450, 6, 1000), LiquidityIndex: ray, VariableBorrowIndex: ray, LastUpdate: 100})
	var cfg uint256.Int
	cfg.SetUint64(0b0110) // bit 1 = WETH collateral (id 0), bit 2 = USDC borrowed (id 1)
	s.SetUser(user, aave.User{Config: cfg,
		Coll: []aave.Bal{{ID: 0, Scaled: *uint256.MustFromDecimal("1000000000000000000")}},
		Debt: []aave.Bal{{ID: 1, Scaled: *uint256.NewInt(2500e6)}}})
	px := map[aave.Addr]float64{weth: 3000e8, usdc: 1e8}
	price := func(a aave.Addr) (float64, bool) { p, ok := px[a]; return p, ok }

	est, checked, _ := EstimateAave(s, 100, nil, price, nil)
	if checked != 1 || len(est) != 1 || math.Abs(est[0].HF-0.996) > 1e-12 {
		t.Fatalf("est %+v checked %d", est, checked)
	}
	b := BestAave(&est[0], 0.996, 1e8)
	if b.Coll != weth || b.Debt != usdc || math.Abs(b.DebtToCover-1250e8) > 1 || math.Abs(b.BonusUSD-56.25) > 1e-9 {
		t.Errorf("best %+v", b)
	}
	// HF < 0.95: close factor 100% -> cover = min(2500, 3000/1.05 = 2857.14) = 2500 -> 2500*0.05*0.9 = 112.5
	if b := BestAave(&est[0], 0.94, 1e8); math.Abs(b.BonusUSD-112.5) > 1e-9 {
		t.Errorf("cf 100%%: %+v", b)
	}
	// at $3100: HF = 1.0292 -> not a stage-1 candidate
	px[weth] = 3100e8
	if est, _, _ := EstimateAave(s, 100, nil, price, nil); len(est) != 0 {
		t.Errorf("healthy user passed stage 1: %+v", est)
	}
	// eMode 1 with LT 93% on WETH: HF = 3000*0.93/2500 = 1.116
	px[weth] = 3000e8
	u := s.Users[user]
	u.EMode = 1
	var bm uint256.Int
	bm.SetUint64(1) // reserve id 0
	em := map[uint8]EMode{1: {LT: 9300, LB: 10100, Bitmap: bm}}
	if est, _, _ := EstimateAave(s, 100, em, price, nil); len(est) != 0 {
		t.Errorf("eMode threshold not applied: %+v", est)
	}
}

func TestReserveBits(t *testing.T) {
	c := cfgWord(8300, 10500, 18, 1000)
	if ReserveLT(&c) != 8300 || ReserveLB(&c) != 10500 || ReserveDecimals(&c) != 18 || ReserveLiqFee(&c) != 1000 {
		t.Error("bits")
	}
}

// Hand-computed with plain Python integers (same formulas): 0.98 scaled WETH
// at income index 1.02 (3%/yr), 2400 USDC scaled debt at index 1.05 (6%/yr),
// both 1 h since the last update, WETH $3000 LT 83%.
func TestAaveHFExactBothVariants(t *testing.T) {
	s := aave.NewState()
	var weth, usdc, user aave.Addr
	weth[0], usdc[0], user[0] = 1, 2, 9
	s.SetReserve(aave.Reserve{Asset: weth, ID: 0, Config: cfgWord(8300, 10500, 18, 1000),
		LiquidityIndex: *uint256.MustFromDecimal("1020000000000000000000000000"), LiquidityRate: *uint256.MustFromDecimal("30000000000000000000000000"),
		VariableBorrowIndex: *uint256.MustFromDecimal("1000000000000000000000000000"), LastUpdate: 1000})
	s.SetReserve(aave.Reserve{Asset: usdc, ID: 1, Config: cfgWord(7800, 10450, 6, 1000),
		LiquidityIndex:      *uint256.MustFromDecimal("1000000000000000000000000000"),
		VariableBorrowIndex: *uint256.MustFromDecimal("1050000000000000000000000000"), VariableBorrowRate: *uint256.MustFromDecimal("60000000000000000000000000"), LastUpdate: 1000})
	var cfg uint256.Int
	cfg.SetUint64(0b0110)
	s.SetUser(user, aave.User{Config: cfg,
		Coll: []aave.Bal{{ID: 0, Scaled: *uint256.MustFromDecimal("980000000000000000")}},
		Debt: []aave.Bal{{ID: 1, Scaled: *uint256.NewInt(2400e6)}}})
	px := map[aave.Addr]*uint256.Int{weth: uint256.NewInt(3000e8), usdc: uint256.NewInt(1e8)}
	price := func(a aave.Addr) (*uint256.Int, bool) { p, ok := px[a]; return p, ok }
	for _, c := range []struct {
		v    AaveMath
		want string
	}{{AaveV34, "987696617203369227"}, {AaveLegacy, "987696617593801719"}} {
		hf, ok := AaveHF(s, s.Users[user], 1000+3600, nil, price, c.v)
		if !ok || hf.Dec() != c.want {
			t.Errorf("%s: hf %s ok %v, want %s", c.v, hf.Dec(), ok, c.want)
		}
	}
	// no debt -> max; eMode user with unknown category -> not exact
	if hf, ok := AaveHF(s, &aave.User{Config: cfg}, 1000, nil, price, AaveV34); !ok || !hf.Eq(maxUint256) {
		t.Error("no debt must be max")
	}
	u := *s.Users[user]
	u.EMode = 3
	if _, ok := AaveHF(s, &u, 1000, nil, price, AaveV34); ok {
		t.Error("unknown eMode category must not be exact")
	}
}
