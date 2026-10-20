package morpho

import (
	"math"
	"math/big"
	"testing"

	"github.com/holiman/uint256"
)

// Expected numbers: plain-Python port with truncate-toward-zero division
// (2026-10-20), not Go.
func TestWExp(t *testing.T) {
	for _, c := range []struct{ x, want string }{
		{"0", "1000000000000000000"}, {"1000000000000000000", "2707864291678420188"},
		{"-1000000000000000000", "370113253479550356"}, {"5000000000000000000", "148341408957213684736"},
		{"-50000000000000000000", "0"},
	} {
		if got := wExp(mustBig(c.x)); got.String() != c.want {
			t.Errorf("wExp(%s) = %s, want %s", c.x, got, c.want)
		}
	}
}

func TestAdaptiveRate(t *testing.T) {
	rt := new(big.Int).Quo(big.NewInt(4e16), big.NewInt(365*24*3600)) // 4%/yr at target
	for _, c := range []struct {
		borrow     uint64
		dt         uint64
		avg, endRT string
	}{
		{950_000_000_000, 86400, "3282363632", "1358243031"}, // 95% used for a day: rate and target rise
		{500_000_000_000, 3600, "844522927", "1265178125"},   // 50% used: both fall
		{900_000_000_000, 600, "1268391679", "1268391679"},   // at target: no change
	} {
		m := &Market{LastUpdate: 1000}
		m.TotalSupplyAssets = *uint256.NewInt(1_000_000_000_000)
		m.TotalBorrowAssets = *uint256.NewInt(c.borrow)
		avg, end := AdaptiveRate(m, rt, 1000+c.dt)
		if avg.Dec() != c.avg || end.String() != c.endRT {
			t.Errorf("borrow %d dt %d: avg %s end %s, want %s %s", c.borrow, c.dt, avg.Dec(), end, c.avg, c.endRT)
		}
	}
	m := &Market{LastUpdate: 1000}
	m.TotalSupplyAssets, m.TotalBorrowAssets = *uint256.NewInt(1_000_000_000_000), *uint256.NewInt(950_000_000_000)
	if avg, end := AdaptiveRate(m, new(big.Int), 2000); avg.Dec() != "3170979197" || end.String() != "1268391679" {
		t.Errorf("first interaction: %s %s", avg.Dec(), end)
	}
}

// LiquidatableAt: the testMarket position (3000 USDC debt, 1 unit coll, LLTV 86%)
// at a fixed price of 3489 USDC (maxBorrow 3000.54) becomes unhealthy through
// interest; the answer must be the FIRST unhealthy second.
func TestLiquidatableAt(t *testing.T) {
	m, p := testMarket()
	m.TotalSupplyAssets = *dec("1100000000000") // 91% used
	rt := new(big.Int).Quo(big.NewInt(4e16), big.NewInt(365*24*3600))
	price := dec("3489000000000000000000000000")
	at, ok := LiquidatableAt(&p, &m, rt, price, m.LastUpdate, 30*86400)
	if !ok || at <= m.LastUpdate {
		t.Fatalf("at %d ok %v", at, ok)
	}
	check := func(ts uint64) bool {
		a, _ := AccruedExact(&m, rt, ts)
		h, _ := CheckHealth(&p, &a, price)
		return !h.Healthy
	}
	if !check(at) || check(at-1) {
		t.Errorf("%d must be the first unhealthy second", at)
	}
	t.Logf("liquidatable %.2f h after the last update (3000 USDC debt, 0.54 USDC from the line)", float64(at-m.LastUpdate)/3600)
}

func TestIRMSelectors(t *testing.T) { // pycryptodome, 2026-10-20
	if hexs := encodeHex(SelectorRateAtTarget); hexs != "01977b57" {
		t.Errorf("rateAtTarget selector %s", hexs)
	}
	if TopicBorrowRateUpdate != "0x7120161a7b3d31251e01294ab351ef15a41b91659a36032e4641bb89b121e321" {
		t.Errorf("BorrowRateUpdate topic %s", TopicBorrowRateUpdate)
	}
	var data [64]byte
	data[63] = 42
	id, r, ok := ParseBorrowRateUpdate([]string{TopicBorrowRateUpdate, "0x" + "11" + string(make([]byte, 0)) + "00000000000000000000000000000000000000000000000000000000000000"}, data[:])
	if !ok || r.Int64() != 42 || id[0] != 0x11 {
		t.Errorf("parse %v %v %v", id, r, ok)
	}
}

func encodeHex(b []byte) string {
	const h = "0123456789abcdef"
	out := make([]byte, 0, 2*len(b))
	for _, x := range b {
		out = append(out, h[x>>4], h[x&15])
	}
	return string(out)
}

// The float copy must follow the exact rate closely (stage 1 only).
func TestAdaptiveRateFloat(t *testing.T) {
	for _, borrow := range []uint64{0, 100_000_000_000, 500_000_000_000, 899_999_999_999, 900_000_000_000, 950_000_000_000, 1_000_000_000_000} {
		for _, dt := range []uint64{0, 1, 600, 86400, 30 * 86400, 400 * 86400} {
			for _, rt := range []int64{0, 31709791, 1268391679, 63419583967} { // 0, MIN, 4%/yr, MAX
				m := &Market{LastUpdate: 1000}
				m.TotalSupplyAssets, m.TotalBorrowAssets = *uint256.NewInt(1_000_000_000_000), *uint256.NewInt(borrow)
				exact, _ := AdaptiveRate(m, big.NewInt(rt), 1000+dt)
				f := AdaptiveRateFloat(m, rt, 1000+dt)
				e := exact.Float64()
				if d := math.Abs(f - e); d > 1e-9*e+8 { // truncations: a few wei/s
					t.Errorf("borrow %d dt %d rt %d: float %.6f exact %.0f", borrow, dt, rt, f, e)
				}
			}
		}
	}
}
