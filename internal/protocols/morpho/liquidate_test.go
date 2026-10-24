package morpho

import (
	"testing"

	"github.com/holiman/uint256"
)

// Expected numbers are hand-computed with plain Python integers copying
// MathLib / SharesMathLib / Morpho.liquidate (no Go code involved):
// a USDC (6 dec) loan against 1 WETH (18 dec), LLTV 86%, 3000 USDC debt.

func dec(s string) *uint256.Int {
	x, err := uint256.FromDecimal(s)
	if err != nil {
		panic(err)
	}
	return x
}

func testMarket() (Market, Position) {
	var m Market
	m.Params.LLTV = *dec("860000000000000000")
	m.TotalBorrowAssets = *dec("1000000000000")       // 1M USDC
	m.TotalBorrowShares = *dec("1000000000123456789") // ~1e6 shares per asset (virtual shares)
	m.LastUpdate = 1_000_000
	var p Position
	p.Collateral = *dec("1000000000000000000") // 1 WETH
	p.BorrowShares = *dec("3000000000000000")  // ~3000 USDC
	return m, p
}

func TestLIF(t *testing.T) {
	for _, c := range []struct{ lltv, want string }{
		{"860000000000000000", "1043841336116910229"}, // 4.38% bonus (Morpho docs: LLTV 86% -> 4.38%)
		{"945000000000000000", "1016776817488561260"}, // 1.68%
		{"500000000000000000", "1150000000000000000"}, // 1/0.85 = 1.176 -> capped at 1.15
	} {
		got, err := LIF(dec(c.lltv))
		if err != nil || got.Dec() != c.want {
			t.Errorf("LIF(%s) = %v %v, want %s", c.lltv, got, err, c.want)
		}
	}
	if _, err := LIF(dec("1000000000000000001")); err == nil {
		t.Error("LLTV > 100% must fail")
	}
}

func TestAccrued(t *testing.T) {
	m, _ := testMarket()
	rate := uint256.NewInt(1585489599) // ~5% a year, per second
	g, _ := TaylorCompounded(rate, 3600)
	if g.Dec() != "5707778845706" {
		t.Fatalf("taylor = %s", g.Dec())
	}
	a, err := Accrued(&m, rate, m.LastUpdate+3600)
	if err != nil || a.TotalBorrowAssets.Dec() != "1000005707778" { // + 5.707778 USDC of interest
		t.Fatalf("accrued = %s %v", a.TotalBorrowAssets.Dec(), err)
	}
	if !a.TotalBorrowShares.Eq(&m.TotalBorrowShares) || a.LastUpdate != m.LastUpdate+3600 {
		t.Error("shares must not change; lastUpdate must move")
	}
	if b, _ := Accrued(&m, rate, m.LastUpdate); !b.TotalBorrowAssets.Eq(&m.TotalBorrowAssets) {
		t.Error("elapsed 0 must not accrue")
	}
}

func accruedTest(t *testing.T) (Market, Position) {
	m, p := testMarket()
	a, err := Accrued(&m, uint256.NewInt(1585489599), m.LastUpdate+3600)
	if err != nil {
		t.Fatal(err)
	}
	return a, p
}

func TestCheckHealth(t *testing.T) {
	m, p := accruedTest(t)
	h, _ := CheckHealth(&p, &m, dec("3500000000000000000000000000")) // 3500 USDC / WETH
	if !h.Healthy || h.Borrowed.Dec() != "3000017123" || h.MaxBorrow.Dec() != "3010000000" {
		t.Errorf("at 3500: %+v", h)
	}
	h, _ = CheckHealth(&p, &m, dec("3480000000000000000000000000"))
	if h.Healthy || h.MaxBorrow.Dec() != "2992800000" {
		t.Errorf("at 3480: %+v", h)
	}
	empty := Position{Collateral: p.Collateral}
	if h, _ := CheckHealth(&empty, &m, uint256.NewInt(0)); !h.Healthy {
		t.Error("no debt = healthy")
	}
}

func TestMaxLiqRepaysAllShares(t *testing.T) {
	m, p := accruedTest(t)
	l, err := MaxLiq(&p, &m, dec("3480000000000000000000000000"))
	if err != nil {
		t.Fatal(err)
	}
	if l.BySeize || l.BadDebt || !l.RepaidShares.Eq(&p.BorrowShares) {
		t.Errorf("want full repay by shares: %+v", l)
	}
	if l.SeizedAssets.Dec() != "899868356609195402" || l.RepaidAssets.Dec() != "3000017123" ||
		l.SeizedValue.Dec() != "3131541880" || l.Bonus.Dec() != "131524757" { // 131.52 USDC GROSS
		t.Errorf("got seized %s repaid %s value %s bonus %s", l.SeizedAssets.Dec(), l.RepaidAssets.Dec(), l.SeizedValue.Dec(), l.Bonus.Dec())
	}
}

func TestMaxLiqCollateralLimited(t *testing.T) {
	m, p := accruedTest(t)
	l, err := MaxLiq(&p, &m, dec("3000000000000000000000000000")) // 3000: collateral < debt * LIF
	if err != nil {
		t.Fatal(err)
	}
	if !l.BySeize || !l.BadDebt || !l.SeizedAssets.Eq(&p.Collateral) {
		t.Errorf("want seize all collateral: %+v", l)
	}
	if l.RepaidShares.Dec() != "2873983597294466" || l.RepaidAssets.Dec() != "2874000002" || l.Bonus.Dec() != "125999998" {
		t.Errorf("got shares %s repaid %s bonus %s", l.RepaidShares.Dec(), l.RepaidAssets.Dec(), l.Bonus.Dec())
	}
}

func TestLiqPartHalf(t *testing.T) {
	m, p := accruedTest(t)
	price := dec("3480000000000000000000000000")
	full, _ := MaxLiq(&p, &m, price)
	l, err := LiqPart(&p, &m, price, &full, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if l.SeizedAssets.Dec() != "449934178304597701" || l.RepaidShares.Dec() != "1500000000518184" ||
		l.RepaidAssets.Dec() != "1500008563" || l.Bonus.Dec() != "65762377" || l.BadDebt {
		t.Errorf("half: seized %s shares %s repaid %s bonus %s", l.SeizedAssets.Dec(), l.RepaidShares.Dec(), l.RepaidAssets.Dec(), l.Bonus.Dec())
	}
}

func TestZeroPrice(t *testing.T) {
	m, p := accruedTest(t)
	if _, err := MaxLiq(&p, &m, uint256.NewInt(0)); err != ErrNoPrice {
		t.Errorf("price 0: %v", err)
	}
}

func TestBorrowRateViewCall(t *testing.T) {
	m, _ := testMarket()
	m.Params.IRM[19] = 0xAA
	m.TotalSupplyAssets = *uint256.NewInt(7)
	b := BorrowRateViewCall(&m)
	if len(b) != 4+11*32 {
		t.Fatalf("len %d", len(b))
	}
	word := func(i int) *uint256.Int { return new(uint256.Int).SetBytes(b[4+32*i : 4+32*i+32]) }
	if b[4+3*32+31] != 0xAA || word(4).Dec() != "860000000000000000" || word(5).Uint64() != 7 ||
		word(7).Dec() != "1000000000000" || word(9).Uint64() != 1_000_000 || !word(10).IsZero() {
		t.Errorf("bad encoding %x", b)
	}
}
