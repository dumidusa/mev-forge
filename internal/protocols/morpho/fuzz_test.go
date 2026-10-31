package morpho

// X13: Go native fuzzing of the exact Morpho maths against an independent big.Int reference (the formulas of
// SharesMathLib / MathLib / Morpho._isHealthy written out again, without our helpers). Seeds run in every
// `go test`; longer runs: go test -run '^$' -fuzz FuzzSharesMath -fuzztime 60s ./internal/protocols/morpho

import (
	"math/big"
	"testing"

	"github.com/holiman/uint256"
)

func refDiv(x, y, d *big.Int, up bool) *big.Int {
	p := new(big.Int).Mul(x, y)
	if up {
		p.Add(p, new(big.Int).Sub(d, big.NewInt(1)))
	}
	return p.Quo(p, d)
}

var two256 = new(big.Int).Lsh(big.NewInt(1), 256)

// widen spreads a fuzz uint64 over realistic token ranges (up to ~1e30: big supplies, 18 decimals).
func widen(x uint64, shift uint8) *uint256.Int {
	return new(uint256.Int).Lsh(uint256.NewInt(x), uint(shift%40))
}

func FuzzSharesMath(f *testing.F) {
	f.Add(uint64(1e18), uint64(5e12), uint64(4e18), uint8(0), uint8(0), uint8(0))
	f.Add(uint64(1), uint64(0), uint64(0), uint8(0), uint8(0), uint8(0)) // empty market: virtual amounts only
	f.Add(uint64(1<<63), uint64(1<<62), uint64(3), uint8(39), uint8(39), uint8(1))
	f.Fuzz(func(t *testing.T, x, ta, ts uint64, sx, sa, ss uint8) {
		X, A, S := widen(x, sx), widen(ta, sa), widen(ts, ss)
		Ab := new(big.Int).Add(A.ToBig(), big.NewInt(1))   // + virtual assets
		Sb := new(big.Int).Add(S.ToBig(), big.NewInt(1e6)) // + virtual shares
		for _, c := range []struct {
			name string
			fn   func(a, b, c *uint256.Int) (*uint256.Int, error)
			num  *big.Int
			den  *big.Int
			up   bool
		}{{"ToAssetsUp", ToAssetsUp, Ab, Sb, true}, {"ToAssetsDown", ToAssetsDown, Ab, Sb, false},
			{"ToSharesUp", ToSharesUp, Sb, Ab, true}, {"ToSharesDown", ToSharesDown, Sb, Ab, false}} {
			got, err := c.fn(X, A, S)
			want := refDiv(X.ToBig(), c.num, c.den, c.up)
			overflow := new(big.Int).Mul(X.ToBig(), c.num).Cmp(two256) >= 0
			if overflow {
				if err == nil {
					t.Fatalf("%s: x*y >= 2^256 must be an error (Solidity reverts)", c.name)
				}
				continue
			}
			if err != nil || got.ToBig().Cmp(want) != 0 {
				t.Fatalf("%s(%s, %s, %s) = %v (%v), reference %s", c.name, X.Dec(), A.Dec(), S.Dec(), got, err, want)
			}
		}
		// no free money: shares -> assets -> shares, both rounded DOWN, never gives more shares back
		if sh, err := ToSharesDown(X, A, S); err == nil {
			if as, err := ToAssetsDown(sh, A, S); err == nil && as.Gt(X) {
				t.Fatalf("round trip made money: %s assets -> %s shares -> %s assets", X.Dec(), sh.Dec(), as.Dec())
			}
		}
	})
}

// CheckHealth vs the reference: healthy iff floor(floor(coll*price/1e36) * lltv / 1e18) >= ceil(debt shares in assets).
// MaxLiq / LiqPart invariants on unhealthy positions: never seize more than the collateral, never repay more shares
// than the debt, a part never seizes more than the whole, the bonus never exceeds the seized value.
func FuzzHealthAndLiq(f *testing.F) {
	f.Add(uint64(1e18), uint64(1500e6), uint64(2000), uint64(860), uint64(1e12), uint64(1e18), uint16(5000))
	f.Add(uint64(9e18), uint64(30_000e6), uint64(3000), uint64(915), uint64(5e13), uint64(1e19), uint16(1))
	f.Add(uint64(1), uint64(1), uint64(1), uint64(385), uint64(1), uint64(1), uint16(9999))
	f.Add(uint64(1e18), uint64(1900e6), uint64(2000), uint64(3), uint64(1e12), uint64(1e18), uint16(2500)) // unhealthy: $1,720 max vs $1,900
	f.Fuzz(func(t *testing.T, coll, debtAssets, priceUSD, lltvMille, totalA, totalS uint64, bps uint16) {
		lltvs := []uint64{385, 625, 770, 860, 915, 945, 965} // Morpho's enabled LLTVs (x1e-3)
		lltv := new(uint256.Int).Mul(uint256.NewInt(lltvs[lltvMille%uint64(len(lltvs))]), uint256.NewInt(1e15))
		if totalA == 0 || totalS == 0 {
			return
		}
		m := &Market{TotalBorrowAssets: *uint256.NewInt(totalA), TotalBorrowShares: *uint256.NewInt(totalS)}
		m.Params.LLTV = *lltv
		shares, err := ToSharesUp(uint256.NewInt(debtAssets%totalA+1), &m.TotalBorrowAssets, &m.TotalBorrowShares)
		if err != nil || shares.Gt(&m.TotalBorrowShares) {
			return
		}
		p := &Position{Collateral: *uint256.NewInt(coll), BorrowShares: *shares}
		// price of 1 collateral unit in loan units x 1e36 (e.g. 18-dec collateral at $priceUSD, 6-dec loan)
		e24 := new(uint256.Int).Exp(uint256.NewInt(10), uint256.NewInt(24))
		price := new(uint256.Int).Mul(uint256.NewInt(priceUSD%1_000_000+1), e24)
		h, err := CheckHealth(p, m, price)
		if err != nil {
			return
		}
		u := func(x uint64) *big.Int { return new(big.Int).SetUint64(x) }
		borrowed := refDiv(shares.ToBig(), new(big.Int).Add(u(totalA), big.NewInt(1)), new(big.Int).Add(u(totalS), big.NewInt(1e6)), true)
		val := refDiv(u(coll), price.ToBig(), new(big.Int).Exp(big.NewInt(10), big.NewInt(36), nil), false)
		maxB := refDiv(val, lltv.ToBig(), big.NewInt(1e18), false)
		if h.Healthy != (maxB.Cmp(borrowed) >= 0) || h.Borrowed.ToBig().Cmp(borrowed) != 0 || h.MaxBorrow.ToBig().Cmp(maxB) != 0 {
			t.Fatalf("health %v (%s / %s) vs reference borrowed %s max %s", h.Healthy, h.Borrowed.Dec(), h.MaxBorrow.Dec(), borrowed, maxB)
		}
		if h.Healthy {
			return
		}
		full, err := MaxLiq(p, m, price)
		if err != nil {
			return // Morpho would revert too (rounding corner); MaxLiq's own tests pin the normal paths
		}
		if full.SeizedAssets.Gt(&p.Collateral) || full.RepaidShares.Gt(&p.BorrowShares) || full.Bonus.Gt(&full.SeizedValue) {
			t.Fatalf("MaxLiq out of bounds: seized %s / coll %s, shares %s / %s", full.SeizedAssets.Dec(), p.Collateral.Dec(),
				full.RepaidShares.Dec(), p.BorrowShares.Dec())
		}
		part, err := LiqPart(p, m, price, &full, uint64(bps%10_000)+1)
		if err == nil && (part.SeizedAssets.Gt(&full.SeizedAssets) || part.RepaidShares.Gt(&p.BorrowShares)) {
			t.Fatalf("a part seizes %s > the whole %s", part.SeizedAssets.Dec(), full.SeizedAssets.Dec())
		}
	})
}
