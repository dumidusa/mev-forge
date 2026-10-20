package liq

import (
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/holiman/uint256"
)

// Exact Aave V3 health factor from our state (B6). Two rounding variants:
//
//	AaveV34     aave-v3-origin main (read 2026-10-20): balance = scaled.rayMulFloor(income),
//	            debt = scaled.rayMulCeil(debtIndex), debt $ = mulDivCeil, HF = Σ(v·LT).wadDiv(debt) / 1e4,
//	            compounded interest x + x·(x/2 + x·x/6) (ray)
//	AaveLegacy  v3.0 - v3.3: rayMul (half up) both, debt $ floor,
//	            HF = (Σv).percentMul(Σ(v·LT)/Σv).wadDiv(debt), 3-term binomial compounding
//
// Which one Base runs is NOT assumed: the detector compares both with the
// Pool's getUserAccountData for many users at start and uses a variant only
// if every user matches exactly (else it keeps the eth_call).
type AaveMath int

const (
	AaveNone AaveMath = iota
	AaveV34
	AaveLegacy
)

func (v AaveMath) String() string {
	return [...]string{"none (eth_call)", "v3.4+ floor/ceil", "v3.0-3.3 half-up"}[v]
}

var (
	ray        = new(uint256.Int).Exp(uint256.NewInt(10), uint256.NewInt(27))
	halfRay    = new(uint256.Int).Rsh(ray, 1)
	wad        = uint256.NewInt(1e18)
	yearSecs   = uint256.NewInt(365 * 24 * 3600)
	pctFactor  = uint256.NewInt(1e4)
	halfPct    = uint256.NewInt(5e3)
	maxUint256 = new(uint256.Int).SetAllOne()
)

func mul(a, b *uint256.Int) *uint256.Int { return new(uint256.Int).Mul(a, b) }
func div(a, b *uint256.Int) *uint256.Int { return new(uint256.Int).Div(a, b) }
func add(a, b *uint256.Int) *uint256.Int { return new(uint256.Int).Add(a, b) }

func rayMul(a, b *uint256.Int) *uint256.Int      { return div(add(mul(a, b), halfRay), ray) }
func rayMulFloor(a, b *uint256.Int) *uint256.Int { return div(mul(a, b), ray) }
func rayMulCeil(a, b *uint256.Int) *uint256.Int  { return ceilDiv(mul(a, b), ray) }
func wadDiv(a, b *uint256.Int) *uint256.Int {
	return div(add(mul(a, wad), new(uint256.Int).Rsh(b, 1)), b)
}
func percentMul(v, p *uint256.Int) *uint256.Int { return div(add(mul(v, p), halfPct), pctFactor) }
func ceilDiv(a, b *uint256.Int) *uint256.Int {
	q, r := new(uint256.Int).DivMod(a, b, new(uint256.Int))
	if !r.IsZero() {
		q.AddUint64(q, 1)
	}
	return q
}

// linearInterest: RAY + rate·dt / year (MathUtils.calculateLinearInterest).
func linearInterest(rate *uint256.Int, dt uint64) *uint256.Int {
	return add(ray, div(mul(rate, uint256.NewInt(dt)), yearSecs))
}

// compoundedInterest per variant (MathUtils.calculateCompoundedInterest).
func compoundedInterest(rate *uint256.Int, dt uint64, v AaveMath) *uint256.Int {
	if dt == 0 {
		return new(uint256.Int).Set(ray)
	}
	e := uint256.NewInt(dt)
	if v == AaveV34 {
		x := div(mul(rate, e), yearSecs)
		inner := add(div(x, uint256.NewInt(2)), rayMul(x, div(x, uint256.NewInt(6))))
		return add(add(ray, x), rayMul(x, inner))
	}
	// v3.0: RAY + r·e/Y + e(e-1)·r²/(2Y²) + e(e-1)(e-2)·r³/(6Y³)
	em1, em2 := uint256.NewInt(0), uint256.NewInt(0)
	if dt > 1 {
		em1.SetUint64(dt - 1)
	}
	if dt > 2 {
		em2.SetUint64(dt - 2)
	}
	p2 := div(rayMul(rate, rate), mul(yearSecs, yearSecs))
	p3 := div(rayMul(p2, rate), yearSecs)
	second := div(mul(mul(e, em1), p2), uint256.NewInt(2))
	third := div(mul(mul(mul(e, em1), em2), p3), uint256.NewInt(6))
	return add(add(add(ray, div(mul(rate, e), yearSecs)), second), third)
}

func pow10(n uint8) *uint256.Int {
	return new(uint256.Int).Exp(uint256.NewInt(10), uint256.NewInt(uint64(n)))
}

// AaveHF computes healthFactor (1e18 = 1.0) like GenericLogic.
// calculateUserAccountData at block time `now`; price(asset) is the
// AaveOracle price at that block. ok = false if a price or reserve is missing.
func AaveHF(s *aave.State, u *aave.User, now uint64, emodes map[uint8]EMode, price func(aave.Addr) (*uint256.Int, bool), v AaveMath) (uint256.Int, bool) {
	totalColl, totalDebt, sumLT := new(uint256.Int), new(uint256.Int), new(uint256.Int)
	em, hasEM := emodes[u.EMode]
	if u.EMode != 0 && !hasEM {
		return uint256.Int{}, false // category unknown: no exact answer
	}
	for _, b := range u.Coll {
		r := s.ReserveByID(b.ID)
		if r == nil {
			return uint256.Int{}, false
		}
		p, ok := price(r.Asset)
		if !ok {
			return uint256.Int{}, false
		}
		dt := uint64(0)
		if now > r.LastUpdate {
			dt = now - r.LastUpdate
		}
		income := &r.LiquidityIndex
		if dt > 0 {
			income = rayMul(linearInterest(&r.LiquidityRate, dt), &r.LiquidityIndex)
		}
		var bal *uint256.Int
		if v == AaveV34 {
			bal = rayMulFloor(&b.Scaled, income)
		} else {
			bal = rayMul(&b.Scaled, income)
		}
		val := div(mul(bal, p), pow10(ReserveDecimals(&r.Config)))
		lt := uint64(ReserveLT(&r.Config))
		if u.EMode != 0 && bitSet(&em.Bitmap, b.ID) {
			lt = uint64(em.LT)
		}
		totalColl.Add(totalColl, val)
		sumLT.Add(sumLT, mul(val, uint256.NewInt(lt)))
	}
	for _, b := range u.Debt {
		r := s.ReserveByID(b.ID)
		if r == nil {
			return uint256.Int{}, false
		}
		p, ok := price(r.Asset)
		if !ok {
			return uint256.Int{}, false
		}
		dt := uint64(0)
		if now > r.LastUpdate {
			dt = now - r.LastUpdate
		}
		idx := &r.VariableBorrowIndex
		if dt > 0 {
			idx = rayMul(compoundedInterest(&r.VariableBorrowRate, dt, v), &r.VariableBorrowIndex)
		}
		unit := pow10(ReserveDecimals(&r.Config))
		if v == AaveV34 {
			totalDebt.Add(totalDebt, ceilDiv(mul(rayMulCeil(&b.Scaled, idx), p), unit))
		} else {
			totalDebt.Add(totalDebt, div(mul(rayMul(&b.Scaled, idx), p), unit))
		}
	}
	if totalDebt.IsZero() {
		return *maxUint256, true
	}
	if v == AaveV34 {
		return *div(wadDiv(sumLT, totalDebt), pctFactor), true
	}
	if totalColl.IsZero() {
		return uint256.Int{}, true
	}
	avgLT := div(sumLT, totalColl)
	return *wadDiv(percentMul(totalColl, avgLT), totalDebt), true
}
